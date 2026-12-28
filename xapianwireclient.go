// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: net/remoteconnection.cc, api/remotedatabase.cc, net/tcpclient.cc.
// remote protocol client
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：net/remoteconnection.cc、api/remotedatabase.cc、net/tcpclient.cc。
// 远程协议客户端

package xapian

// Client side of Xapian's remote protocol: a storage implementation that talks
// to a native xapian-tcpsrv / xapian-progsrv (or to ServeXapianWire).  Queries
// are evaluated by the server through MSG_QUERY, exactly like Xapian's own
// RemoteDatabase, so the client only transfers the result page.
// Xapian 远程协议的客户端：一个与原生 xapian-tcpsrv / xapian-progsrv
// （或 ServeXapianWire）通信的存储实现。查询由服务器通过 MSG_QUERY 求值，
// 与 Xapian 自带的 RemoteDatabase 完全一样，因此客户端只需传输结果页。

import (
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"sync"
)

// remoteMSetProvider is implemented by storages that evaluate a whole query
// remotely and return only the requested page of results.
// remoteMSetProvider 由这样的存储实现：它在远程求值整个查询，
// 只返回所请求的结果页。
type remoteMSetProvider interface {
	RemoteMSet(node *queryNode, first, maxItems uint, rset []uint32,
		sortByValue bool, slot ValueSlot, reverse bool, opts remoteMSetOptions) (remoteMSetReply, error)
}

// remoteMSetOptions carries Xapian::Enquire result-shaping settings over
// the wire (collapse key, cutoffs, check_at_least).
// remoteMSetOptions 通过线路传递 Xapian::Enquire 的结果整形设置
// （折叠键、截断阈值、check_at_least）。
type remoteMSetOptions struct {
	collapseKey   ValueSlot
	collapseMax   uint
	checkAtLeast  uint
	percentCutoff int
	weightCutoff  float64
}

// remoteMSetReply is the server-side result of one MSG_QUERY exchange.
// remoteMSetReply 是一次 MSG_QUERY 交换的服务器端结果。
type remoteMSetReply struct {
	hits                    []Result
	lower, estimated, upper uint
	uncollapsed             uint
	maxAttained             float64
	stats                   *wireStats
}

// wireRemoteStorage speaks Xapian's remote protocol as a client.
// wireRemoteStorage 作为客户端使用 Xapian 的远程协议。
type wireRemoteStorage struct {
	conn     *wireConn
	closer   io.Closer
	writable bool

	mu sync.Mutex

	// Database statistics from the latest REPLY_UPDATE.
	// 来自最近一次 REPLY_UPDATE 的数据库统计信息。
	docCount    uint32
	lastDocID   uint32
	totalLength uint64
	hasPosition bool
	uuid        string

	// Cached reads (invalidated after writes and reopen).
	// 缓存的读取结果（在写入和重新打开后失效）。
	termInfo   map[string]termInfo
	allTerms   []string
	postings   map[string][]posting
	docLengths map[uint32]uint32
}

var _ storage = (*wireRemoteStorage)(nil)
var _ extraStorage = (*wireRemoteStorage)(nil)
var _ remoteMSetProvider = (*wireRemoteStorage)(nil)

// ErrRemoteUnsupported is returned for operations the Xapian remote protocol
// has no message for.
// 对于 Xapian 远程协议没有对应消息的操作，返回 ErrRemoteUnsupported。
var ErrRemoteUnsupported = errors.New("xapian: operation not supported over the remote protocol")

// OpenRemoteXapian opens a native Xapian remote server (xapian-tcpsrv) at
// host:port, or a ServeXapianWire endpoint, using Xapian's own wire protocol.
// The database is read-only; use OpenRemoteXapianWritable for write access.
// OpenRemoteXapian 使用 Xapian 自己的线路协议，在 host:port 打开原生
// Xapian 远程服务器（xapian-tcpsrv）或 ServeXapianWire 端点。数据库为
// 只读；需要写权限请使用 OpenRemoteXapianWritable。
func OpenRemoteXapian(host string, port int, opts ...RemoteOption) (*Database, error) {
	cfg := remoteConfigWith(opts)
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), cfg.timeoutOrNoLimit())
	if err != nil {
		return nil, newError("NetworkError", "Couldn't connect to %s:%d: %v", host, port, err)
	}
	return dialXapianWire(conn, false)
}

// OpenRemoteXapianWritable is OpenRemoteXapian with write access
// (Xapian::Remote::open_writable).  The server must hold a writable database.
// OpenRemoteXapianWritable 是带写权限的 OpenRemoteXapian
// （Xapian::Remote::open_writable）。服务器必须持有可写数据库。
func OpenRemoteXapianWritable(host string, port int, opts ...RemoteOption) (*Database, error) {
	cfg := remoteConfigWith(opts)
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), cfg.timeoutOrNoLimit())
	if err != nil {
		return nil, newError("NetworkError", "Couldn't connect to %s:%d: %v", host, port, err)
	}
	return dialXapianWire(conn, true)
}

// OpenRemoteXapianProg runs program (an xapian-progsrv style server speaking
// on stdin/stdout) and opens its database.
// OpenRemoteXapianProg 运行 program（通过 stdin/stdout 通信的
// xapian-progsrv 风格服务器）并打开其数据库。
func OpenRemoteXapianProg(program string, args []string, opts ...RemoteOption) (*Database, error) {
	cmd := exec.Command(program, args...)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, newError("NetworkError", "Couldn't run %s: %v", program, err)
	}
	p := &progPipe{r: stdout, w: stdin, done: func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	}}
	return dialXapianWire(p, false)
}

// progPipe adapts a child process's stdio to an io.ReadWriteCloser.
// progPipe 将子进程的 stdio 适配为 io.ReadWriteCloser。
type progPipe struct {
	r    io.ReadCloser
	w    io.WriteCloser
	done func()
}

func (p *progPipe) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *progPipe) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p *progPipe) Close() error {
	err := p.w.Close()
	p.done()
	return err
}

func dialXapianWire(rwc io.ReadWriteCloser, writable bool) (*Database, error) {
	s := &wireRemoteStorage{
		conn:       newWireConn(rwc),
		closer:     rwc,
		termInfo:   map[string]termInfo{},
		postings:   map[string][]posting{},
		docLengths: map[uint32]uint32{},
	}
	// Handshake: the server greets us with REPLY_UPDATE.
	// 握手：服务器以 REPLY_UPDATE 向我们问候。
	typ, body, err := s.conn.readMessage()
	if err != nil {
		_ = rwc.Close()
		return nil, newError("NetworkError", "handshake failed: %v", err)
	}
	if err := s.applyUpdate(typ, body); err != nil {
		_ = rwc.Close()
		return nil, err
	}
	if writable {
		if _, err := s.roundTrip(msgWriteAccess, nil, replyUpdate); err != nil {
			_ = rwc.Close()
			return nil, err
		}
		s.writable = true
	}
	return &Database{st: s, writable: writable}, nil
}

// applyUpdate consumes a REPLY_UPDATE body.
// applyUpdate 处理 REPLY_UPDATE 消息体。
func (s *wireRemoteStorage) applyUpdate(typ byte, body []byte) error {
	if typ != replyUpdate {
		if typ == replyException {
			return wrapWireError(body, "")
		}
		return newError("NetworkError", "Expected REPLY_UPDATE, got %d", typ)
	}
	r := &wireReader{b: body}
	major, minor := r.byteVal(), r.byteVal()
	if r.err != nil || major != xapianProtocolMajor || minor < xapianProtocolMinor {
		return newError("NetworkError",
			"Server supports protocol version %d.%d - client is using %d.%d",
			major, minor, xapianProtocolMajor, xapianProtocolMinor)
	}
	s.docCount = uint32(r.uint())
	s.lastDocID = s.docCount + uint32(r.uint())
	r.uint() // doclen lower bound （中文：doclen 下界）
	r.uint() // doclen upper bound delta （中文：doclen 上界增量）
	s.hasPosition = r.boolean()
	s.totalLength = r.uint()
	s.uuid = string(r.rest())
	if r.err != nil {
		return newError("NetworkError", "Bad stats update message received")
	}
	s.invalidate()
	return nil
}

// invalidate drops cached reads.
// invalidate 丢弃缓存的读取结果。
func (s *wireRemoteStorage) invalidate() {
	s.termInfo = map[string]termInfo{}
	s.allTerms = nil
	s.postings = map[string][]posting{}
	s.docLengths = map[uint32]uint32{}
}

// roundTrip sends one message and waits for the expected reply type.
// roundTrip 发送一条消息并等待预期类型的回复。
func (s *wireRemoteStorage) roundTrip(msg byte, body []byte, expect byte) ([]byte, error) {
	if err := s.conn.send(msg, body); err != nil {
		return nil, newError("NetworkError", "send failed: %v", err)
	}
	typ, reply, err := s.conn.readMessage()
	if err != nil {
		return nil, newError("NetworkError", "read failed: %v", err)
	}
	if typ == replyException {
		return nil, wrapWireError(reply, "")
	}
	if typ != expect {
		return nil, newError("NetworkError", "Expected reply type %d, got %d", expect, typ)
	}
	return reply, nil
}

// ---------- storage ----------
// ---------- 存储 ----------

func (s *wireRemoteStorage) DocCount() uint32 { return s.docCount }

func (s *wireRemoteStorage) NextDocID() uint32 { return s.lastDocID + 1 }

func (s *wireRemoteStorage) TotalDocLen() uint64 { return s.totalLength }

func (s *wireRemoteStorage) AvgDocLen() float64 {
	if s.docCount == 0 {
		return 0
	}
	return float64(s.totalLength) / float64(s.docCount)
}

func (s *wireRemoteStorage) TermInfo(term string) (termInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.termInfoLocked(term)
}

func (s *wireRemoteStorage) termInfoLocked(term string) (termInfo, bool) {
	if ti, ok := s.termInfo[term]; ok {
		return ti, ti.DocFreq > 0
	}
	body, err := s.roundTrip(msgFreqs, []byte(term), replyFreqs)
	if err != nil {
		return termInfo{}, false
	}
	r := &wireReader{b: body}
	ti := termInfo{DocFreq: uint32(r.uint()), TotalWdf: r.uintLast()}
	s.termInfo[term] = ti
	return ti, ti.DocFreq > 0
}

func (s *wireRemoteStorage) AllTerms() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.allTerms != nil {
		return s.allTerms
	}
	body, err := s.roundTrip(msgAllTerms, nil, replyAllTerms)
	if err != nil {
		return nil
	}
	terms, _, err := decodeFrontCodedList(body, true)
	if err != nil {
		return nil
	}
	s.allTerms = terms
	return terms
}

// PostingsNoPos: the wire POSTLIST never carries positions.
// PostingsNoPos：线路上的 POSTLIST 从不携带位置。
func (s *wireRemoteStorage) PostingsNoPos(term string) ([]posting, error) {
	return s.Postings(term)
}

func (s *wireRemoteStorage) Postings(term string) ([]posting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pl, ok := s.postings[term]; ok {
		return pl, nil
	}
	header, err := s.roundTrip(msgPostList, []byte(term), replyPostListHeader)
	if err != nil {
		return nil, err
	}
	r := &wireReader{b: header}
	n := r.uintLast()
	typ, body, err := s.conn.readMessage()
	if err != nil {
		return nil, newError("NetworkError", "read failed: %v", err)
	}
	if typ == replyException {
		return nil, wrapWireError(body, "")
	}
	if typ != replyPostList {
		return nil, newError("NetworkError", "Expected REPLY_POSTLIST, got %d", typ)
	}
	r = &wireReader{b: body}
	posts := make([]posting, 0, cappedCap(int(n), len(body)))
	var last uint64
	for r.i < len(r.b) && r.err == nil {
		last += r.uint() + 1
		wdf := r.uint()
		posts = append(posts, posting{DocID: uint32(last), Wdf: uint32(wdf)})
	}
	if r.err != nil {
		return nil, r.err
	}
	s.postings[term] = posts
	return posts, nil
}

func (s *wireRemoteStorage) GetDoc(docID uint32) (*docRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, err := s.roundTrip(msgDocument, appendUintLast(nil, uint64(docID)), replyDocData)
	if err != nil {
		if IsTypeError(err, "DocNotFoundError") {
			return nil, nil
		}
		return nil, err
	}
	rec := &docRecord{DocID: docID, Data: string(body), Values: map[ValueSlot]string{}}
	for {
		typ, vb, err := s.conn.readMessage()
		if err != nil {
			return nil, newError("NetworkError", "read failed: %v", err)
		}
		if typ == replyException {
			return nil, wrapWireError(vb, "")
		}
		if typ == replyDone {
			break
		}
		if typ != replyValue {
			return nil, newError("NetworkError", "Expected REPLY_VALUE or REPLY_DONE, got %d", typ)
		}
		r := &wireReader{b: vb}
		slot := ValueSlot(r.uint())
		rec.Values[slot] = string(r.rest())
	}
	// Document length arrives with the termlist header.
	// 文档长度随词表头消息一起到达。
	tl, err := s.roundTrip(msgTermList, appendUintLast(nil, uint64(docID)), replyTermListHeader)
	if err == nil {
		r := &wireReader{b: tl}
		rec.DocLen = uint32(r.uint())
		if _, _, err := s.conn.readMessage(); err != nil { // REPLY_TERMLIST （中文：REPLY_TERMLIST 消息）
			return nil, newError("NetworkError", "read failed: %v", err)
		}
	}
	return rec, nil
}

// docLength fetches get_doclength(did).
// docLength 获取 get_doclength(did)。
func (s *wireRemoteStorage) docLength(docID uint32) (uint32, error) {
	if l, ok := s.docLengths[docID]; ok {
		return l, nil
	}
	body, err := s.roundTrip(msgDocLength, appendUintLast(nil, uint64(docID)), replyDocLength)
	if err != nil {
		return 0, err
	}
	l := uint32((&wireReader{b: body}).uintLast())
	s.docLengths[docID] = l
	return l, nil
}

// DocLen implements docLenProvider.
// DocLen 实现 docLenProvider。
func (s *wireRemoteStorage) DocLen(docID uint32) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.docLength(docID)
	if err != nil {
		return 0
	}
	return l
}

// Positions returns the position list of term in docID.
// Positions 返回 term 在 docID 中的位置列表。
func (s *wireRemoteStorage) Positions(docID uint32, term string) ([]uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	body := appendUint(nil, uint64(docID))
	body = append(body, term...)
	reply, err := s.roundTrip(msgPositionList, body, replyPositionList)
	if err != nil {
		return nil, err
	}
	r := &wireReader{b: reply}
	var pos []uint32
	var last int64 = -1
	for r.i < len(r.b) && r.err == nil {
		last += int64(r.uint()) + 1
		pos = append(pos, uint32(last))
	}
	return pos, r.err
}

// DocTerms implements docTermsProvider using MSG_TERMLIST.
// DocTerms 使用 MSG_TERMLIST 实现 docTermsProvider。
func (s *wireRemoteStorage) DocTerms(docID uint32) ([]termPosting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	header, err := s.roundTrip(msgTermList, appendUintLast(nil, uint64(docID)), replyTermListHeader)
	if err != nil {
		return nil, err
	}
	r := &wireReader{b: header}
	_ = r.uint() // doclength （中文：文档长度）
	n := int(r.uintLast())
	typ, body, err := s.conn.readMessage()
	if err != nil {
		return nil, newError("NetworkError", "read failed: %v", err)
	}
	if typ == replyException {
		return nil, wrapWireError(body, "")
	}
	if typ != replyTermList {
		return nil, newError("NetworkError", "Expected REPLY_TERMLIST, got %d", typ)
	}
	// Entries: front-coded term, wdf, termfreq.
	// 条目：前缀编码的词项、wdf、termfreq。
	r = &wireReader{b: body}
	terms := make([]termPosting, 0, cappedCap(n, len(body)))
	prev := ""
	for r.i < len(r.b) && r.err == nil {
		reuse := int(r.byteVal())
		if reuse > len(prev) {
			break
		}
		addLen := int(r.uint())
		if addLen > len(r.b)-r.i {
			break
		}
		term := prev[:reuse] + string(r.b[r.i:r.i+addLen])
		r.i += addLen
		wdf := uint32(r.uint())
		r.uint() // termfreq （中文：词频）
		terms = append(terms, termPosting{Term: term, Wdf: wdf})
		prev = term
	}
	return terms, r.err
}

// ---------- writes ----------
// ---------- 写入 ----------

func (s *wireRemoteStorage) Add(doc *docRecord, terms []termPosting) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.writable {
		return 0, newError("InvalidOperationError", "Server is read-only")
	}
	body := serialiseWireDocument(doc, terms)
	reply, err := s.roundTrip(msgAddDocument, body, replyAddDocument)
	if err != nil {
		return 0, err
	}
	s.invalidate()
	return uint32((&wireReader{b: reply}).uintLast()), nil
}

func (s *wireRemoteStorage) Replace(docID uint32, doc *docRecord, terms []termPosting) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.writable {
		return newError("InvalidOperationError", "Server is read-only")
	}
	body := appendUint(nil, uint64(docID))
	body = append(body, serialiseWireDocument(doc, terms)...)
	_, err := s.roundTrip(msgReplaceDocument, body, replyDone)
	s.invalidate()
	return err
}

func (s *wireRemoteStorage) Delete(docID uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.writable {
		return newError("InvalidOperationError", "Server is read-only")
	}
	_, err := s.roundTrip(msgDeleteDocument, appendUintLast(nil, uint64(docID)), replyDone)
	s.invalidate()
	return err
}

func (s *wireRemoteStorage) Commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.writable {
		return newError("InvalidOperationError", "Server is read-only")
	}
	_, err := s.roundTrip(msgCommit, nil, replyDone)
	return err
}

// Reopen implements reopener.
// UUID returns the uuid received in the latest REPLY_UPDATE.
// Reopen 实现 reopener。
// UUID 返回最近一次 REPLY_UPDATE 中收到的 uuid。
func (s *wireRemoteStorage) UUID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.uuid
}

// Metadata fetches a metadata value with MSG_GETMETADATA.
// Metadata 使用 MSG_GETMETADATA 获取元数据值。
func (s *wireRemoteStorage) Metadata(key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	typ, body, err := s.conn.exchange(msgGetMetadata, []byte(key))
	if err != nil || typ != replyMetadata {
		return ""
	}
	return string(body)
}

func (s *wireRemoteStorage) Reopen() (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	typ, body, err := s.conn.exchange(msgReopen, nil)
	if err != nil {
		return false, err
	}
	switch typ {
	case replyDone:
		return false, nil
	case replyUpdate:
		return true, s.applyUpdate(typ, body)
	case replyException:
		return false, wrapWireError(body, "")
	}
	return false, newError("NetworkError", "Unexpected reply %d to MSG_REOPEN", typ)
}

func (s *wireRemoteStorage) Close() error { return s.closer.Close() }

// ---------- spelling and synonyms ----------
// ---------- 拼写和同义词 ----------

func (s *wireRemoteStorage) AddSpelling(word string, freqinc uint32) error {
	_, err := s.roundTrip(msgAddSpelling, append(appendUint(nil, uint64(freqinc)), word...), replyDone)
	return err
}

func (s *wireRemoteStorage) RemoveSpelling(word string, freqdec uint32) (uint32, error) {
	body, err := s.roundTrip(msgRemoveSpelling, append(appendUint(nil, uint64(freqdec)), word...), replyRemoveSpelling)
	if err != nil {
		return 0, err
	}
	return uint32((&wireReader{b: body}).uintLast()), nil
}

func (s *wireRemoteStorage) SpellingFreq(word string) uint32 {
	return 0 // not exposed by the protocol （中文：协议未暴露该信息）
}

func (s *wireRemoteStorage) Spellings() []spellingEntry { return nil }

func (s *wireRemoteStorage) AddSynonym(term, synonym string) error {
	body := appendString(nil, term)
	body = append(body, synonym...)
	_, err := s.roundTrip(msgAddSynonym, body, replyDone)
	return err
}

func (s *wireRemoteStorage) RemoveSynonym(term, synonym string) error {
	body := appendString(nil, term)
	body = append(body, synonym...)
	_, err := s.roundTrip(msgRemoveSynonym, body, replyDone)
	return err
}

func (s *wireRemoteStorage) ClearSynonyms(term string) error {
	_, err := s.roundTrip(msgClearSynonyms, []byte(term), replyDone)
	return err
}

func (s *wireRemoteStorage) Synonyms(term string) []string {
	body, err := s.roundTrip(msgSynonymTermList, []byte(term), replySynonymTermList)
	if err != nil {
		return nil
	}
	terms, _, err := decodeFrontCodedList(body, false)
	if err != nil {
		return nil
	}
	return terms
}

func (s *wireRemoteStorage) SynonymKeys() []string {
	body, err := s.roundTrip(msgSynonymKeyList, nil, replySynonymKeyList)
	if err != nil {
		return nil
	}
	terms, _, err := decodeFrontCodedList(body, false)
	if err != nil {
		return nil
	}
	return terms
}

// ---------- server-side query evaluation ----------
// ---------- 服务端查询求值 ----------

// RemoteMSet runs the query on the server via MSG_QUERY / MSG_GETMSET.
// RemoteMSet 通过 MSG_QUERY / MSG_GETMSET 在服务器上运行查询。
func (s *wireRemoteStorage) RemoteMSet(node *queryNode, first, maxItems uint, rset []uint32,
	sortByValue bool, slot ValueSlot, reverse bool, opts remoteMSetOptions) (remoteMSetReply, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body []byte
	body = appendString(body, string(serialiseQuery(node)))
	body = appendUint(body, uint64(queryLength(node))) // qlen （中文：查询长度 qlen）
	body = appendUint(body, uint64(opts.collapseMax))  // collapse_max （中文：collapse_max）
	if opts.collapseMax != 0 {
		body = appendUint(body, uint64(opts.collapseKey)) // collapse_key （中文：collapse_key）
	}
	body = append(body, 1) // docid_order: Enquire::ASCENDING （中文：docid 顺序：Enquire::ASCENDING）
	sortBy := byte(0)      // REL （中文：REL）
	if sortByValue {
		sortBy = 1 // VAL （中文：VAL）
	}
	body = append(body, sortBy)
	if sortBy != 0 {
		body = appendUint(body, uint64(slot))
	}
	// Xapian's sort_value_forward: true = ascending, false = descending.
	// Xapian 的 sort_value_forward：true 表示升序，false 表示降序。
	body = appendBool(body, !reverse)
	body = appendDouble(body, 0)                  // time_limit （中文：time_limit）
	body = append(body, byte(opts.percentCutoff)) // percent_threshold （中文：百分比阈值 percent_threshold）
	body = appendDouble(body, opts.weightCutoff)  // weight_threshold （中文：权重阈值 weight_threshold）
	body = appendString(body, "bm25")             // weighting scheme name （中文：权重方案名称）
	body = appendString(body, string(serialiseBM25Defaults()))
	body = appendString(body, string(serialiseRSet(rset)))
	// No match spies are shipped.
	// 不发送任何匹配 spy。

	typ, statsBody, err := s.conn.exchange(msgQuery, body)
	if err != nil {
		return remoteMSetReply{}, err
	}
	if typ == replyException {
		return remoteMSetReply{}, wrapWireError(statsBody, "")
	}
	if typ != replyStats {
		return remoteMSetReply{}, newError("NetworkError", "Expected REPLY_STATS, got %d", typ)
	}
	stats, err := unserialiseStats(statsBody)
	if err != nil {
		return remoteMSetReply{}, err
	}
	var get []byte
	get = appendUint(get, uint64(first))
	get = appendUint(get, uint64(maxItems))
	// Like RemoteDatabase, ask the server to check at least the whole page.
	// 与 RemoteDatabase 一样，要求服务器至少检查整页。
	get = appendUint(get, uint64(first)+uint64(maxItems)) // check_at_least （中文：check_at_least）
	get = appendString(get, "")                           // no KeyMaker sorter （中文：没有 KeyMaker 排序器）
	get = append(get, statsBody...)                       // total statistics back to the server （中文：把总计统计信息回传给服务器）
	typ, results, err := s.conn.exchange(msgGetMSet, get)
	if err != nil {
		return remoteMSetReply{}, err
	}
	if typ == replyException {
		return remoteMSetReply{}, wrapWireError(results, "")
	}
	if typ != replyResults {
		return remoteMSetReply{}, newError("NetworkError", "Expected REPLY_RESULTS, got %d", typ)
	}
	return parseWireMSet(results, stats)
}

// serialiseBM25Defaults encodes Xapian's default BM25Weight parameters.
// serialiseBM25Defaults 编码 Xapian 的默认 BM25Weight 参数。
func serialiseBM25Defaults() []byte {
	var b []byte
	b = appendDouble(b, 1) // k1 （中文：k1）
	b = appendDouble(b, 0) // k2 （中文：k2）
	b = appendDouble(b, 1) // k3 （中文：k3）
	b = appendDouble(b, 0.5)
	b = appendDouble(b, 0.5) // min_normlen （中文：min_normlen）
	return b
}

// queryLength counts the leaf terms of a query (Xapian::Query::get_length()).
// queryLength 统计查询的叶子词项数（Xapian::Query::get_length()）。
func queryLength(n *queryNode) int {
	switch n.op {
	case opTerm:
		return 1
	case OpScaleWeight:
		if len(n.sub) > 0 {
			return queryLength(n.sub[0])
		}
	}
	if n.op == OpValueRange || n.op == OpValueGe || n.op == OpValueLe ||
		n.op == OpWildcard || n.op == OpEditDistance || n.op == opMatchAll {
		return 1
	}
	total := 0
	for _, s := range n.sub {
		total += queryLength(s)
	}
	return total
}

// parseWireMSet decodes MSet::Internal::serialise output.
// parseWireMSet 解码 MSet::Internal::serialise 的输出。
func parseWireMSet(body []byte, stats *wireStats) (remoteMSetReply, error) {
	r := &wireReader{b: body}
	var out remoteMSetReply
	_ = r.double() // max_possible （中文：max_possible）
	out.maxAttained = r.double()
	_ = r.double() // percent_scale * 100 （中文：percent_scale * 100）
	_ = r.uint()   // first （中文：first）
	out.lower = uint(r.uint())
	out.estimated = uint(r.uint())
	out.upper = uint(r.uint())
	r.uint()
	out.uncollapsed = uint(r.uint())
	r.uint() // uncollapsed bounds （中文：未折叠边界）
	n := int(r.uint())
	for i := 0; i < n && r.err == nil; i++ {
		wt := r.double()
		did := uint32(r.uint())
		r.str() // sort key （中文：排序键）
		r.str() // collapse key （中文：折叠键）
		cc := uint(r.uint())
		out.hits = append(out.hits, Result{DocID: uint(did), Weight: wt, CollapseCount: cc, Percent: percentOf(wt, out.maxAttained)})
	}
	if r.err != nil {
		return out, newError("SerialisationError", "bad MSet: %v", r.err)
	}
	if r.i < len(r.b) {
		if st, err := unserialiseStats(r.rest()); err == nil {
			out.stats = st
		}
	}
	out.stats = stats
	return out, nil
}

// exchange sends a message and reads the next reply (any type).
// exchange 发送消息并读取下一条回复（任意类型）。
func (c *wireConn) exchange(msg byte, body []byte) (byte, []byte, error) {
	if err := c.send(msg, body); err != nil {
		return 0, nil, newError("NetworkError", "send failed: %v", err)
	}
	typ, reply, err := c.readMessage()
	if err != nil {
		return 0, nil, newError("NetworkError", "read failed: %v", err)
	}
	return typ, reply, nil
}

// cappedCap bounds a capacity hint taken from an untrusted count by what
// the received body could possibly contain.
// cappedCap 根据收到的消息体可能包含的内容，限制来自不可信计数的
// 容量提示。
func cappedCap(n int, bodyLen int) int {
	if n < 0 {
		n = 0
	}
	if n > bodyLen {
		n = bodyLen
	}
	if n > 1<<20 {
		n = 1 << 20
	}
	return n
}
