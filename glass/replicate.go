// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_databasereplicator.cc, api/replication.cc.
// replication protocol
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_databasereplicator.cc、api/replication.cc。
// 复制协议。

package glass

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// Replication protocol (protocol version 1.0; api/replication.cc,
// net/replicatetcpserver.cc, glass_databasereplicator.cc).
//
// Framing reuses the remote protocol's [type][LEB128 length][body] messages.
// The client opens a TCP connection and sends
//
//	'R' <pack_string uuid> <pack_uint revision>   (empty body = full copy)
//	'D' <database name under the server's root>
//
// The server answers with a sequence of messages, each a whole changeset or
// database copy, terminated by REPL_REPLY_END_OF_CHANGES:
//
//	0 END_OF_CHANGES  (empty)
//	2 DB_HEADER       <pack_string uuid> <pack_uint revision>
//	3 DB_FILENAME     <name>
//	4 DB_FILEDATA     <file contents>
//	5 DB_FOOTER       <pack_uint revision the copy must reach>
//	6 CHANGESET       <changeset file bytes>
//	1 FAIL            <message>
//
// A replica keeps two slots (replica_0 / replica_1): the live one that
// readers open and an offline one that receives a full copy.  Incremental
// syncs apply changesets to the live slot in place; the offline slot is used
// when a received copy has not yet reached the revision its footer requires,
// and the slots are swapped (with the XAPIANDB stub updated) once it has.
// 复制协议（协议版本 1.0；api/replication.cc、
// net/replicatetcpserver.cc、glass_databasereplicator.cc）。
//
// 分帧复用远程协议的 [type][LEB128 length][body] 消息。
// 客户端打开 TCP 连接并发送
//
// 	'R' <pack_string uuid> <pack_uint revision>   （空 body = 完整拷贝）
// 	'D' <数据库名，位于服务端根目录下>
//
// 服务端以一连串消息应答，每条消息是一个完整变更集或数据库拷贝，
// 以 REPL_REPLY_END_OF_CHANGES 结束：
//
// 	0 END_OF_CHANGES  （空）
// 	2 DB_HEADER       <pack_string uuid> <pack_uint revision>
// 	3 DB_FILENAME     <name>
// 	4 DB_FILEDATA     <文件内容>
// 	5 DB_FOOTER       <pack_uint 该拷贝必须达到的修订号>
// 	6 CHANGESET       <变更集文件字节>
// 	1 FAIL            <message>
//
// 副本维护两个 slot（replica_0 / replica_1）：读者打开的在线 slot，
// 以及接收完整拷贝的离线 slot。增量同步把变更集就地应用到在线 slot；
// 当收到的拷贝尚未达到其 footer 要求的修订号时使用离线 slot，
// 达到后交换两个 slot（并更新 XAPIANDB 存根）。

// replicationConnectTimeout is the connect timeout the native tool uses
// (ReplicateTcpClient is constructed with timeout_connect = 10.0).
// replicationConnectTimeout 是原生工具使用的连接超时
// （构造 ReplicateTcpClient 时 timeout_connect = 10.0）。
const replicationConnectTimeout = 10 * time.Second

// Replication reply types.
// 复制应答类型。
const (
	ReplEndOfChanges = iota
	ReplFail
	ReplDBHeader
	ReplDBFilename
	ReplDBFiledata
	ReplDBFooter
	ReplChangeset
)

// maxDBCopiesPerConversation bounds full copies per request.
// maxDBCopiesPerConversation 限制每次请求的完整拷贝次数。
const maxDBCopiesPerConversation = 5

// dbCopyFiles is the file order libxapian sends a whole database in.
// dbCopyFiles 是 libxapian 发送整个数据库时的文件顺序。
var dbCopyFiles = []string{
	"termlist.glass", "synonym.glass", "spelling.glass", "docdata.glass",
	"position.glass", "postlist.glass", "iamglass",
}

// replConn frames replication messages over a stream.
// replConn 在流上对复制消息进行分帧。
type replConn struct {
	r *chunkReader
	w io.Writer
}

func newReplConn(r io.Reader, w io.Writer) *replConn {
	return &replConn{r: newChunkReader(r), w: w}
}

// readMessage returns the next message's type and body.
// readMessage 返回下一条消息的类型和 body。
func (c *replConn) readMessage() (byte, []byte, error) { return c.r.next() }

// copyBody copies the body of the current (already peeked) message to w
// without buffering it all in memory, matching libxapian's receive_file.
// copyBody 把当前（已 peek 的）消息的 body 拷贝到 w，
// 不把整个 body 缓冲在内存中，与 libxapian 的 receive_file 一致。
func (c *replConn) copyBody(w io.Writer) error {
	if _, err := c.r.peek(); err != nil {
		return err
	}
	buf := make([]byte, 64*1024)
	for c.r.left > 0 {
		n := uint64(len(buf))
		if n > c.r.left {
			n = c.r.left
		}
		if _, err := io.ReadFull(c.r.r, buf[:n]); err != nil {
			return err
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return err
		}
		c.r.left -= n
	}
	c.r.header = false
	return nil
}

// nextMessageReader returns the type and a streaming reader over the body of
// the next message.  The body must be consumed before reading another
// message; the reader yields io.EOF at the end of the message and leaves the
// framing ready for the next one.
// nextMessageReader 返回下一条消息的类型以及其 body 的流式读取器。
// 必须先消费完 body 才能读取下一条消息；读取器在消息末尾返回 io.EOF，
// 并使分帧状态准备好读取下一条消息。
func (c *replConn) nextMessageReader() (byte, io.Reader, error) {
	typ, err := c.r.peek()
	if err != nil {
		return 0, nil, err
	}
	return typ, &messageReader{r: c.r}, nil
}

// messageReader exposes the body of the current replication message as an
// io.Reader without buffering it whole (libxapian's get_message_chunk).
// messageReader 将当前复制消息的 body 暴露为 io.Reader，
// 不整体缓冲（libxapian 的 get_message_chunk）。
type messageReader struct{ r *chunkReader }

func (m *messageReader) Read(p []byte) (int, error) {
	if m.r.left == 0 {
		m.r.header = false
		return 0, io.EOF
	}
	if uint64(len(p)) > m.r.left {
		p = p[:m.r.left]
	}
	n, err := m.r.r.Read(p)
	m.r.left -= uint64(n)
	if m.r.left == 0 {
		m.r.header = false
	}
	return n, err
}

// sniff returns the type of the next message without consuming it.
// sniff 返回下一条消息的类型但不消费它。
func (c *replConn) sniff() (byte, error) { return c.r.peek() }

// send writes a message.
// send 写出一条消息。
func (c *replConn) send(typ byte, body []byte) error {
	hdr := AppendUint([]byte{typ}, uint64(len(body)))
	if _, err := c.w.Write(hdr); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := c.w.Write(body); err != nil {
			return err
		}
	}
	return nil
}

// sendFile streams a file as one message without loading it in memory.
// sendFile 将一个文件作为一条消息流式发送，不加载到内存中。
func (c *replConn) sendFile(typ byte, path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	hdr := AppendUint([]byte{typ}, uint64(st.Size()))
	if _, err := c.w.Write(hdr); err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Send exactly the size announced in the header.  The file may grow while
	// a writer commits; sending more than announced would break the message
	// framing, and the changeset chain repairs any mixed content afterwards.
	// 精确发送头部所宣告的大小。写入方提交时文件可能增长；
	// 发送超过宣告的大小会破坏消息分帧，而后续的变更集链
	// 会修复任何混合的内容。
	_, err = io.CopyN(c.w, f, st.Size())
	return err
}

// sendOpenedFile streams an already-open file as one message.  The caller
// supplies the size so a concurrent atomic replacement of the path cannot
// affect the stream (libxapian sends changesets from an fd opened first).
// sendOpenedFile 将一个已经打开的文件作为一条消息流式发送。调用方
// 提供大小，这样路径上的并发原子替换不会影响该流
// （libxapian 从先打开的 fd 发送变更集）。
func (c *replConn) sendOpenedFile(typ byte, f *os.File, size int64) error {
	hdr := AppendUint([]byte{typ}, uint64(size))
	if _, err := c.w.Write(hdr); err != nil {
		return err
	}
	_, err := io.CopyN(c.w, f, size)
	return err
}

// chunkReader decodes framed messages and yields their bodies incrementally,
// mirroring RemoteConnection::get_message_chunked/get_message_chunk so a large
// changeset never has to be buffered whole.
// chunkReader 解码分帧消息并增量地产生其 body，
// 对应 RemoteConnection::get_message_chunked/get_message_chunk，
// 这样大的变更集无需整体缓冲。
type chunkReader struct {
	r      io.Reader
	buf    []byte
	typ    byte
	left   uint64
	header bool // true once the current message's header has been read（中文：当前消息的头部一旦读取即为 true）
	eof    bool
}

func newChunkReader(r io.Reader) *chunkReader { return &chunkReader{r: r} }

// peek reads the next message's header if needed and returns its type.
// peek 在需要时读取下一条消息的头部，并返回其类型。
func (c *chunkReader) peek() (byte, error) {
	if !c.header {
		if c.eof {
			return 0, io.EOF
		}
		var first [1]byte
		if _, err := io.ReadFull(c.r, first[:]); err != nil {
			c.eof = true
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return 0, io.EOF
			}
			return 0, err
		}
		var length uint64
		var shift uint
		for {
			var b [1]byte
			if _, err := io.ReadFull(c.r, b[:]); err != nil {
				c.eof = true
				return 0, err
			}
			if shift == 63 && b[0] > 1 {
				return 0, errors.New("glass: replication message length overflow")
			}
			length |= uint64(b[0]&0x7f) << shift
			if b[0] < 128 {
				break
			}
			shift += 7
			if shift > 63 {
				return 0, errors.New("glass: replication message length overflow")
			}
		}
		c.typ = first[0]
		c.left = length
		c.header = true
	}
	return c.typ, nil
}

// maxChunkBody bounds the size of a single replication message body.
// maxChunkBody 限制单条复制消息 body 的大小。
const maxChunkBody = 64 << 20

// next returns the whole next message.
// next 返回下一条完整消息。
func (c *chunkReader) next() (byte, []byte, error) {
	typ, err := c.peek()
	if err != nil {
		return 0, nil, err
	}
	// The length is untrusted: never allocate it up front.  Grow the
	// buffer from the bytes that actually arrive and refuse oversized
	// messages (every message in this protocol is far smaller than this).
	// 长度不可信：千万不要预先按它分配。根据实际到达的字节
	// 逐步扩大缓冲区，并拒绝过大的消息（本协议中的每条消息
	// 都远小于这个限制）。
	if c.left > maxChunkBody {
		return 0, nil, fmt.Errorf("glass: replication message of %d bytes exceeds %d", c.left, maxChunkBody)
	}
	var buf bytes.Buffer
	if _, err := io.CopyN(&buf, c.r, int64(c.left)); err != nil {
		return 0, nil, err
	}
	body := buf.Bytes()
	c.left = 0
	c.header = false
	return typ, body, nil
}

// chunk reads up to atLeast bytes of the current message body (more when
// already buffered), advancing the message; it returns what remains.
// chunk 读取当前消息 body 中最多 atLeast 字节（若已有缓冲则更多），
// 推进消息；返回该字节片段。
func (c *chunkReader) chunk(atLeast int) ([]byte, error) {
	if _, err := c.peek(); err != nil {
		return nil, err
	}
	n := atLeast
	if uint64(n) > c.left {
		n = int(c.left)
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(c.r, body); err != nil {
		return nil, err
	}
	c.left -= uint64(n)
	if c.left == 0 {
		c.header = false
	}
	return body, nil
}

// remaining reports bytes left in the current message.
// remaining 报告当前消息中剩余的字节数。
func (c *chunkReader) remaining() uint64 { return c.left }

// ReplicationInfo reports what a synchronisation did (the three fields of
// Xapian::ReplicationInfo: the number of changesets applied, the number of
// whole database copies received, and whether the live database changed).
// The serving side reports the same fields (ServeReplicationWithInfo),
// mirroring DatabaseMaster::write_changesets_to_fd.
// ReplicationInfo 报告一次同步做了什么（Xapian::ReplicationInfo 的三个字段：
// 应用的变更集数量、收到的整个数据库拷贝数量，以及在线数据库是否改变）。
// 服务端报告相同的字段（ServeReplicationWithInfo），
// 对应 DatabaseMaster::write_changesets_to_fd。
type ReplicationInfo struct {
	ChangesetCount int
	FullcopyCount  int
	Changed        bool
}

// Clear resets the counts and the changed flag, like
// Xapian::ReplicationInfo::clear.
// Clear 重置计数和 changed 标志，类似
// Xapian::ReplicationInfo::clear。
func (info *ReplicationInfo) Clear() {
	info.ChangesetCount = 0
	info.FullcopyCount = 0
	info.Changed = false
}

// ErrReplicationProtocol marks a replication protocol or connection failure
// (the equivalent of Xapian::NetworkError): the daemon logs it and retries,
// while local database errors stop it.
// ErrReplicationProtocol 标记复制协议或连接失败
// （等价于 Xapian::NetworkError）：守护进程记录并重试，
// 而本地数据库错误会使其停止。
var ErrReplicationProtocol = errors.New("glass: replication protocol error")

func replProtocolErr(format string, args ...interface{}) error {
	return fmt.Errorf("%w: %s", ErrReplicationProtocol, fmt.Sprintf(format, args...))
}

// ServeReplication handles one replication client on conn, serving databases
// found under rootDir (the server's database parent directory, as in
// xapian-replicate-server DATABASE_PARENT_DIRECTORY).
// ServeReplication 在 conn 上处理一个复制客户端，提供 rootDir 下找到的数据库
// （服务端的数据库父目录，类似
// xapian-replicate-server DATABASE_PARENT_DIRECTORY）。
func ServeReplication(rootDir string, conn net.Conn) error {
	_, err := ServeReplicationWithInfo(rootDir, conn)
	return err
}

// ServeReplicationWithInfo is ServeReplication, also returning the
// ReplicationInfo the master side reports: the counts and changed flag that
// DatabaseMaster::write_changesets_to_fd fills in.
// ServeReplicationWithInfo 是 ServeReplication，同时返回
// 主端报告的 ReplicationInfo：DatabaseMaster::write_changesets_to_fd
// 填入的计数和 changed 标志。
func ServeReplicationWithInfo(rootDir string, conn net.Conn) (ReplicationInfo, error) {
	var info ReplicationInfo
	defer conn.Close()
	c := newReplConn(conn, conn)
	typ, body, err := c.readMessage()
	if err != nil {
		return info, err
	}
	if typ != 'R' {
		return info, replProtocolErr("bad replication client message")
	}
	request := body
	typ, body, err = c.readMessage()
	if err != nil {
		return info, err
	}
	if typ != 'D' {
		return info, replProtocolErr("bad replication client message (2)")
	}
	dbname := string(body)
	if containsDotDot(dbname) {
		// libxapian throws NetworkError("dbname contained '..'") here, which
		// handle_one_connection swallows: the connection is just closed.
		// libxapian 在此抛出 NetworkError("dbname contained '..'")，
		// handle_one_connection 会吞掉它：连接只是被关闭。
		return info, replProtocolErr("dbname contained '..'")
	}
	return writeChangesets(filepath.Join(rootDir, dbname), request, c)
}

// containsDotDot mirrors libxapian's dbname.find("..") != npos check.
// containsDotDot 对应 libxapian 的 dbname.find("..") != npos 检查。
func containsDotDot(name string) bool {
	for i := 0; i+1 < len(name); i++ {
		if name[i] == '.' && name[i+1] == '.' {
			return true
		}
	}
	return false
}

// openErrorMessage reproduces the message libxapian's Xapian::Database(path)
// produces for a path that cannot be opened as a database (dbfactory.cc):
// stat failure -> "Couldn't stat '<path>'"; otherwise "Couldn't detect type
// of database".
// openErrorMessage 复现 libxapian 的 Xapian::Database(path) 对无法作为
// 数据库打开的路径所产生的消息（dbfactory.cc）：
// stat 失败 -> "Couldn't stat '<path>'"；否则 "Couldn't detect type
// of database"。
func openErrorMessage(path string, err error) string {
	if _, serr := os.Stat(path); serr != nil {
		return "Couldn't stat '" + path + "'"
	}
	return "Couldn't detect type of database"
}

// writeChangesets sends the client at the revision described by request the
// changesets (or whole-database copies) needed to reach the current revision.
// It mirrors DatabaseMaster::write_changesets_to_fd together with
// GlassDatabase::write_changesets_to_fd: when the database is replaced while
// a copy is being sent the footer asks for startRev+1 and another copy
// follows; before stopping or deciding to copy, the current version is read
// again so commits made during the conversation are seen.
// writeChangesets 向 request 所描述修订号的客户端发送达到当前修订号
// 所需的变更集（或整个数据库拷贝）。它对应
// DatabaseMaster::write_changesets_to_fd 与
// GlassDatabase::write_changesets_to_fd：当拷贝发送期间数据库被替换时，
// footer 会要求 startRev+1，随后再发一次拷贝；在停止或决定拷贝之前，
// 会再次读取当前版本，以便看到会话期间发生的提交。
func writeChangesets(dbDir string, request []byte, c *replConn) (ReplicationInfo, error) {
	var info ReplicationInfo
	// DatabaseMaster opens the database with Xapian::Database(path); whatever
	// cannot be opened is reported as REPL_REPLY_FAIL "Can't open database: "
	// followed by libxapian's message.
	// DatabaseMaster 用 Xapian::Database(path) 打开数据库；任何无法打开的
	// 情况都会报告为 REPL_REPLY_FAIL "Can't open database: "，
	// 后接 libxapian 的消息。
	dbv, err := ReadVersionFile(dbDir)
	if err != nil {
		return info, c.send(ReplFail, []byte("Can't open database: "+openErrorMessage(dbDir, err)))
	}
	startUUID := dbv.UUID
	startRev := uint32(0)
	needWhole := false
	if len(request) == 0 {
		needWhole = true
	} else {
		r := NewReader(request)
		uuid := r.Str()
		if rev := r.Uint(); r.Err() == nil {
			startRev = uint32(rev)
		}
		if r.Err() != nil || string(uuid) != formatUUID(dbv.UUID) {
			needWhole = true
		}
	}
	copiesLeft := maxDBCopiesPerConversation
	neededRev := uint32(0)
	for {
		if needWhole {
			if copiesLeft == 0 {
				return info, c.send(ReplFail, []byte("Database changing too fast"))
			}
			copiesLeft--
			sent, err := sendWholeDatabase(dbDir, c)
			if err != nil {
				return info, err
			}
			info.FullcopyCount++
			needWhole = false
			startRev = sent.Revision
			startUUID = sent.UUID
			// reopen()
			// 重新打开数据库（对应 libxapian 的 reopen()）。
			dbv, err = ReadVersionFile(dbDir)
			if err != nil {
				return info, c.send(ReplFail, []byte("Can't open database: "+err.Error()))
			}
			if startUUID == dbv.UUID {
				neededRev = dbv.Revision
				if err := c.send(ReplDBFooter, AppendUint(nil, uint64(neededRev))); err != nil {
					return info, err
				}
				if startRev == neededRev {
					info.Changed = true
				}
			} else {
				// The database was replaced while the copy was sent: the
				// replica must not make this copy live, so the footer asks
				// for a revision the copy does not have and another copy
				// follows.
				// 拷贝发送期间数据库被替换：副本不能把这个拷贝变为在线，
				// 因此 footer 要求一个该拷贝并不具备的修订号，
				// 随后再发一次拷贝。
				if err := c.send(ReplDBFooter, AppendUint(nil, uint64(startRev+1))); err != nil {
					return info, err
				}
				needWhole = true
			}
			continue
		}
		// No copy needed: send changesets.  When the requested revision has
		// been reached, reopen to pick up commits made while the
		// conversation was running (and to notice a replaced database).
		// 不需要拷贝：发送变更集。当已达到请求的修订号时，
		// 重新打开以获取会话运行期间发生的提交
		// （并察觉数据库已被替换）。
		if startRev >= dbv.Revision {
			dbv, err = ReadVersionFile(dbDir)
			if err != nil {
				return info, c.send(ReplFail, []byte("Can't open database: "+err.Error()))
			}
			if startUUID != dbv.UUID {
				needWhole = true
				continue
			}
			if startRev >= dbv.Revision {
				break
			}
		}
		csPath := filepath.Join(dbDir, fmt.Sprintf("changes%d", startRev))
		f, err := os.Open(csPath)
		if err != nil {
			// The changeset is not available (missing, or not readable): a
			// full copy is needed, as in libxapian's fd-open check.
			// 变更集不可用（缺失或不可读）：需要完整拷贝，
			// 如同 libxapian 的 fd 打开检查。
			needWhole = true
			continue
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			needWhole = true
			continue
		}
		csStart, csEnd, err := readChangesetHeaderFromFile(f)
		if err != nil {
			f.Close()
			if errors.Is(err, ErrBadChangeset) {
				return info, err
			}
			needWhole = true
			continue
		}
		if csStart != startRev {
			f.Close()
			return info, fmt.Errorf("glass: Changeset start revision does not match changeset filename")
		}
		if csStart >= csEnd {
			f.Close()
			return info, fmt.Errorf("glass: Changeset start revision is not less than end revision")
		}
		if err := c.sendOpenedFile(ReplChangeset, f, st.Size()); err != nil {
			f.Close()
			return info, err
		}
		f.Close()
		startRev = csEnd
		info.ChangesetCount++
		if startRev >= neededRev {
			info.Changed = true
		}
	}
	return info, c.send(ReplEndOfChanges, nil)
}

func formatUUID(u [16]byte) string {
	const hex = "0123456789abcdef"
	out := make([]byte, 0, 36)
	for i, b := range u {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hex[b>>4], hex[b&0xf])
	}
	return string(out)
}

// sendWholeDatabase streams every table file of dbDir (the order libxapian
// uses: termlist, synonym, spelling, docdata, position, postlist, iamglass)
// and returns the version it announced in DB_HEADER.  Like libxapian's master
// it takes no writer lock: a commit that happens while the copy is being sent
// is repaired by the changeset chain the caller emits afterwards (a commit
// never overwrites a block still referenced by the revision it replaces), and
// when a needed changeset is missing the caller sends a fresh copy.
// sendWholeDatabase 流式发送 dbDir 的每个表文件
// （libxapian 使用的顺序：termlist、synonym、spelling、docdata、position、postlist、iamglass），
// 并返回在 DB_HEADER 中宣告的版本。与 libxapian 的主端一样，
// 它不加写者锁：拷贝发送期间发生的提交由调用方之后发出的变更集链修复
// （提交不会覆盖仍被它所替代的修订号所引用的块），并且当所需
// 变更集缺失时，调用方会重新发送完整拷贝。
func sendWholeDatabase(dbDir string, c *replConn) (*Version, error) {
	v, err := ReadVersionFile(dbDir)
	if err != nil {
		return nil, err
	}
	var hdr []byte
	hdr = AppendString(hdr, formatUUID(v.UUID))
	hdr = AppendUint(hdr, uint64(v.Revision))
	if err := c.send(ReplDBHeader, hdr); err != nil {
		return nil, err
	}
	for _, name := range dbCopyFiles {
		path := filepath.Join(dbDir, name)
		if st, err := os.Stat(path); err != nil || st.IsDir() {
			// An empty (fake-root) table has no file yet; libxapian omits it.
			// 空（伪根）表尚未有文件；libxapian 会忽略它。
			continue
		}
		if err := c.send(ReplDBFilename, []byte(name)); err != nil {
			return nil, err
		}
		if err := c.sendFile(ReplDBFiledata, path); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// Replica is a database replica directory managed by Replicate (the client
// side of replication, Xapian::DatabaseReplica).  The directory holds two
// database slots, replica_0 and replica_1: the live one that readers open
// (named by the XAPIANDB stub file) and an offline one that receives a
// whole-database copy.  As in libxapian, an ordinary incremental sync applies
// changesets to the live slot in place (waiting readerCloseTime between
// applications while readers may still hold it); the offline slot is only
// used when a received copy needs further changesets before it can become
// live.
// Replica 是由 Replicate 管理的数据库副本目录（复制客户端，
// Xapian::DatabaseReplica）。该目录包含两个数据库 slot：replica_0 和 replica_1。
// 在线 slot 由读者打开（由 XAPIANDB 存根指定），离线 slot 接收整个数据库拷贝。
// 与 libxapian 一样，普通的增量同步会就地更新在线 slot
// （在读者可能仍持有它时，每次应用之间会等待 readerCloseTime）；
// 只有当收到的拷贝还需要更多变更集才能变为在线时，才使用离线 slot。
type Replica struct {
	path string
	// liveID is the live slot (0/1).  It is read by LivePath() from any
	// goroutine while Replicate() (daemon goroutine) switches slots, hence
	// atomic.
	// liveID 是在线 slot（0/1）。它由 LivePath() 在任何 goroutine 中读取，
	// 同时 Replicate()（守护进程 goroutine）会切换 slot，因此使用原子类型。
	liveID atomic.Int32
	// offlineRev, offlineNeeded and offlineUUID hold the offline slot's
	// state as packed pack_uint revisions and a uuid string (libxapian's
	// offline_revision, offline_needed_revision and offline_uuid).
	// offlineRev、offlineNeeded 和 offlineUUID 保存离线 slot 的状态，
	// 以打包的 pack_uint 修订号和 uuid 字符串表示（libxapian 的
	// offline_revision、offline_needed_revision 和 offline_uuid）。
	offlineRev    string
	offlineNeeded string
	offlineUUID   string
	haveOffline   bool
	needCopyNext  bool
	// lastLiveChangeset is when the live slot was last advanced in place
	// (applied to the live slot directly, which requires readers to close).
	// lastLiveChangeset 是在线 slot 上次就地推进的时间
	// （直接应用到在线 slot 需要读者关闭）。
	lastLiveChangeset time.Time
	readerCloseTime   time.Duration
	// timeout bounds each socket read/write (Xapian's -t); 0 disables it.
	// timeout 限制每次 socket 读写（Xapian 的 -t）；0 表示禁用。
	timeout time.Duration
}

// ErrBadReplicaStub reports a replica stub file libxapian rejects with
// "Replica stub file must contain one entry which must be `auto`".
// ErrBadReplicaStub 报告 libxapian 会以
// "Replica stub file must contain one entry which must be `auto`" 拒绝的副本存根文件。
var ErrBadReplicaStub = errors.New("glass: Replica stub file must contain one entry which must be `auto`")

// parseStubLiveID validates a replica's XAPIANDB stub the way
// DatabaseReplica::Internal's constructor + read_stub_file do: exactly one
// entry, of type `auto`, pointing at replica_0 or replica_1.  Comments start
// with '#'.
// parseStubLiveID 校验副本的 XAPIANDB 存根，方式与
// DatabaseReplica::Internal 的构造函数 + read_stub_file 相同：恰好一条记录，
// 类型为 `auto`，指向 replica_0 或 replica_1。注释以 '#' 开头。
func parseStubLiveID(path string) (int, error) {
	data, err := os.ReadFile(filepath.Join(path, "XAPIANDB"))
	if err != nil {
		return 0, err
	}
	liveID := -1
	for _, raw := range splitLines(string(data)) {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Any entry other than a single well-formed `auto` is an error.
		// 除单个格式正确的 `auto` 之外的任何记录都是错误。
		rest, ok := trimPrefix(line, "auto ")
		if !ok {
			return 0, ErrBadReplicaStub
		}
		if liveID >= 0 {
			return 0, ErrBadReplicaStub
		}
		if !strings.HasSuffix(rest, "replica_0") && !strings.HasSuffix(rest, "replica_1") {
			return 0, fmt.Errorf("glass: Replica stub file must contain one entry which must be `auto` (%s: path not expected format)", filepath.Join(path, "XAPIANDB"))
		}
		liveID = int(rest[len(rest)-1] - '0')
	}
	if liveID < 0 {
		return 0, ErrBadReplicaStub
	}
	return liveID, nil
}

// openLiveVersion returns the live database's version, failing when the live
// database cannot be opened as libxapian opens it (all its tables must be
// readable).  A replica whose live slot is corrupt is healed by a full copy.
// openLiveVersion 返回在线数据库的版本；当在线数据库无法像 libxapian
// 那样打开时失败（其所有表都必须可读）。在线 slot 损坏的副本
// 会通过完整拷贝来修复。
func (r *Replica) openLiveVersion() (*Version, error) {
	v, err := ReadVersionFile(r.LivePath())
	if err != nil {
		return nil, err
	}
	for id := 0; id < NumTables; id++ {
		tb, err := OpenTable(r.LivePath(), id, v.Roots[id], v.Revision)
		if err != nil {
			return nil, err
		}
		if !tb.Empty() {
			// Touch the root so a truncated table file is noticed.
			// 触碰根块，以便发现被截断的表文件。
			if _, err := tb.readBlock(v.Roots[id].Root); err != nil {
				tb.Close()
				return nil, err
			}
		}
		tb.Close()
	}
	return v, nil
}

// NewReplica opens (creating if needed) a replica directory.  The directory
// holds XAPIANDB, replica_0 and replica_1.  A new replica gets an empty live
// database and a stub pointing at it, as Xapian::DatabaseReplica's
// constructor creates.
// NewReplica 打开（必要时创建）一个副本目录。该目录包含
// XAPIANDB、replica_0 和 replica_1。新副本会得到一个空的在线数据库
// 和一个指向它的存根，如同 Xapian::DatabaseReplica 的构造函数所创建的那样。
func NewReplica(path string) (*Replica, error) {
	_, statErr := os.Stat(path)
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	r := &Replica{path: path, readerCloseTime: 30 * time.Second}
	if !os.IsNotExist(statErr) {
		// Existing replica directory: the stub must be present and valid.
		// 已存在的副本目录：存根必须存在且有效。
		id, err := parseStubLiveID(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("glass: %s: DatabaseNotFoundError: Couldn't stat '%s'", path, filepath.Join(path, "XAPIANDB"))
			}
			return nil, err
		}
		r.liveID.Store(int32(id))
		return r, nil
	}
	// No stub yet: make replica_0 an empty database and point XAPIANDB at
	// it.  libxapian does this in DatabaseReplica::Internal's constructor.
	// 尚无存根：将 replica_0 制成空数据库，并让 XAPIANDB 指向它。
	// libxapian 在 DatabaseReplica::Internal 的构造函数中执行此操作。
	db, err := OpenWritable(filepath.Join(path, "replica_0"), Options{Create: true})
	if err != nil {
		return nil, err
	}
	if err := db.Close(); err != nil {
		return nil, err
	}
	r.liveID.Store(0)
	if err := r.writeStub(); err != nil {
		return nil, err
	}
	return r, nil
}

// resetConversation starts a new replication conversation.  libxapian's
// DatabaseReplica is created afresh for every update_from_master call, so the
// per-conversation state (offline slot bookkeeping, the reader-close timer,
// the live slot from the stub) starts over each time.
// resetConversation 开始一次新的复制会话。libxapian 的 DatabaseReplica
// 在每次 update_from_master 调用时都会重新创建，因此每次都会重置
// 会话级状态（离线 slot 的记录、读者关闭计时器、来自存根的在线 slot）。
func (r *Replica) resetConversation() {
	r.haveOffline = false
	r.needCopyNext = false
	r.offlineRev, r.offlineNeeded, r.offlineUUID = "", "", ""
	r.lastLiveChangeset = time.Time{}
	if id, err := parseStubLiveID(r.path); err == nil {
		r.liveID.Store(int32(id))
	}
}

// SetReaderCloseTime sets how long readers of the live slot are given to
// close before the slot is advanced in place (Xapian's -r).  Default 30s.
// SetReaderCloseTime 设置在线 slot 就地推进前留给读者的关闭时间
// （Xapian 的 -r）。默认 30 秒。
func (r *Replica) SetReaderCloseTime(d time.Duration) { r.readerCloseTime = d }

// SetTimeout sets the socket read/write timeout (Xapian's -t); 0 disables
// it.  A timeout is a network error, which the daemon retries.
// SetTimeout 设置 socket 读写超时（Xapian 的 -t）；0 表示禁用。
// 超时属于网络错误，守护进程会重试。
func (r *Replica) SetTimeout(d time.Duration) { r.timeout = d }

// timeoutConn applies a per-operation deadline so an idle connection fails
// like libxapian's SO_RCVTIMEO/SO_SNDTIMEO socket timeouts.
// timeoutConn 为每次操作应用截止时间，使空闲连接像 libxapian 的
// SO_RCVTIMEO/SO_SNDTIMEO socket 超时那样失败。
type timeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *timeoutConn) Read(p []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Read(p)
}

func (c *timeoutConn) Write(p []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetWriteDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Write(p)
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func trimPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}

// replicaStubBanner is the stub file header libxapian writes.
// replicaStubBanner 是 libxapian 写入的存根文件头。
const replicaStubBanner = "# Automatically generated by go-xapian-pure.\n" +
	"# Do not manually edit - replication operations may regenerate this file.\n"

// LivePath returns the path of the current live database.
// LivePath 返回当前在线数据库的路径。
func (r *Replica) LivePath() string {
	return filepath.Join(r.path, fmt.Sprintf("replica_%d", r.liveID.Load()))
}

func (r *Replica) offlinePath() string {
	return filepath.Join(r.path, fmt.Sprintf("replica_%d", r.liveID.Load()^1))
}

// RevisionInfo returns the packed uuid+revision of the live database, or
// "" when there is no live database (so a full copy is requested).
// RevisionInfo 返回在线数据库打包的 uuid+修订号；没有在线数据库时
// 返回 ""（以便请求完整拷贝）。
func (r *Replica) RevisionInfo() (string, error) {
	v, err := r.openLiveVersion()
	if err != nil {
		return "", nil
	}
	b := AppendString(nil, formatUUID(v.UUID))
	b = AppendUint(b, uint64(v.Revision))
	return string(b), nil
}

// Replicate synchronises the replica with master at addr (host:port) for the
// database named masterDB.  It returns what was transferred.
// Replicate 将副本与 addr（host:port）处 master 上名为 masterDB 的数据库
// 同步。它返回传输了什么。
func (r *Replica) Replicate(addr, masterDB string, forceCopy bool) (ReplicationInfo, error) {
	var info ReplicationInfo
	r.resetConversation()
	conn, err := net.DialTimeout("tcp", addr, replicationConnectTimeout)
	if err != nil {
		return info, err
	}
	if r.timeout > 0 {
		conn = &timeoutConn{Conn: conn, timeout: r.timeout}
	}
	defer conn.Close()
	c := newReplConn(conn, conn)
	request := ""
	if !forceCopy {
		request, err = r.RevisionInfo()
		if err != nil {
			return info, err
		}
	}
	if err := c.send('R', []byte(request)); err != nil {
		return info, err
	}
	if err := c.send('D', []byte(masterDB)); err != nil {
		return info, err
	}
	for {
		typ, err := c.sniff()
		if err != nil {
			return info, err
		}
		switch typ {
		case ReplEndOfChanges:
			if _, _, err := c.readMessage(); err != nil {
				return info, err
			}
			return info, nil
		case ReplFail:
			_, body, _ := c.readMessage()
			return info, fmt.Errorf("%w: %s", ErrReplicationFailed, body)
		case ReplDBHeader:
			if err := r.applyDBCopy(c, &info); err != nil {
				return info, err
			}
		case ReplChangeset:
			if r.needCopyNext {
				return info, replProtocolErr("Needed a database copy next")
			}
			if err := r.applyChangesetStream(c, &info); err != nil {
				return info, err
			}
		default:
			// libxapian sniffs the type and throws without reading the body
			// (so a bogus length cannot make it wait for gigabytes).
			// libxapian 嗅探类型后直接抛出，不读取 body
			// （这样伪造的长度无法让它等待数 GB 的数据）。
			return info, replProtocolErr("Unknown replication protocol message (%d)", typ)
		}
	}
}

// applyDBCopy receives a whole database copy into the offline slot, exactly
// like libxapian's apply_db_copy: the DB_HEADER names the uuid and revision
// of the copy, the files are written into the offline slot, and the DB_FOOTER
// names the revision the copy must reach before it may go live.
// applyDBCopy 将整个数据库拷贝接收到离线 slot，与 libxapian 的
// apply_db_copy 完全一致：DB_HEADER 给出拷贝的 uuid 和修订号，
// 文件写入离线 slot，DB_FOOTER 给出拷贝变为在线前必须达到的修订号。
func (r *Replica) applyDBCopy(c *replConn, info *ReplicationInfo) error {
	r.haveOffline = true
	r.lastLiveChangeset = time.Time{}
	dir := r.offlinePath()
	os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	typ, body, err := c.readMessage()
	if err != nil {
		return err
	}
	if typ != ReplDBHeader {
		return replProtocolErr("Expected replication protocol message type #%d, got #%d", ReplDBHeader, typ)
	}
	rr := NewReader(body)
	uuid := rr.Str()
	rev := rr.Uint()
	if rr.Err() != nil {
		return replProtocolErr("malformed DB_HEADER")
	}
	r.offlineUUID = string(uuid)
	r.offlineRev = string(AppendUint(nil, rev))
	for {
		typ, err := c.sniff()
		if err != nil {
			return err
		}
		switch typ {
		case ReplFail:
			_, body, _ := c.readMessage()
			r.removeOffline()
			return fmt.Errorf("%w: %s", ErrReplicationFailed, body)
		case ReplDBFooter:
			_, footer, _ := c.readMessage()
			r.offlineNeeded = string(footer)
			// apply_db_copy(): the footer ends the copy, so the next message
			// may be a changeset unless the uuid check below says otherwise.
			// apply_db_copy()：footer 结束这次拷贝，因此下一条消息
			// 可能是变更集，除非下面的 uuid 检查另有判断。
			r.needCopyNext = false
			info.FullcopyCount++
			got := r.offlineUUIDOf()
			if got == "" {
				r.removeOffline()
				return fmt.Errorf("glass: database copy is incomplete")
			}
			if got != r.offlineUUID {
				// The received database is not the one the header announced
				// (the master was replaced while the copy was being sent):
				// the next message must be another copy.
				// 收到的数据库不是头部宣告的那个
				// （拷贝发送期间 master 被替换）：
				// 下一条消息必须是另一个拷贝。
				r.removeOffline()
				r.needCopyNext = true
				return nil
			}
			if r.possiblyMakeOfflineLive() {
				info.Changed = true
			}
			return nil
		case ReplDBFilename:
			_, name, err := c.readMessage()
			if err != nil {
				return err
			}
			if containsDotDot(string(name)) {
				r.removeOffline()
				return replProtocolErr("Filename in database contains '..'")
			}
			typ2, err := c.sniff()
			if err != nil {
				return err
			}
			if typ2 != ReplDBFiledata {
				r.removeOffline()
				return replProtocolErr("Expected replication protocol message type #%d, got #%d", ReplDBFiledata, typ2)
			}
			f, err := os.OpenFile(filepath.Join(dir, string(name)), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
			if err != nil {
				return err
			}
			if err := c.copyBody(f); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
		default:
			r.removeOffline()
			return replProtocolErr("Unknown replication protocol message (%d)", typ)
		}
	}
}

// removeOffline discards the offline slot (libxapian's remove_offline_db).
// removeOffline 丢弃离线 slot（libxapian 的 remove_offline_db）。
func (r *Replica) removeOffline() {
	os.RemoveAll(r.offlinePath())
	r.haveOffline = false
}

// possiblyMakeOfflineLive swaps the offline slot in when it has reached the
// required revision and belongs to the same database as the copy announced.
// possiblyMakeOfflineLive 在离线 slot 已达到所需修订号，
// 且与宣告的拷贝属于同一数据库时，将其切换为在线。
func (r *Replica) possiblyMakeOfflineLive() bool {
	if !r.haveOffline || r.offlineRev == "" || r.offlineNeeded == "" {
		return false
	}
	if got := r.offlineUUIDOf(); got == "" || got != r.offlineUUID {
		return false
	}
	if !revisionAtLeast(r.offlineRev, r.offlineNeeded) {
		return false
	}
	r.liveID.Store(r.liveID.Load() ^ 1)
	r.haveOffline = false
	r.needCopyNext = false
	r.offlineRev, r.offlineNeeded, r.offlineUUID = "", "", ""
	r.writeStub()
	os.RemoveAll(r.offlinePath())
	return true
}

// offlineUUIDOf returns the uuid of the offline slot's database ("" when it
// has no valid database yet).
// offlineUUIDOf 返回离线 slot 数据库的 uuid
// （尚未拥有有效数据库时返回 ""）。
func (r *Replica) offlineUUIDOf() string {
	v, err := ReadVersionFile(r.offlinePath())
	if err != nil {
		return ""
	}
	return formatUUID(v.UUID)
}

// revisionAtLeast compares two packed pack_uint revision strings.
// revisionAtLeast 比较两个打包的 pack_uint 修订号字符串。
func revisionAtLeast(rev, target string) bool {
	if rev == "" {
		return false
	}
	rr := NewReader([]byte(rev))
	a := rr.Uint()
	if rr.Err() != nil {
		return false
	}
	if target == "" {
		return true
	}
	tr := NewReader([]byte(target))
	b := tr.Uint()
	return tr.Err() == nil && a >= b
}

// applyChangesetStream applies one changeset read from the connection,
// following libxapian: with no offline copy pending it is applied in place to
// the live slot (readers are given readerCloseTime to close between repeated
// applications), which is what a normal incremental sync does; with an
// offline copy pending (the master changed while copying) the changeset goes
// to the offline slot, which is promoted once it reaches the footer revision.
// applyChangesetStream 应用从连接读取的一个变更集，遵循 libxapian：
// 当没有待处理的离线拷贝时，就地应用到在线 slot
// （在重复应用之间给读者 readerCloseTime 的时间关闭），这是一次普通增量同步；
// 当有待处理的离线拷贝时（master 在拷贝期间发生变化），变更集
// 会发往离线 slot，待其达到 footer 修订号后再被提升为在线。
func (r *Replica) applyChangesetStream(c *replConn, info *ReplicationInfo) error {
	typ, body, err := c.nextMessageReader()
	if err != nil {
		return err
	}
	if typ != ReplChangeset {
		return replProtocolErr("Expected replication protocol message type #%d, got #%d", ReplChangeset, typ)
	}
	if !r.haveOffline {
		if !r.lastLiveChangeset.IsZero() {
			if d := time.Until(r.lastLiveChangeset.Add(r.readerCloseTime)); d > 0 {
				time.Sleep(d)
			}
		}
		if _, err := applyChangesetFromReader(r.LivePath(), body, true); err != nil {
			return changesetStreamError(err)
		}
		r.lastLiveChangeset = time.Now()
		info.ChangesetCount++
		info.Changed = true
		return nil
	}
	// The offline copy is applied without checking its start revision: a
	// commit racing the copy can have installed a newer version file in the
	// copied files, and libxapian's valid=false path relies on the changeset
	// sequence bringing it to the footer revision.
	// 离线拷贝应用时不检查其起始修订号：与拷贝并发的提交可能已在
	// 拷贝的文件中安装了更新的版本文件，而 libxapian 的 valid=false 路径
	// 依赖变更集序列将其带到 footer 修订号。
	endRev, err := applyChangesetFromReader(r.offlinePath(), body, false)
	if err != nil {
		return changesetStreamError(err)
	}
	r.offlineRev = string(AppendUint(nil, uint64(endRev)))
	info.ChangesetCount++
	if r.possiblyMakeOfflineLive() {
		info.Changed = true
	}
	return nil
}

// changesetStreamError maps malformed changesets (libxapian's NetworkError
// cases) to retryable protocol errors; local file errors stay local.
// changesetStreamError 将格式错误的变更集（libxapian 的 NetworkError
// 情况）映射为可重试的协议错误；本地文件错误保持为本地错误。
func changesetStreamError(err error) error {
	if errors.Is(err, ErrBadChangeset) || errors.Is(err, ErrChangesetRevision) {
		return replProtocolErr("%v", err)
	}
	return err
}

// writeStub points XAPIANDB at the live slot (libxapian's stub format).
// writeStub 让 XAPIANDB 指向在线 slot（libxapian 的存根格式）。
func (r *Replica) writeStub() error {
	stub := filepath.Join(r.path, "XAPIANDB")
	tmp := stub + ".tmp"
	content := replicaStubBanner + "auto replica_" + string(rune('0'+r.liveID.Load())) + "\n"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, stub)
}

// LiveRevision returns the live database's revision and uuid.
// LiveRevision 返回在线数据库的修订号和 uuid。
func (r *Replica) LiveRevision() (uint32, string, error) {
	v, err := ReadVersionFile(r.LivePath())
	if err != nil {
		return 0, "", err
	}
	return v.Revision, formatUUID(v.UUID), nil
}
