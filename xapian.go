// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/database.cc, api/document.cc); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
//
// API 与行为遵循 libxapian 2.2.1（api/database.cc、api/document.cc）；实现为原创。

package xapian

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/unphp/go-xapian/glass"
)

// Version returns a version string identifying the compatible Xapian API level
// and the pure-Go engine.
//
// Version 返回标识兼容的 Xapian API 级别以及纯 Go 引擎的
// 版本字符串。
func Version() string { return "2.2.1-purego" }

// Database is a handle to an open database (read-only or writable).
//
// Reads are safe across goroutines.  A writable handle holds an exclusive
// process-level lock; treat writes as single-goroutine unless you add locking.
// Closing is optional for read-only handles (GC reclaims them), but explicit
// Close is recommended for deterministic release of the writer lock.
//
// 读取可安全地跨 goroutine 使用。可写句柄持有进程级的
// 独占锁；除非你自行加锁，否则请把写入视为单 goroutine 操作。
// 只读句柄可以不关闭（GC 会回收它们），但建议显式调用
// Close 以便确定地释放写者锁。
type Database struct {
	st       storage
	writable bool
	// glass marks a read-only libxapian glass database (OpenGlass).
	//
	// glass 标记这是一个只读的 libxapian glass 数据库（由 OpenGlass 打开）。
	glass bool

	mu     sync.RWMutex
	closed bool
}

// Open-mode constants dbCreateOrOpen / dbCreate / dbOpen are defined in storage.go.
//
// 打开模式常量 dbCreateOrOpen / dbCreate / dbOpen 定义在 storage.go 中。

// Open opens an existing database read-only.  It fails if the database does
// not exist yet; initialise one first with OpenWritable or Create.
//
// Open 以只读方式打开一个已有数据库。如果数据库尚不存在
// 则会失败；请先用 OpenWritable 或 Create 初始化它。
func Open(path string) (*Database, error) { return openDB(path, dbOpen, false) }

// CreateGlass creates a brand-new libxapian glass database at path and
// opens it for writing.  The result is readable by libxapian (and by
// OpenGlass); only one writer may hold the database at a time.  The database
// is written in glass format from the start, so nothing needs migrating.
//
// CreateGlass 在 path 处创建一个全新的 libxapian glass 数据库，
// 并以可写方式打开它。其结果可被 libxapian（以及 OpenGlass）
// 读取；同一时间只能有一个写者持有该数据库。数据库从一开始
// 就以 glass 格式写入，因此无需迁移任何内容。
func CreateGlass(path string) (*Database, error) {
	st, err := openGlassWritableStorage(path, true)
	if err != nil {
		return nil, err
	}
	return &Database{st: st, writable: true, glass: true}, nil
}

// OpenWritableGlass opens an existing glass database for writing (creating
// it when it does not exist), storing documents in libxapian's format.
//
// OpenWritableGlass 以可写方式打开一个已有的 glass 数据库（不存在时
// 会创建它），并以 libxapian 的格式存储文档。
func OpenWritableGlass(path string) (*Database, error) {
	st, err := openGlassWritableStorage(path, true)
	if err != nil {
		return nil, err
	}
	return &Database{st: st, writable: true, glass: true}, nil
}

// SetMaxChangesets makes subsequent Commit calls on a writable glass
// database keep the last n changeset files (one per revision) so that
// replicas can catch up incrementally instead of needing a full copy.
// This mirrors Xapian's XAPIAN_MAX_CHANGESETS; the default is 0 (none).
//
// SetMaxChangesets 使可写 glass 数据库后续的 Commit 调用保留最近 n 个
// 变更集文件（每个修订号一个），以便副本可以增量追赶，
// 而无需完整复制。这对应 Xapian 的 XAPIAN_MAX_CHANGESETS；
// 默认值为 0（不保留）。
func (db *Database) SetMaxChangesets(n uint32) error {
	if err := db.check(); err != nil {
		return err
	}
	ws, ok := db.st.(*glassWritableStorage)
	if !ok {
		return newError("InvalidOperationError", "SetMaxChangesets requires a writable glass database")
	}
	ws.db.SetMaxChangesets(n)
	return nil
}

// OpenGlass opens a libxapian glass database (a directory with an
// `iamglass` file) read-only.  All search features work on it — posting
// lists, positions, document data and values, synonyms, spelling — and the
// database is never modified, so libxapian processes may use it at the same
// time.  Writes fail with InvalidOperationError.  Open also accepts glass
// directories, so OpenGlass is only needed to insist on the format.
//
// OpenGlass 以只读方式打开一个 libxapian glass 数据库（含有 `iamglass`
// 文件的目录）。所有搜索功能都能在它上面工作——倒排表、
// 位置、文档数据与值、同义词、拼写——并且数据库
// 永不被修改，因此 libxapian 进程可以同时使用它。
// 写入会以 InvalidOperationError 失败。Open 也接受 glass 目录，
// 所以只有在需要坚持该格式时才需要 OpenGlass。
func OpenGlass(path string) (*Database, error) {
	if !glass.IsSingleFile(path) {
		st, err := os.Stat(path)
		if err != nil || !st.IsDir() {
			return nil, newError("DatabaseNotFoundError", "Database at %q is not a glass database", path)
		}
		if _, err := os.Stat(filepath.Join(path, "iamglass")); err != nil {
			if os.IsNotExist(err) {
				return nil, newError("DatabaseNotFoundError", "Database at %q is not a glass database", path)
			}
			return nil, newError("DatabaseOpeningError", "%v", err)
		}
	}
	st, err := openGlassStorage(path)
	if err != nil {
		return nil, err
	}
	return &Database{st: st, writable: false, glass: true}, nil
}

// Glass reports whether the database is a libxapian glass database opened
// read-only.
//
// Glass 报告该数据库是否为以只读方式打开的 libxapian glass 数据库。
func (db *Database) Glass() bool { return db != nil && db.glass }

// UUID returns the database's UUID (glass databases only; "" otherwise).
//
// UUID 返回数据库的 UUID（仅 glass 数据库；否则返回 ""）。
func (db *Database) UUID() string {
	if db == nil || db.st == nil {
		return ""
	}
	switch st := db.st.(type) {
	case *lockedGlassStorage:
		st.rlock()
		defer st.runlock()
		return formatUUID(st.version.UUID)
	case *glassWritableStorage:
		return st.UUID()
	case *wireRemoteStorage:
		return st.UUID()
	}
	return ""
}

// Metadata returns the metadata value stored under key (glass databases
// only; "" when absent).
//
// Metadata 返回存于 key 之下的元数据值（仅 glass 数据库；
// 不存在时返回 ""）。
func (db *Database) Metadata(key string) string {
	if db == nil || db.st == nil {
		return ""
	}
	switch st := db.st.(type) {
	case *lockedGlassStorage:
		v, _ := st.Metadata(key)
		return v
	case *glassWritableStorage:
		return st.Metadata(key)
	case *wireRemoteStorage:
		return st.Metadata(key)
	}
	return ""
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

// OpenWritable opens a writable handle, creating the database on disk first
// if it does not exist (Xapian's DB_CREATE_OR_OPEN default behaviour).
//
// OpenWritable 打开一个可写句柄，如果数据库不存在则先在磁盘上
// 创建它（Xapian 的 DB_CREATE_OR_OPEN 默认行为）。
func OpenWritable(path string) (*Database, error) {
	return openDB(path, dbCreateOrOpen, true)
}

// Create creates a brand-new database and fails if one already exists there.
//
// Create 创建一个全新的数据库，若该位置已存在数据库则失败。
func Create(path string) (*Database, error) { return openDB(path, dbCreate, true) }

func openDB(path string, mode int, writable bool) (*Database, error) {
	st, err := openStorage(path, writable, mode)
	if err != nil {
		return nil, err
	}
	_, isGlass := st.(*lockedGlassStorage)
	return &Database{st: st, writable: writable, glass: isGlass}, nil
}

// NewDatabase returns an empty read-only Database with no shards, mirroring
// Xapian's default Database constructor.  Use AddDatabase to append shards.
//
// NewDatabase 返回一个没有任何分片的空只读 Database，对应 Xapian 的
// 默认 Database 构造函数。使用 AddDatabase 追加分片。
func NewDatabase() (*Database, error) {
	return &Database{st: newMultiStorage()}, nil
}

// AddDatabase appends the shards of other to db, mirroring
// Xapian::Database::add_database().  The combined view is read-only: callers
// must keep the added Database handles (and their shards) open for as long as
// the composite is used, because shards are borrowed rather than copied.
//
// The docid 1 of each shard is offset by the total maximum docid of all shards
// added before it, as in Xapian multi-databases.
//
// AddDatabase 把 other 的分片追加到 db，对应
// Xapian::Database::add_database()。组合视图是只读的：调用方
// 在使用该组合期间必须保持被添加的 Database 句柄（及其分片）
// 处于打开状态，因为分片是借用而非复制。
//
// 每个分片的 docid 1 会按此前添加的所有分片的最大 docid 之和
// 进行偏移，这与 Xapian 多数据库的行为一致。
func (db *Database) AddDatabase(other *Database) error {
	if db == nil || other == nil {
		return ErrClosed
	}
	if other == db {
		return newError("InvalidArgumentError", "cannot add a Database to itself")
	}
	other.mu.RLock()
	otherClosed := other.closed
	otherShards, _ := other.shardsInfo()
	other.mu.RUnlock()
	if otherClosed {
		return ErrClosed
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed || otherClosed {
		return ErrClosed
	}
	if db.writable {
		return newError("InvalidArgumentError",
			"add_database() is not supported on a writable Database; open the shards read-only or combine them with NewDatabase()")
	}
	shards, owned := db.shardsInfo()
	borrowed := make([]bool, len(otherShards)) // other Database keeps ownership（中文：所有权仍由 other Database 持有）
	shards = append(shards, otherShards...)
	owned = append(owned, borrowed...)
	db.st = newMultiStorageOwned(shards, owned)
	return nil
}

// TermFrequency returns the number of documents containing term
// (Xapian::Database::get_termfreq).
//
// TermFrequency 返回包含 term 的文档数量
// （Xapian::Database::get_termfreq）。
func (db *Database) TermFrequency(term string) uint {
	if err := db.check(); err != nil {
		return 0
	}
	ti, ok := db.st.TermInfo(term)
	if !ok {
		return 0
	}
	return uint(ti.DocFreq)
}

// CollectionFrequency returns the sum of the wdf of term over all documents
// (Xapian::Database::get_collection_freq).
//
// CollectionFrequency 返回 term 在所有文档上的 wdf 之和
// （Xapian::Database::get_collection_freq）。
func (db *Database) CollectionFrequency(term string) uint64 {
	if err := db.check(); err != nil {
		return 0
	}
	ti, ok := db.st.TermInfo(term)
	if !ok {
		return 0
	}
	return ti.TotalWdf
}

// TermExists reports whether term is indexed (Xapian::Database::term_exists).
//
// TermExists 报告 term 是否已被索引（Xapian::Database::term_exists）。
func (db *Database) TermExists(term string) bool {
	if err := db.check(); err != nil {
		return false
	}
	_, ok := db.st.TermInfo(term)
	return ok
}

// AllTerms returns every indexed term in ascending order
// (Xapian::Database::allterms_begin/end).
//
// AllTerms 按升序返回所有已索引的词项
// （Xapian::Database::allterms_begin/end）。
func (db *Database) AllTerms() []string {
	if err := db.check(); err != nil {
		return nil
	}
	return db.st.AllTerms()
}

// PostingEntry is one document of a posting list: its id and within-document
// frequency.
//
// PostingEntry 是倒排表中的一个文档：它的 id 以及文档内
// 词频。
type PostingEntry struct {
	DocID uint
	Wdf   uint32
}

// PostList returns the documents containing term in ascending docid order
// (Xapian::Database::postlist_begin/end).
//
// PostList 按 docid 升序返回包含 term 的文档
// （Xapian::Database::postlist_begin/end）。
func (db *Database) PostList(term string) []PostingEntry {
	if err := db.check(); err != nil {
		return nil
	}
	posts, err := db.st.Postings(term)
	if err != nil {
		return nil
	}
	out := make([]PostingEntry, len(posts))
	for i, p := range posts {
		out[i] = PostingEntry{DocID: uint(p.DocID), Wdf: p.Wdf}
	}
	return out
}

// positionLister is an optional storage capability returning a document's
// positions for one term.
//
// positionLister 是一项可选的存储能力，返回某个文档中
// 某个词项的位置。
type positionLister interface {
	Positions(docID uint32, term string) ([]uint32, error)
}

// PositionList returns the positions of term in docID, ascending
// (Xapian::Database::positionlist_begin/end).  Documents indexed without
// positional information yield an empty list.
//
// PositionList 返回 docID 中 term 的位置，按升序排列
// （Xapian::Database::positionlist_begin/end）。未带位置信息
// 索引的文档会得到空列表。
func (db *Database) PositionList(docID uint, term string) ([]uint32, error) {
	if err := db.check(); err != nil {
		return nil, err
	}
	if pl, ok := db.st.(positionLister); ok {
		return pl.Positions(uint32(docID), term)
	}
	posts, err := db.st.Postings(term)
	if err != nil {
		return nil, err
	}
	return postingPositions(posts, uint32(docID)), nil
}

// SetAutoCompactThreshold sets how many bytes of committed deltas trigger a
// rewrite of the base generation on commit (Xapian's glass Btree has no
// equivalent; this controls this package's own segment layout).  The default
// is a quarter of the base size, at least 1 MB.  The rewrite holds the
// writable handle's lock for its duration, so a smaller threshold trades
// write spikes for faster reads on that handle.
//
// SetAutoCompactThreshold 设置提交时已提交的增量达到多少字节
// 就触发基础代的重写（Xapian 的 glass B 树没有对应机制；
// 这控制的是本包自己的段布局）。默认值为基础大小的四分之一，
// 且至少 1 MB。重写期间会一直持有可写句柄的锁，
// 因此较小的阈值会以写入突增换取该句柄上更快的读取。
func (db *Database) SetAutoCompactThreshold(deltaBytes uint64) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	ds, ok := db.st.(*diskStorage)
	if !ok {
		return newError("InvalidOperationError", "not a single on-disk database")
	}
	ds.mu.Lock()
	ds.compactDeltaBytes = deltaBytes
	ds.mu.Unlock()
	return nil
}

// Reopen re-reads a read-only database so changes made by other processes
// become visible, mirroring Xapian::Database::reopen().  It reports whether
// the database actually changed.  Writable handles are always up to date.
//
// Reopen 重新读取只读数据库，使其他进程所做的变更
// 可见，对应 Xapian::Database::reopen()。它报告
// 数据库是否确实发生了变化。可写句柄总是最新的。
func (db *Database) Reopen() (bool, error) {
	if err := db.check(); err != nil {
		return false, err
	}
	if r, ok := db.st.(reopener); ok {
		return r.Reopen()
	}
	return false, nil
}

// NumShards returns the number of shards in this Database (1 for an ordinary
// single-database handle, 0 for an empty NewDatabase()).
//
// NumShards 返回此 Database 中的分片数量（普通的单数据库
// 句柄为 1，空的 NewDatabase() 为 0）。
func (db *Database) NumShards() int {
	if db == nil {
		return 0
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return 0
	}
	if m, ok := db.st.(*multiStorage); ok {
		return len(m.shards)
	}
	if db.st == nil {
		return 0
	}
	return 1
}

// Close releases the database handle and any writer lock it holds.  Calling it
// more than once is a no-op.  Note that committed changes are already durable;
// Close does not implicitly commit uncommitted changes.
//
// Close 释放数据库句柄以及它持有的任何写者锁。多次调用
// 是无操作。注意已提交的变更已经持久化；
// Close 不会隐式提交未提交的变更。
func (db *Database) Close() {
	if db == nil {
		return
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.closed {
		return
	}
	db.closed = true
	_ = db.st.Close()
}

func (db *Database) check() error {
	if db == nil || db.closed {
		return ErrClosed
	}
	return nil
}

func (db *Database) checkWritable() error {
	if err := db.check(); err != nil {
		return err
	}
	if !db.writable {
		return ErrReadOnly
	}
	return nil
}

// Writable reports whether this handle supports indexing operations.
//
// Writable 报告此句柄是否支持索引操作。
func (db *Database) Writable() bool {
	if db == nil {
		return false
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.writable && !db.closed
}

// DocCount returns the number of documents currently in the database.
//
// DocCount 返回数据库中当前的文档数量。
func (db *Database) DocCount() (uint, error) {
	if err := db.check(); err != nil {
		return 0, err
	}
	return uint(db.st.DocCount()), nil
}

// GetDocument fetches a stored document by its id.  Document id 0 is invalid.
//
// GetDocument 按 id 获取一个存储的文档。文档 id 0 无效。
func (db *Database) GetDocument(docID uint) (*Document, error) {
	if err := db.check(); err != nil {
		return nil, err
	}
	if docID == 0 {
		return nil, newError("InvalidArgumentError", "document id 0 is invalid")
	}
	return db.openDocument(uint32(docID))
}

// Commit flushes buffered changes of a writable database to disk.
//
// Commit 把可写数据库缓冲的变更刷新到磁盘。
func (db *Database) Commit() error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	return db.st.Commit()
}

// AddDocument indexes doc and returns its newly assigned document id.
//
// AddDocument 索引 doc 并返回新分配的文档 id。
func (db *Database) AddDocument(doc *Document) (uint, error) {
	if err := db.checkWritable(); err != nil {
		return 0, err
	}
	if doc == nil || doc.closed {
		return 0, ErrClosed
	}
	rec, terms := doc.snapshot()
	id, err := db.st.Add(rec, terms)
	if err != nil {
		return 0, err
	}
	doc.docID = id
	return uint(id), nil
}

// ReplaceDocument overwrites the document stored under docID.
//
// ReplaceDocument 覆盖存储在 docID 下的文档。
func (db *Database) ReplaceDocument(docID uint, doc *Document) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	if doc == nil || doc.closed {
		return ErrClosed
	}
	if docID == 0 {
		return newError("InvalidArgumentError", "document id 0 is invalid")
	}
	rec, terms := doc.snapshot()
	if err := db.st.Replace(uint32(docID), rec, terms); err != nil {
		return err
	}
	doc.docID = uint32(docID)
	return nil
}

// DeleteDocument removes the document with the given id.  Deleting an
// already-absent id is not an error in Xapian.
//
// DeleteDocument 删除具有给定 id 的文档。在 Xapian 中，
// 删除一个本就不存在的 id 不算错误。
func (db *Database) DeleteDocument(docID uint) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	return db.st.Delete(uint32(docID))
}

// findByTerm returns the single docid carrying term, or an error matching
// Xapian's delete_document(term) / replace_document(term) semantics.
//
// findByTerm 返回携带 term 的单个 docid，或在不符合 Xapian 的
// delete_document(term) / replace_document(term) 语义时返回错误。
func (db *Database) findByTerm(uniqueTerm string) (uint32, error) {
	var found uint32
	posts, err := db.st.Postings(uniqueTerm)
	if err != nil {
		return 0, err
	}
	if len(posts) == 0 {
		return 0, newError("InvalidArgumentError", "Document with term %q not found", uniqueTerm)
	}
	if len(posts) > 1 {
		return 0, newError("InvalidArgumentError", "Multiple documents have term %q", uniqueTerm)
	}
	found = posts[0].DocID
	return found, nil
}

// DeleteDocumentByTerm removes the single document carrying uniqueTerm as a
// filter term.  Errors if no or more than one such document exists.
//
// DeleteDocumentByTerm 删除以 uniqueTerm 作为过滤词项的单个文档。
// 如果这样的文档不存在或不止一个则报错。
func (db *Database) DeleteDocumentByTerm(uniqueTerm string) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	id, err := db.findByTerm(uniqueTerm)
	if err != nil {
		return err
	}
	return db.st.Delete(id)
}

// ReplaceDocumentByTerm indexes doc under uniqueTerm: if a document already
// carries that term it is replaced (keeping its docid), otherwise a new
// document is added — an upsert keyed by the term.  Returns the docid in use.
//
// ReplaceDocumentByTerm 在 uniqueTerm 下索引 doc：如果已有文档
// 携带该词项，就替换它（保留其 docid），否则添加一个新
// 文档——即按词项键控的 upsert。返回实际使用的 docid。
func (db *Database) ReplaceDocumentByTerm(uniqueTerm string, doc *Document) (uint, error) {
	if err := db.checkWritable(); err != nil {
		return 0, err
	}
	if doc == nil || doc.closed {
		return 0, ErrClosed
	}
	rec, terms := doc.snapshot()
	posts, err := db.st.Postings(uniqueTerm)
	if err != nil {
		return 0, err
	}
	switch len(posts) {
	case 0:
		newID, addErr := db.st.Add(rec, terms)
		if addErr != nil {
			return 0, addErr
		}
		doc.docID = newID
		return uint(newID), nil
	case 1:
		id := posts[0].DocID
		if err := db.st.Replace(id, rec, terms); err != nil {
			return 0, err
		}
		doc.docID = id
		return uint(id), nil
	default:
		return 0, newError("InvalidArgumentError", "Multiple documents have term %q", uniqueTerm)
	}
}
