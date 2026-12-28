// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Original implementation over the glass package's writer; not a port of a
// libxapian source file.
// 基于 glass 包写入器的原创实现，并非 libxapian 源文件的移植。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

// Writable storage over a libxapian glass database (the glass package's DB).
// Documents written through this handle are stored in the on-disk format
// libxapian reads, so the database can be shared with native Xapian
// processes (one writer at a time, enforced by flintlock).  Reads on this
// handle see the committed state plus the effects of Commit(); staged but
// uncommitted documents are not visible to searches until Commit.
// 基于 libxapian glass 数据库（glass 包的 DB）的可写存储。通过此句柄写入的
// 文档以 libxapian 可读取的磁盘格式存储，因此该数据库可与原生 Xapian 进程
// 共享（同时只允许一个写入者，由 flintlock 强制）。此句柄上的读取看到已提交
// 状态加上 Commit() 的效果；已暂存但未提交的文档在 Commit 之前对搜索不可见。

import (
	"sort"
	"sync"

	"github.com/unphp/go-xapian/glass"
)

// glassWritableStorage implements storage on a writable glass database.
// glassWritableStorage 在可写的 glass 数据库上实现 storage。
type glassWritableStorage struct {
	db   *glass.DB
	path string // database directory (per-connection reopen for the wire server)（中文：数据库目录（供远程协议服务器按连接重新打开））

	mu sync.RWMutex
	// readMu serialises concurrent readers of a writable database: the
	// glass writer keeps a single cursor path and a mutable block cache, so
	// the handle (not the file format) is what makes reads on a writable
	// database single-threaded.  Readers hold mu.RLock (excluding writers)
	// and readMu (excluding each other).
	// readMu 将可写数据库的并发读者串行化：glass 写入器只保留一条游标路径和
	// 一个可变的块缓存，因此使可写数据库上的读取成为单线程的是句柄（而非
	// 文件格式）。读者持有 mu.RLock（排他于写入者）和 readMu（读者之间互斥）。
	readMu    sync.Mutex
	postCache map[string]*glass.PostingList
	docCache  map[uint32]*docRecord
	terms     []string
	docIDs    []uint32
	docLens   map[uint32]uint32
}

var _ storage = (*glassWritableStorage)(nil)
var _ docLenProvider = (*glassWritableStorage)(nil)
var _ docTermsProvider = (*glassWritableStorage)(nil)
var _ positionLister = (*glassWritableStorage)(nil)
var _ extraStorage = (*glassWritableStorage)(nil)

// openGlassWritableStorage opens (or creates) dir as a writable glass database.
// openGlassWritableStorage 将 dir 打开（或创建）为可写 glass 数据库。
func openGlassWritableStorage(path string, create bool) (storage, error) {
	if glass.IsSingleFile(path) {
		return nil, newError("DatabaseLockError",
			"database at %q is a single-file libxapian glass database and can only be opened read-only", path)
	}
	db, err := glass.OpenWritable(path, glass.Options{Create: create})
	if err != nil {
		return nil, mapGlassError(err)
	}
	return &glassWritableStorage{db: db, path: path, postCache: map[string]*glass.PostingList{},
		docCache: map[uint32]*docRecord{}}, nil
}

// mapGlassError converts glass package errors to Xapian error types.
// mapGlassError 将 glass 包的错误转换为 Xapian 错误类型。
func mapGlassError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	switch {
	case contains(msg, "DatabaseNotFoundError"), contains(msg, "does not exist"):
		return newError("DatabaseNotFoundError", "%s", msg)
	case contains(msg, "DatabaseLockError"), contains(msg, "locked"):
		return newError("DatabaseLockError", "%s", msg)
	case contains(msg, "DocNotFoundError"):
		return newError("DocNotFoundError", "%s", msg)
	case contains(msg, "InvalidArgumentError"):
		return newError("InvalidArgumentError", "%s", msg)
	case contains(msg, "corrupt"):
		return newError("DatabaseCorruptError", "%s", msg)
	default:
		return newError("DatabaseError", "%s", msg)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// ---------- statistics ----------
// ---------- 统计 ----------

// refresh loads the live document list and lengths once per committed state.
// refresh 每个已提交状态只加载一次活跃文档列表和长度。
func (g *glassWritableStorage) refresh() {
	if g.docLens != nil {
		return
	}
	ids := g.db.DocIDs()
	lens := make(map[uint32]uint32, len(ids))
	for _, did := range ids {
		if d := g.db.Doc(did); d != nil {
			lens[did] = d.DocLen
		}
	}
	g.docIDs = ids
	g.docLens = lens
}

func (g *glassWritableStorage) DocCount() uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	g.refresh()
	return uint32(len(g.docIDs))
}

func (g *glassWritableStorage) NextDocID() uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	g.refresh()
	next := uint32(1)
	for _, id := range g.docIDs {
		if id >= next {
			next = id + 1
		}
	}
	return next
}

func (g *glassWritableStorage) TotalDocLen() uint64 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	g.refresh()
	var t uint64
	for _, l := range g.docLens {
		t += uint64(l)
	}
	return t
}

func (g *glassWritableStorage) AvgDocLen() float64 {
	n := g.DocCount()
	if n == 0 {
		return 0
	}
	return float64(g.TotalDocLen()) / float64(n)
}

// ---------- reads ----------
// ---------- 读取 ----------

func (g *glassWritableStorage) TermInfo(term string) (termInfo, bool) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	pl, err := g.cachedPostingList(term)
	if err != nil {
		return termInfo{}, false
	}
	if pl.TermFreq == 0 {
		return termInfo{}, false
	}
	return termInfo{DocFreq: pl.TermFreq, TotalWdf: pl.CollectionFreq}, true
}

func (g *glassWritableStorage) AllTerms() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	if g.terms == nil {
		g.terms = g.db.Terms()
	}
	return g.terms
}

// PostingsNoPos returns postings without the per-document position lookups.
// PostingsNoPos 返回倒排表，不做逐文档的位置查找。
func (g *glassWritableStorage) PostingsNoPos(term string) ([]posting, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	pl, err := g.cachedPostingList(term)
	if err != nil {
		return nil, err
	}
	out := make([]posting, len(pl.Entries))
	for i, e := range pl.Entries {
		out[i] = posting{DocID: e.DocID, Wdf: e.Wdf}
	}
	return out, nil
}

// cachedPostingList returns term's decoded posting list through postCache
// (cleared on every commit/rollback), which TermInfo also uses.
// cachedPostingList 通过 postCache（每次提交/回滚时清空）返回 term 解码后的
// 倒排表，TermInfo 也使用它。
func (g *glassWritableStorage) cachedPostingList(term string) (*glass.PostingList, error) {
	if pl, ok := g.postCache[term]; ok {
		return pl, nil
	}
	pl, err := g.db.PostingList(term)
	if err != nil {
		return nil, mapGlassError(err)
	}
	if pl.Entries == nil {
		pl.Entries = []glass.PostlistEntry{}
	}
	g.postCache[term] = pl
	return pl, nil
}

// slicePostingIter iterates an already decoded posting list; SkipTo is a
// binary search.  The writable handle has a single B-tree cursor shared by
// all reads, so it cannot hand out independent lazy cursors; it still
// serves the iterator interface so that AND evaluation drives from the
// shortest list without re-reading positions.
// slicePostingIter 遍历已解码的倒排表；SkipTo 使用二分查找。可写句柄只有一个
// 由所有读取共享的 B 树游标，因此无法交出独立的惰性游标；它仍提供迭代器
// 接口，使 AND 求值从最短的列表出发而不必重新读取位置。
type slicePostingIter struct {
	posts []posting
	i     int
}

func (it *slicePostingIter) Next() (posting, bool, error) {
	if it.i >= len(it.posts) {
		return posting{}, false, nil
	}
	p := it.posts[it.i]
	it.i++
	return p, true, nil
}

func (it *slicePostingIter) SkipTo(did uint32) (posting, bool, error) {
	lo, hi := it.i, len(it.posts)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if it.posts[m].DocID < did {
			lo = m + 1
		} else {
			hi = m
		}
	}
	it.i = lo
	if lo >= len(it.posts) {
		return posting{}, false, nil
	}
	return it.posts[lo], true, nil
}

func (it *slicePostingIter) Len() int { return len(it.posts) }

func (it *slicePostingIter) Close() {}

// PostingsIterators implements postingsIteratorProvider over the cached
// posting lists (no positions).
// PostingsIterators 在缓存的倒排表（不含位置）上实现 postingsIteratorProvider。
func (g *glassWritableStorage) PostingsIterators(terms []string, withPos bool) ([]postingIter, error) {
	out := make([]postingIter, len(terms))
	for i, term := range terms {
		posts, err := g.PostingsNoPos(term)
		if err != nil {
			return nil, err
		}
		out[i] = &slicePostingIter{posts: posts}
	}
	return out, nil
}

// WdfUpperBound / DocLengthLowerBound expose the glass version statistics.
// DocLenTable returns all live documents' lengths indexed by docID-1.
// WdfUpperBound / DocLengthLowerBound 暴露 glass 版本的统计信息。DocLenTable
// 返回所有活跃文档的长度，以 docID-1 为下标。
func (g *glassWritableStorage) DocLenTable() []uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	g.refresh()
	// version.LastDocID also counts deleted and staged documents and is
	// maintained on add/replace; DB.Stats() would read every document.
	// version.LastDocID 还会统计已删除和已暂存的文档，并在添加/替换时维护；
	// DB.Stats() 会读取每个文档。
	t := make([]uint32, g.db.Version().LastDocID+2)
	for id, l := range g.docLens {
		if int(id) < len(t) {
			t[id] = l
		}
	}
	return t
}

func (g *glassWritableStorage) WdfUpperBound() uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	ub, _ := g.db.Bounds()
	return ub
}

func (g *glassWritableStorage) DocLengthLowerBound() uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	_, lb := g.db.Bounds()
	return lb
}

func (g *glassWritableStorage) Postings(term string) ([]posting, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	pl, err := g.cachedPostingList(term)
	if err != nil {
		return nil, err
	}
	out := make([]posting, len(pl.Entries))
	for i, e := range pl.Entries {
		out[i] = posting{DocID: e.DocID, Wdf: e.Wdf}
		if pos, _ := g.db.Positions(e.DocID, term); len(pos) > 0 {
			out[i].Pos = pos
		}
	}
	return out, nil
}

func (g *glassWritableStorage) GetDoc(docID uint32) (*docRecord, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	rec, ok := g.docCache[docID]
	if ok {
		return rec, nil
	}
	d := g.db.Doc(docID)
	if d == nil {
		return nil, nil
	}
	rec = &docRecord{DocID: docID, Data: d.Data, DocLen: d.DocLen, Values: map[ValueSlot]string{}}
	for slot, v := range d.Values {
		rec.Values[ValueSlot(slot)] = v
	}
	g.docCache[docID] = rec
	return rec, nil
}

func (g *glassWritableStorage) DocLen(docID uint32) uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	g.refresh()
	return g.docLens[docID]
}

func (g *glassWritableStorage) DocTerms(docID uint32) ([]termPosting, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	d := g.db.Doc(docID)
	if d == nil {
		return nil, nil
	}
	out := make([]termPosting, 0, len(d.Terms))
	for _, t := range d.Terms {
		out = append(out, termPosting{Term: t.Term, Wdf: t.Wdf, Pos: append([]uint32(nil), t.Pos...)})
	}
	return out, nil
}

func (g *glassWritableStorage) Positions(docID uint32, term string) ([]uint32, error) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	pos, err := g.db.Positions(docID, term)
	if err != nil {
		return nil, mapGlassError(err)
	}
	return pos, nil
}

// ---------- writes ----------
// ---------- 写入 ----------

func toGlassRecord(rec *docRecord, terms []termPosting) (glass.DocRecord, []glass.TermPosting) {
	values := make(map[uint32]string, len(rec.Values))
	for k, v := range rec.Values {
		values[uint32(k)] = v
	}
	gt := make([]glass.TermPosting, len(terms))
	for i, t := range terms {
		gt[i] = glass.TermPosting{Term: t.Term, Wdf: t.Wdf, Pos: append([]uint32(nil), t.Pos...)}
	}
	return glass.DocRecord{Data: rec.Data, Values: values}, gt
}

func (g *glassWritableStorage) Add(doc *docRecord, terms []termPosting) (uint32, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	rec, gt := toGlassRecord(doc, terms)
	did, err := g.db.AddDocument(rec, gt)
	if err != nil {
		return 0, mapGlassError(err)
	}
	g.invalidateLocked()
	return did, nil
}

func (g *glassWritableStorage) Replace(docID uint32, doc *docRecord, terms []termPosting) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	rec, gt := toGlassRecord(doc, terms)
	if err := g.db.ReplaceDocument(docID, rec, gt); err != nil {
		return mapGlassError(err)
	}
	g.invalidateLocked()
	return nil
}

func (g *glassWritableStorage) Delete(docID uint32) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.db.DeleteDocument(docID); err != nil {
		return mapGlassError(err)
	}
	g.invalidateLocked()
	return nil
}

func (g *glassWritableStorage) Commit() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.db.Commit(); err != nil {
		return mapGlassError(err)
	}
	g.invalidateLocked()
	return nil
}

func (g *glassWritableStorage) Close() error { return g.db.Close() }

func (g *glassWritableStorage) invalidateLocked() {
	g.postCache = map[string]*glass.PostingList{}
	g.docCache = map[uint32]*docRecord{}
	g.terms = nil
	g.docLens = nil
	g.docIDs = nil
}

// ---------- spelling and synonyms ----------
// ---------- 拼写和同义词 ----------

func (g *glassWritableStorage) AddSpelling(word string, freqinc uint32) error {
	g.db.AddSpelling(word, int64(freqinc))
	return nil
}

func (g *glassWritableStorage) RemoveSpelling(word string, freqdec uint32) (uint32, error) {
	g.db.AddSpelling(word, -int64(freqdec))
	return 0, nil
}

func (g *glassWritableStorage) SpellingFreq(word string) uint32 {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	return g.db.SpellingFreq(word)
}

func (g *glassWritableStorage) Spellings() []spellingEntry {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	m := g.db.Spellings()
	out := make([]spellingEntry, 0, len(m))
	for w, f := range m {
		out = append(out, spellingEntry{Word: w, Freq: f})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Word < out[j].Word })
	return out
}

func (g *glassWritableStorage) AddSynonym(term, syn string) error {
	g.db.AddSynonym(term, syn)
	return nil
}
func (g *glassWritableStorage) RemoveSynonym(term, syn string) error {
	g.db.RemoveSynonym(term, syn)
	return nil
}
func (g *glassWritableStorage) ClearSynonyms(term string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.db.ClearSynonyms(term)
	return nil
}
func (g *glassWritableStorage) Synonyms(term string) []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	return g.db.Synonyms(term)
}
func (g *glassWritableStorage) SynonymKeys() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	g.readMu.Lock()
	defer g.readMu.Unlock()
	return g.db.SynonymKeys()
}

// UUID returns the database uuid (glass writable handles).
// UUID 返回数据库的 uuid（glass 可写句柄）。
func (g *glassWritableStorage) UUID() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return formatUUID(g.db.UUID())
}

// Metadata returns a metadata value stored under key.
// Metadata 返回存储在 key 下的元数据值。
func (g *glassWritableStorage) Metadata(key string) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	v, _ := g.db.Metadata(key)
	return v
}
