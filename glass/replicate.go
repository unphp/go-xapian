// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_databasereplicator.cc, api/replication.cc.
// replication protocol
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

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

// replicationConnectTimeout is the connect timeout the native tool uses
// (ReplicateTcpClient is constructed with timeout_connect = 10.0).
const replicationConnectTimeout = 10 * time.Second

// Replication reply types.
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
const maxDBCopiesPerConversation = 5

// dbCopyFiles is the file order libxapian sends a whole database in.
var dbCopyFiles = []string{
	"termlist.glass", "synonym.glass", "spelling.glass", "docdata.glass",
	"position.glass", "postlist.glass", "iamglass",
}

// replConn frames replication messages over a stream.
type replConn struct {
	r *chunkReader
	w io.Writer
}

func newReplConn(r io.Reader, w io.Writer) *replConn {
	return &replConn{r: newChunkReader(r), w: w}
}

// readMessage returns the next message's type and body.
func (c *replConn) readMessage() (byte, []byte, error) { return c.r.next() }

// copyBody copies the body of the current (already peeked) message to w
// without buffering it all in memory, matching libxapian's receive_file.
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
func (c *replConn) nextMessageReader() (byte, io.Reader, error) {
	typ, err := c.r.peek()
	if err != nil {
		return 0, nil, err
	}
	return typ, &messageReader{r: c.r}, nil
}

// messageReader exposes the body of the current replication message as an
// io.Reader without buffering it whole (libxapian's get_message_chunk).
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
func (c *replConn) sniff() (byte, error) { return c.r.peek() }

// send writes a message.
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
	_, err = io.CopyN(c.w, f, st.Size())
	return err
}

// sendOpenedFile streams an already-open file as one message.  The caller
// supplies the size so a concurrent atomic replacement of the path cannot
// affect the stream (libxapian sends changesets from an fd opened first).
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
type chunkReader struct {
	r      io.Reader
	buf    []byte
	typ    byte
	left   uint64
	header bool // true once the current message's header has been read
	eof    bool
}

func newChunkReader(r io.Reader) *chunkReader { return &chunkReader{r: r} }

// peek reads the next message's header if needed and returns its type.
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
const maxChunkBody = 64 << 20

// next returns the whole next message.
func (c *chunkReader) next() (byte, []byte, error) {
	typ, err := c.peek()
	if err != nil {
		return 0, nil, err
	}
	// The length is untrusted: never allocate it up front.  Grow the
	// buffer from the bytes that actually arrive and refuse oversized
	// messages (every message in this protocol is far smaller than this).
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
func (c *chunkReader) remaining() uint64 { return c.left }

// ReplicationInfo reports what a synchronisation did (the three fields of
// Xapian::ReplicationInfo: the number of changesets applied, the number of
// whole database copies received, and whether the live database changed).
// The serving side reports the same fields (ServeReplicationWithInfo),
// mirroring DatabaseMaster::write_changesets_to_fd.
type ReplicationInfo struct {
	ChangesetCount int
	FullcopyCount  int
	Changed        bool
}

// Clear resets the counts and the changed flag, like
// Xapian::ReplicationInfo::clear.
func (info *ReplicationInfo) Clear() {
	info.ChangesetCount = 0
	info.FullcopyCount = 0
	info.Changed = false
}

// ErrReplicationProtocol marks a replication protocol or connection failure
// (the equivalent of Xapian::NetworkError): the daemon logs it and retries,
// while local database errors stop it.
var ErrReplicationProtocol = errors.New("glass: replication protocol error")

func replProtocolErr(format string, args ...interface{}) error {
	return fmt.Errorf("%w: %s", ErrReplicationProtocol, fmt.Sprintf(format, args...))
}

// ServeReplication handles one replication client on conn, serving databases
// found under rootDir (the server's database parent directory, as in
// xapian-replicate-server DATABASE_PARENT_DIRECTORY).
func ServeReplication(rootDir string, conn net.Conn) error {
	_, err := ServeReplicationWithInfo(rootDir, conn)
	return err
}

// ServeReplicationWithInfo is ServeReplication, also returning the
// ReplicationInfo the master side reports: the counts and changed flag that
// DatabaseMaster::write_changesets_to_fd fills in.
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
		return info, replProtocolErr("dbname contained '..'")
	}
	return writeChangesets(filepath.Join(rootDir, dbname), request, c)
}

// containsDotDot mirrors libxapian's dbname.find("..") != npos check.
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
func writeChangesets(dbDir string, request []byte, c *replConn) (ReplicationInfo, error) {
	var info ReplicationInfo
	// DatabaseMaster opens the database with Xapian::Database(path); whatever
	// cannot be opened is reported as REPL_REPLY_FAIL "Can't open database: "
	// followed by libxapian's message.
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
type Replica struct {
	path string
	// liveID is the live slot (0/1).  It is read by LivePath() from any
	// goroutine while Replicate() (daemon goroutine) switches slots, hence
	// atomic.
	liveID atomic.Int32
	// offlineRev, offlineNeeded and offlineUUID hold the offline slot's
	// state as packed pack_uint revisions and a uuid string (libxapian's
	// offline_revision, offline_needed_revision and offline_uuid).
	offlineRev    string
	offlineNeeded string
	offlineUUID   string
	haveOffline   bool
	needCopyNext  bool
	// lastLiveChangeset is when the live slot was last advanced in place
	// (applied to the live slot directly, which requires readers to close).
	lastLiveChangeset time.Time
	readerCloseTime   time.Duration
	// timeout bounds each socket read/write (Xapian's -t); 0 disables it.
	timeout time.Duration
}

// ErrBadReplicaStub reports a replica stub file libxapian rejects with
// "Replica stub file must contain one entry which must be `auto`".
var ErrBadReplicaStub = errors.New("glass: Replica stub file must contain one entry which must be `auto`")

// parseStubLiveID validates a replica's XAPIANDB stub the way
// DatabaseReplica::Internal's constructor + read_stub_file do: exactly one
// entry, of type `auto`, pointing at replica_0 or replica_1.  Comments start
// with '#'.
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
func NewReplica(path string) (*Replica, error) {
	_, statErr := os.Stat(path)
	if err := os.MkdirAll(path, 0o755); err != nil {
		return nil, err
	}
	r := &Replica{path: path, readerCloseTime: 30 * time.Second}
	if !os.IsNotExist(statErr) {
		// Existing replica directory: the stub must be present and valid.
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
func (r *Replica) SetReaderCloseTime(d time.Duration) { r.readerCloseTime = d }

// SetTimeout sets the socket read/write timeout (Xapian's -t); 0 disables
// it.  A timeout is a network error, which the daemon retries.
func (r *Replica) SetTimeout(d time.Duration) { r.timeout = d }

// timeoutConn applies a per-operation deadline so an idle connection fails
// like libxapian's SO_RCVTIMEO/SO_SNDTIMEO socket timeouts.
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
const replicaStubBanner = "# Automatically generated by go-xapian-pure.\n" +
	"# Do not manually edit - replication operations may regenerate this file.\n"

// LivePath returns the path of the current live database.
func (r *Replica) LivePath() string {
	return filepath.Join(r.path, fmt.Sprintf("replica_%d", r.liveID.Load()))
}

func (r *Replica) offlinePath() string {
	return filepath.Join(r.path, fmt.Sprintf("replica_%d", r.liveID.Load()^1))
}

// RevisionInfo returns the packed uuid+revision of the live database, or
// "" when there is no live database (so a full copy is requested).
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
			return info, replProtocolErr("Unknown replication protocol message (%d)", typ)
		}
	}
}

// applyDBCopy receives a whole database copy into the offline slot, exactly
// like libxapian's apply_db_copy: the DB_HEADER names the uuid and revision
// of the copy, the files are written into the offline slot, and the DB_FOOTER
// names the revision the copy must reach before it may go live.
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
func (r *Replica) removeOffline() {
	os.RemoveAll(r.offlinePath())
	r.haveOffline = false
}

// possiblyMakeOfflineLive swaps the offline slot in when it has reached the
// required revision and belongs to the same database as the copy announced.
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
func (r *Replica) offlineUUIDOf() string {
	v, err := ReadVersionFile(r.offlinePath())
	if err != nil {
		return ""
	}
	return formatUUID(v.UUID)
}

// revisionAtLeast compares two packed pack_uint revision strings.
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
func changesetStreamError(err error) error {
	if errors.Is(err, ErrBadChangeset) || errors.Is(err, ErrChangesetRevision) {
		return replProtocolErr("%v", err)
	}
	return err
}

// writeStub points XAPIANDB at the live slot (libxapian's stub format).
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
func (r *Replica) LiveRevision() (uint32, string, error) {
	v, err := ReadVersionFile(r.LivePath())
	if err != nil {
		return 0, "", err
	}
	return v.Revision, formatUUID(v.UUID), nil
}
