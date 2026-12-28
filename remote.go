// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Original implementation; not a port of a libxapian source file.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 原始实现；并非对 libxapian 源文件的移植。

package xapian

import (
	"errors"
	"io"
	"net"
	"net/rpc"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// Remote database support.
//
// This is a pure-Go remote backend: a read-only Database handle whose storage
// calls are forwarded over a net/rpc (gob) connection to a process serving a
// pure-Go database.  Two transports are provided, mirroring Xapian's
// Remote::open interface: TCP and "prog" (spawn a server program and speak
// over its stdin/stdout).  NOTE: the wire protocol is this package's own; it
// is intentionally NOT compatible with Xapian's xapian-progsrv protocol.
// 远程数据库支持。
//
// 这是一个纯 Go 的远程后端：一个只读的 Database 句柄，其存储调用通过
// net/rpc（gob）连接转发给运行纯 Go 数据库的服务进程。提供两种传输方式，
// 对应 Xapian 的 Remote::open 接口：TCP 和 "prog"（启动服务程序并通过其
// stdin/stdout 通信）。注意：线上协议是本包自己的，特意不兼容
// Xapian 的 xapian-progsrv 协议。

const defaultRemoteTimeout = 10 * time.Second

type remoteConfig struct {
	timeout time.Duration
}

// RemoteOption configures remote database connections.
// RemoteOption 配置远程数据库连接。
type RemoteOption func(*remoteConfig)

// WithRemoteTimeout sets the timeout for connecting and for individual remote
// operations (0 means no timeout).  Default is 10 seconds.
// WithRemoteTimeout 设置连接以及单次远程操作的超时（0 表示不超时）。
// 默认为 10 秒。
func WithRemoteTimeout(d time.Duration) RemoteOption {
	return func(c *remoteConfig) { c.timeout = d }
}

func remoteConfigWith(opts []RemoteOption) remoteConfig {
	cfg := remoteConfig{timeout: defaultRemoteTimeout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return cfg
}

// RPC payload helper types.  Fields must be exported for gob; the struct
// types themselves stay unexported.
// RPC 负载辅助类型。字段必须导出以供 gob 使用；结构体类型
// 本身保持未导出。
type RemoteStats struct {
	DocCount    uint32
	NextDocID   uint32
	TotalDocLen uint64
	AvgDocLen   float64
}

type RemoteTermInfoReply struct {
	Found    bool
	DocFreq  uint32
	TotalWdf uint64
}

type RemoteGetDocReply struct {
	Found bool
	Doc   *docRecord
}

// remoteService is the server-side RPC receiver.
// remoteService 是服务端的 RPC 接收者。
type remoteService struct {
	st storage
	ex extraStorage // nil when the database has no spelling/synonym tables（中文：当数据库没有拼写/同义词表时为 nil）
}

func newRemoteService(db *Database) *remoteService {
	svc := &remoteService{st: db.st}
	if ex, ok := db.st.(extraStorage); ok {
		svc.ex = ex
	}
	return svc
}

func (s *remoteService) Stats(_ int, reply *RemoteStats) error {
	reply.DocCount = s.st.DocCount()
	reply.NextDocID = s.st.NextDocID()
	reply.TotalDocLen = s.st.TotalDocLen()
	reply.AvgDocLen = s.st.AvgDocLen()
	return nil
}

func (s *remoteService) TermInfo(term string, reply *RemoteTermInfoReply) error {
	ti, ok := s.st.TermInfo(term)
	reply.Found = ok
	reply.DocFreq = ti.DocFreq
	reply.TotalWdf = ti.TotalWdf
	return nil
}

func (s *remoteService) AllTerms(_ int, reply *[]string) error {
	*reply = s.st.AllTerms()
	return nil
}

func (s *remoteService) Postings(term string, reply *[]posting) error {
	pl, err := s.st.Postings(term)
	if err != nil {
		return err
	}
	*reply = pl
	return nil
}

func (s *remoteService) GetDoc(docID uint32, reply *RemoteGetDocReply) error {
	rec, err := s.st.GetDoc(docID)
	if err != nil {
		return err
	}
	reply.Found = rec != nil
	reply.Doc = rec
	return nil
}

func (s *remoteService) SpellingFreq(word string, reply *uint32) error {
	if s.ex == nil {
		return errors.New("spelling dictionary not supported by this database")
	}
	*reply = s.ex.SpellingFreq(word)
	return nil
}

func (s *remoteService) Spellings(_ int, reply *[]spellingEntry) error {
	if s.ex == nil {
		return errors.New("spelling dictionary not supported by this database")
	}
	*reply = s.ex.Spellings()
	return nil
}

func (s *remoteService) Synonyms(term string, reply *[]string) error {
	if s.ex == nil {
		return errors.New("synonym table not supported by this database")
	}
	*reply = s.ex.Synonyms(term)
	return nil
}

func (s *remoteService) SynonymKeys(_ int, reply *[]string) error {
	if s.ex == nil {
		return errors.New("synonym table not supported by this database")
	}
	*reply = s.ex.SynonymKeys()
	return nil
}

// ServeRemote serves one remote client over rwc.  It blocks until the client
// disconnects or the stream fails, then closes rwc.
// ServeRemote 在 rwc 上服务一个远程客户端。它阻塞直到客户端断开或流失败，
// 然后关闭 rwc。
func ServeRemote(db *Database, rwc io.ReadWriteCloser) error {
	if db == nil || db.st == nil {
		return newError("InvalidArgumentError", "ServeRemote: nil database")
	}
	if rwc == nil {
		return newError("InvalidArgumentError", "ServeRemote: nil stream")
	}
	server := rpc.NewServer()
	if err := server.RegisterName("Xapian", newRemoteService(db)); err != nil {
		return err
	}
	server.ServeConn(rwc)
	_ = rwc.Close()
	return nil
}

// stdioReadWriteCloser adapts the process's stdin/stdout to an
// io.ReadWriteCloser.  Close is a no-op: closing the standard streams would be
// surprising for an in-process server.
// stdioReadWriteCloser 将进程的 stdin/stdout 适配为 io.ReadWriteCloser。
// Close 是空操作：关闭标准流对进程内服务而言会令人意外。
type stdioReadWriteCloser struct {
	r io.Reader
	w io.Writer
}

func (s *stdioReadWriteCloser) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *stdioReadWriteCloser) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *stdioReadWriteCloser) Close() error                { return nil }

// ServeRemoteStdio serves one remote client over os.Stdin/stdout.  This is the
// transport used by OpenRemoteProg.
// ServeRemoteStdio 通过 os.Stdin/stdout 服务一个远程客户端。这是
// OpenRemoteProg 使用的传输方式。
func ServeRemoteStdio(db *Database) error {
	return ServeRemote(db, &stdioReadWriteCloser{r: os.Stdin, w: os.Stdout})
}

// remoteStorage forwards storage calls to the RPC service.
// remoteStorage 将存储调用转发给 RPC 服务。
type remoteStorage struct {
	client  *rpc.Client
	timeout time.Duration
	closeFn func() error

	mu     sync.Mutex
	closed bool
	stats  *RemoteStats
}

func (r *remoteStorage) call(method string, args, reply any) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return ErrClosed
	}
	r.mu.Unlock()

	if r.timeout <= 0 {
		if err := r.client.Call(method, args, reply); err != nil {
			return wrapRemoteError(err)
		}
		return nil
	}
	done := r.client.Go(method, args, reply, make(chan *rpc.Call, 1))
	select {
	case <-done.Done:
		if done.Error != nil {
			return wrapRemoteError(done.Error)
		}
		return nil
	case <-time.After(r.timeout):
		_ = r.client.Close()
		return newError("NetworkTimeoutError", "remote call %s timed out after %s", method, r.timeout)
	}
}

func wrapRemoteError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, rpc.ErrShutdown) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return newError("NetworkError", "remote database connection closed: %v", err)
	}
	return newError("NetworkError", "remote database error: %v", err)
}

func (r *remoteStorage) getStats() (RemoteStats, error) {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return RemoteStats{}, ErrClosed
	}
	if r.stats != nil {
		s := *r.stats
		r.mu.Unlock()
		return s, nil
	}
	r.mu.Unlock()

	var s RemoteStats
	if err := r.call("Xapian.Stats", 0, &s); err != nil {
		return RemoteStats{}, err
	}
	r.mu.Lock()
	if r.stats == nil {
		r.stats = &s
	}
	s = *r.stats
	r.mu.Unlock()
	return s, nil
}

func (r *remoteStorage) DocCount() uint32 {
	s, err := r.getStats()
	if err != nil {
		return 0
	}
	return s.DocCount
}

func (r *remoteStorage) NextDocID() uint32 {
	s, err := r.getStats()
	if err != nil {
		return 0
	}
	return s.NextDocID
}

func (r *remoteStorage) TotalDocLen() uint64 {
	s, err := r.getStats()
	if err != nil {
		return 0
	}
	return s.TotalDocLen
}

func (r *remoteStorage) AvgDocLen() float64 {
	s, err := r.getStats()
	if err != nil {
		return 0
	}
	return s.AvgDocLen
}

func (r *remoteStorage) TermInfo(term string) (termInfo, bool) {
	var reply RemoteTermInfoReply
	if err := r.call("Xapian.TermInfo", term, &reply); err != nil || !reply.Found {
		return termInfo{}, false
	}
	return termInfo{DocFreq: reply.DocFreq, TotalWdf: reply.TotalWdf}, true
}

func (r *remoteStorage) AllTerms() []string {
	var terms []string
	if err := r.call("Xapian.AllTerms", 0, &terms); err != nil {
		return nil
	}
	return terms
}

func (r *remoteStorage) Postings(term string) ([]posting, error) {
	var posts []posting
	if err := r.call("Xapian.Postings", term, &posts); err != nil {
		return nil, err
	}
	return posts, nil
}

func (r *remoteStorage) GetDoc(docID uint32) (*docRecord, error) {
	var reply RemoteGetDocReply
	if err := r.call("Xapian.GetDoc", docID, &reply); err != nil {
		return nil, err
	}
	if !reply.Found {
		return nil, nil
	}
	return reply.Doc, nil
}

func (r *remoteStorage) Add(*docRecord, []termPosting) (uint32, error) {
	return 0, newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) Replace(uint32, *docRecord, []termPosting) error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) Delete(uint32) error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) Commit() error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) Close() error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return nil
	}
	r.closed = true
	client := r.client
	closeFn := r.closeFn
	r.mu.Unlock()

	var err error
	if client != nil {
		err = client.Close()
	}
	if closeFn != nil {
		if e := closeFn(); err == nil {
			err = e
		}
	}
	return err
}

// --- extraStorage (read-only) ---
// --- extraStorage（只读）---

func (r *remoteStorage) AddSpelling(string, uint32) error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) RemoveSpelling(string, uint32) (uint32, error) {
	return 0, newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) SpellingFreq(word string) uint32 {
	var f uint32
	if err := r.call("Xapian.SpellingFreq", word, &f); err != nil {
		return 0
	}
	return f
}

func (r *remoteStorage) Spellings() []spellingEntry {
	var out []spellingEntry
	if err := r.call("Xapian.Spellings", 0, &out); err != nil {
		return nil
	}
	return out
}

func (r *remoteStorage) AddSynonym(string, string) error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) RemoveSynonym(string, string) error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) ClearSynonyms(string) error {
	return newError("InvalidOperationError", "remote database is read-only")
}

func (r *remoteStorage) Synonyms(term string) []string {
	var out []string
	if err := r.call("Xapian.Synonyms", term, &out); err != nil {
		return nil
	}
	return out
}

func (r *remoteStorage) SynonymKeys() []string {
	var out []string
	if err := r.call("Xapian.SynonymKeys", 0, &out); err != nil {
		return nil
	}
	return out
}

var _ storage = (*remoteStorage)(nil)
var _ extraStorage = (*remoteStorage)(nil)

// OpenRemoteConn wraps an existing stream (for tests or custom transports) and
// validates the connection with a Stats call.
// OpenRemoteConn 包装一个已有的流（用于测试或自定义传输），
// 并通过一次 Stats 调用验证连接。
func OpenRemoteConn(rwc io.ReadWriteCloser) (*Database, error) {
	cfg := remoteConfig{timeout: defaultRemoteTimeout}
	return openRemoteConn(rwc, cfg, nil)
}

func openRemoteConn(rwc io.ReadWriteCloser, cfg remoteConfig, closeFn func() error) (*Database, error) {
	rs := &remoteStorage{client: rpc.NewClient(rwc), timeout: cfg.timeout, closeFn: closeFn}
	if _, err := rs.getStats(); err != nil {
		_ = rs.Close()
		return nil, err
	}
	return &Database{st: rs, writable: false}, nil
}

// OpenRemoteTCP opens a read-only handle to a remote database served over TCP
// at host:port.  opts configure timeouts.
// OpenRemoteTCP 打开 host:port 上通过 TCP 提供服务的远程数据库的只读句柄。
// opts 用于配置超时。
func OpenRemoteTCP(host string, port int, opts ...RemoteOption) (*Database, error) {
	cfg := remoteConfigWith(opts)
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	conn, err := net.DialTimeout("tcp", addr, cfg.timeoutOrNoLimit())
	if err != nil {
		return nil, newError("NetworkError", "cannot connect to remote database at %s: %v", addr, err)
	}
	return openRemoteConn(conn, cfg, nil)
}

func (c remoteConfig) timeoutOrNoLimit() time.Duration {
	if c.timeout <= 0 {
		return 0
	}
	return c.timeout
}

// OpenRemoteProg spawns program with args and speaks the remote protocol over
// its stdin/stdout.  The server program is expected to implement the protocol
// (see cmd/xapian-remoteserver); it is killed when the returned Database is
// closed if it has not already exited.
// OpenRemoteProg 启动 program 并传入 args，通过其 stdin/stdout 使用远程协议。
// 服务程序应当实现该协议（见 cmd/xapian-remoteserver）；返回的 Database
// 关闭时，若该进程尚未退出，它会被杀掉。
func OpenRemoteProg(program string, args []string, opts ...RemoteOption) (*Database, error) {
	cfg := remoteConfigWith(opts)
	cmd := exec.Command(program, args...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, newError("NetworkError", "cannot create stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, newError("NetworkError", "cannot create stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, newError("NetworkError", "cannot start remote server %q: %v", program, err)
	}
	rwc := &pipeReadWriteCloser{r: stdout, w: stdin}
	grace := cfg.timeout
	if grace <= 0 {
		// A zero (unlimited) RPC timeout must not make Close's process wait
		// instant, but it should still not block forever on a stuck server.
		// 零值（不限制）的 RPC 超时不应让 Close 等待进程的时间为零，
		// 但它仍不应在一个卡住的服务上永远阻塞。
		grace = 2 * time.Second
	}
	waitFn := func() error {
		// The process should exit when its stdin/stdout are closed.  Give it a
		// bounded grace period, then kill it so Close cannot hang forever.
		// 进程在其 stdin/stdout 关闭后应当退出。给它一段有界的宽限期，
		// 然后杀掉它，这样 Close 不会永远挂起。
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			return err
		case <-time.After(grace):
			_ = cmd.Process.Kill()
			return <-done
		}
	}
	db, err := openRemoteConn(rwc, cfg, waitFn)
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	return db, nil
}

// pipeReadWriteCloser combines a read pipe and a write pipe.
// pipeReadWriteCloser 组合一个读管道和一个写管道。
type pipeReadWriteCloser struct {
	r io.ReadCloser
	w io.WriteCloser
}

func (p *pipeReadWriteCloser) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeReadWriteCloser) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *pipeReadWriteCloser) Close() error {
	e1 := p.r.Close()
	e2 := p.w.Close()
	if e1 != nil {
		return e1
	}
	return e2
}
