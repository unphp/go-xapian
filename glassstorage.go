// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Read path over the glass tables.  Document opening and document length
// lookups follow backends/glass/glass_database.cc (open_document,
// get_doclength) and glass_document.cc; posting, position and value reads go
// through the ported cursors in the glass package.  The posting-list
// materialisation used by the original evaluator (Postings, PostingsNoPos)
// is original code, not a port.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// glass 表上的读取路径。文档打开与文档长度查询遵循
// backends/glass/glass_database.cc（open_document、get_doclength）与
// glass_document.cc；倒排表、位置与 value 的读取通过 glass 包中已移植的
// 游标完成。原求值器使用的倒排表整表物化（Postings、PostingsNoPos）
// 是自行编写的代码，而非移植实现。

package xapian

// Read-only storage over a libxapian glass database, built on the glass
// package.  Values are decoded on demand and cached per handle; a glass
// handle never modifies the database, which is what makes it safe to share a
// database directory between this engine and libxapian processes.
// 基于 glass 包的 libxapian glass 数据库只读存储。value 按需解码并按句柄
// 缓存；glass 句柄从不修改数据库，因此可以在本引擎与 libxapian 进程之间
// 安全地共享数据库目录。

import (
	"errors"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/unphp/go-xapian/glass"
)

// glassStorage implements storage (and the read-only optional capabilities)
// on top of a glass database: a directory, or a single-file container
// (xapian-compact --single-file), both of which are read-only for us.
// glassStorage 在 glass 数据库之上实现 storage（以及只读的可选能力）：
// 数据库可以是目录，也可以是单文件容器（xapian-compact --single-file），
// 两者对我们而言都是只读的。
type glassStorage struct {
	dir     string
	single  *glass.SingleFile // non-nil for a single-file database（中文：单文件数据库时非 nil）
	version *glass.Version
	tables  [glass.NumTables]*glass.Table

	mu        sync.RWMutex
	postCache map[string]*glass.PostingList
	docCache  map[uint32]*docRecord
	terms     []string
	termMu    sync.Mutex
	// postingsCache holds position-less posting slices (immutable).
	// postingsCache 保存不含位置的倒排项切片（不可变）。
	postingsCache map[string][]posting
	// valueChunks caches the most recently decoded value-stream chunk per
	// slot (immutable once decoded).  Value lookups arrive in docid order
	// (sort keys, collapse keys, GetDoc of consecutive documents), so one
	// chunk serves many lookups.
	// valueChunks 按 slot 缓存最近解码的 value 流块（解码后不可变）。
	// value 查询按 docid 顺序到达（排序键、折叠键、连续文档的 GetDoc），
	// 因此一个块可以服务多次查询。
	valueChunks map[uint32]*glass.ValueChunk

	docLens map[uint32]uint32
	// doclenPl is the cached document length postlist (GlassPostListTable).
	// doclenPl 是缓存的文档长度倒排表（GlassPostListTable）。
	doclenPl     *glass.PostList
	valueManager *glass.ValueManager
	// docLensLoaded caches loadDocLens' outcome; readers are serialised by
	// lockedGlassStorage so no sync.Once is needed (and a failed load must
	// not be cached as "no documents").
	// docLensLoaded 缓存 loadDocLens 的结果；读者由 lockedGlassStorage
	// 串行化，因此无需 sync.Once（并且加载失败不能被缓存成“没有文档”）。
	docLensLoaded bool
	docLensErr    error
	// docLensTable caches the slice form of docLens (immutable per snapshot).
	// docLensTable 缓存 docLens 的切片形式（每个快照内不可变）。
	docLensTable []uint32
}

var _ storage = (*glassStorage)(nil)
var _ docLenProvider = (*glassStorage)(nil)
var _ docTermsProvider = (*glassStorage)(nil)
var _ positionLister = (*glassStorage)(nil)
var _ extraStorage = (*glassStorage)(nil)
var _ reopener = (*glassStorage)(nil)

// openGlassStorage opens the glass database at path read-only.  path may be
// a database directory or a single-file glass database.
// openGlassStorage 以只读方式打开 path 处的 glass 数据库。path 可以是
// 数据库目录，也可以是单文件 glass 数据库。
func openGlassStorage(path string) (storage, error) {
	gs := &glassStorage{dir: path, postCache: map[string]*glass.PostingList{},
		docCache: map[uint32]*docRecord{}}
	if glass.IsSingleFile(path) {
		sf, err := glass.OpenSingleFile(path)
		if err != nil {
			if err == glass.ErrNotSingleFile {
				return nil, newError("DatabaseFormatError", "database at %q is not a glass database", path)
			}
			return nil, newError("DatabaseOpeningError", "%v", err)
		}
		gs.single = sf
	}
	if err := gs.open(); err != nil {
		if gs.single != nil {
			_ = gs.single.Close()
		}
		return nil, err
	}
	return &lockedGlassStorage{glassStorage: gs}, nil
}

func (gs *glassStorage) open() error {
	if gs.single != nil {
		v := gs.single.Version()
		gs.version = v
		for id := 0; id < glass.NumTables; id++ {
			t, err := gs.single.Table(id)
			if err != nil {
				gs.closeTables()
				return newError("DatabaseOpeningError", "%v", err)
			}
			gs.tables[id] = t
		}
		return nil
	}
	v, err := glass.ReadVersionFile(gs.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return newError("DatabaseNotFoundError", "Database at %q not found", gs.dir)
		}
		if err == glass.ErrNoVersion {
			return newError("DatabaseFormatError", "database at %q has no iamglass file", gs.dir)
		}
		return newError("DatabaseOpeningError", "%v", err)
	}
	gs.version = v
	for id := 0; id < glass.NumTables; id++ {
		t, err := glass.OpenTable(gs.dir, id, v.Roots[id], v.Revision)
		if err != nil {
			gs.closeTables()
			return newError("DatabaseOpeningError", "%v", err)
		}
		gs.tables[id] = t
	}
	return nil
}

func (gs *glassStorage) closeTables() {
	for id, t := range gs.tables {
		if t != nil {
			_ = t.Close()
			gs.tables[id] = nil
		}
	}
}

// glassReadError maps a glass read error to the public Xapian error type: a
// block reclaimed by a newer revision is DatabaseModifiedError (callers
// should reopen and retry), anything else is treated as corruption.
// glassReadError 将 glass 读取错误映射为对外的 Xapian 错误类型：被更新
// 修订号回收的块是 DatabaseModifiedError（调用方应重新打开并重试），
// 其余情况都视为损坏。
func glassReadError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, glass.ErrDatabaseModified) {
		return newError("DatabaseModifiedError", "%v", err)
	}
	return newError("DatabaseCorruptError", "%v", err)
}

// ---------- statistics ----------
// ---------- 统计信息 ----------

func (gs *glassStorage) DocCount() uint32 { return gs.version.DocCount }

func (gs *glassStorage) NextDocID() uint32 { return gs.version.LastDocID + 1 }

func (gs *glassStorage) TotalDocLen() uint64 { return gs.version.TotalLen }

func (gs *glassStorage) AvgDocLen() float64 {
	n := gs.version.DocCount
	if n == 0 {
		return 0
	}
	return float64(gs.version.TotalLen) / float64(n)
}

// ---------- term dictionary ----------
// ---------- 词典 ----------

// TermInfo returns a term's frequencies.  Glass keeps them in the posting
// list header, so this is a cached posting-list decode.
// TermInfo 返回词的频次。Glass 将其保存在倒排表头中，因此这里是一次
// 带缓存的倒排表解码。
func (gs *glassStorage) TermInfo(term string) (termInfo, bool) {
	pl, err := gs.postingList(term)
	if err != nil || pl == nil {
		return termInfo{}, false
	}
	return termInfo{DocFreq: pl.TermFreq, TotalWdf: pl.CollectionFreq}, pl.TermFreq > 0
}

// postingList decodes and caches the posting list of term.
// postingList decodes and caches the posting list of term.  Callers hold the
// handle lock (see lockedGlassStorage); no nested locking here, because the
// lock is an RWMutex and Reopen takes it exclusively.
// postingList 解码并缓存 term 的倒排表。调用方持有句柄锁（见
// lockedGlassStorage）；这里不再嵌套加锁，因为锁是 RWMutex，而 Reopen
// 以独占方式获取它。
func (gs *glassStorage) postingList(term string) (*glass.PostingList, error) {
	if pl, ok := gs.postCache[term]; ok {
		return pl, nil
	}
	pl, err := glass.ReadPostingList(gs.tables[glass.Postlist], term)
	if err != nil {
		return nil, glassReadError(err)
	}
	gs.postCache[term] = pl
	return pl, nil
}

// AllTerms lists every term of the postlist table in order.
// AllTerms 按顺序列出倒排表中的所有词。
func (gs *glassStorage) AllTerms() []string {
	gs.termMu.Lock()
	defer gs.termMu.Unlock()
	if gs.terms != nil {
		return gs.terms
	}
	var terms []string
	c := gs.tables[glass.Postlist].Cursor()
	if err := c.Rewind(); err != nil {
		return nil
	}
	for {
		if err := c.Next(); err != nil {
			return nil
		}
		if !c.Valid() {
			break
		}
		key := c.Key()
		// Null key, doclen list (00 e0), metadata (00 c0), value stats
		// (00 d0) and value chunks (00 d8) are not terms; continuation chunks
		// of a long posting list carry a docid after the term and are skipped
		// as well (only the first chunk key is exactly the term).
		// 空键、文档长度列表（00 e0）、元数据（00 c0）、value 统计
		// （00 d0）和 value 块（00 d8）都不是词；长倒排表的后续块会在
		// 词后附带 docid，同样跳过（只有第一个块键恰好等于词本身）。
		if len(key) == 0 || key[0] == 0 {
			continue
		}
		term, n := readGlassStringPreservingSort(key)
		if n != len(key) {
			continue
		}
		terms = append(terms, term)
	}
	sort.Strings(terms)
	gs.terms = terms
	return terms
}

// TermsWithPrefix enumerates the terms starting with prefix in ascending
// order by seeking the postlist B-tree to the first key of that range
// (Xapian::GlassAllTermsList with a prefix) instead of scanning the whole
// dictionary.  The same skip rules as AllTerms apply; the first key that
// decodes to a term without the prefix ends the range.
// TermsWithPrefix 按升序枚举以 prefix 开头的词：把倒排表 B 树定位到
// 该范围的第一个键（带前缀的 Xapian::GlassAllTermsList），而不是扫描整个
// 词典。适用与 AllTerms 相同的跳过规则；第一个解码出的词不含前缀的键
// 即结束范围。
func (gs *glassStorage) TermsWithPrefix(prefix string) []string {
	if prefix == "" {
		return gs.AllTerms()
	}
	terms := []string{}
	c := gs.tables[glass.Postlist].Cursor()
	// find_entry semantics: the cursor stops on the last key <= the search
	// key.  An exact hit is the term "prefix" itself (first chunk key) and
	// starts the range; otherwise step past the predecessor (or rewind when
	// the search key precedes every key in the table).
	// find_entry 语义：游标停在小于等于查找键的最后一个键上。精确命中
	// 即词 "prefix" 本身（第一个块键），也是范围的起点；否则越过前驱
	// （当查找键位于表中所有键之前时则 rewind）。
	exact, err := c.FindGE(glass.PostlistKey(prefix))
	if err != nil {
		return terms
	}
	if !exact {
		if !c.Valid() {
			if err := c.Rewind(); err != nil {
				return terms
			}
		}
		if err := c.Next(); err != nil {
			return terms
		}
	}
	for c.Valid() {
		key := c.Key()
		if len(key) != 0 && key[0] != 0 {
			if term, n := readGlassStringPreservingSort(key); n == len(key) {
				if !strings.HasPrefix(term, prefix) {
					break
				}
				terms = append(terms, term)
			}
		}
		if err := c.Next(); err != nil {
			return terms
		}
	}
	// Keys are ordered by the (order-preserving) encoded term, which is the
	// term order for every term libxapian can write; sort defensively anyway.
	// 键按保序编码后的词排序，对 libxapian 能写入的每个词而言这就是
	// 词序；尽管如此仍防御性地再排序一次。
	sort.Strings(terms)
	return terms
}

func readGlassStringPreservingSort(b []byte) (string, int) {
	var out []byte
	i := 0
	for i < len(b) {
		ch := b[i]
		i++
		if ch == 0 {
			if i == len(b) || b[i] != 0xff {
				break
			}
			i++
		}
		out = append(out, ch)
	}
	return string(out), i
}

// Postings returns the (docid, wdf) list of term with positions attached
// from the position table.
// Postings 返回 term 的 (docid, wdf) 列表，并从位置表附加位置信息。
func (gs *glassStorage) Postings(term string) ([]posting, error) {
	pl, err := gs.postingList(term)
	if err != nil {
		return nil, err
	}
	out := make([]posting, len(pl.Entries))
	for i, e := range pl.Entries {
		out[i] = posting{DocID: e.DocID, Wdf: e.Wdf}
	}
	// Attach positions (one table lookup per document with positions).
	// 附加位置信息（对有位置的每个文档做一次查表）。
	if !gs.tables[glass.Position].Empty() {
		for i := range out {
			pos, err := gs.Positions(out[i].DocID, term)
			if err != nil {
				return nil, err
			}
			out[i].Pos = pos
		}
	}
	return out, nil
}

// glassPostingIter adapts *glass.PostingCursor to postingIter.  The handle
// lock is held from open until the last iterator of the group is Closed so
// that Reopen/Close cannot swap the tables under the iteration.
// glassPostingIter 将 *glass.PostingCursor 适配为 postingIter。句柄锁从
// 打开起一直持有，直到该组最后一个迭代器被 Close，这样 Reopen/Close
// 就无法在迭代过程中替换表。
type glassPostingIter struct {
	gs      *lockedGlassStorage
	pc      *glass.PostingCursor
	withPos bool
	term    string
	refs    *int // shared by the group; the last Close releases the lock（中文：由整组共享；最后一个 Close 释放锁）
}

func (it *glassPostingIter) conv(e glass.PostlistEntry) posting {
	p := posting{DocID: e.DocID, Wdf: e.Wdf}
	if it.withPos {
		p.Pos, _ = it.gs.glassStorage.Positions(e.DocID, it.term)
	}
	return p
}

func (it *glassPostingIter) Next() (posting, bool, error) {
	e, ok, err := it.pc.Next()
	if err != nil || !ok {
		return posting{}, false, err
	}
	return it.conv(e), true, nil
}

func (it *glassPostingIter) SkipTo(did uint32) (posting, bool, error) {
	e, ok, err := it.pc.SkipTo(did)
	if err != nil || !ok {
		return posting{}, false, err
	}
	return it.conv(e), true, nil
}

func (it *glassPostingIter) Len() int { return it.pc.Len() }

func (it *glassPostingIter) Close() {
	if it.pc != nil {
		it.pc.Close()
		it.pc = nil
		*it.refs--
		if *it.refs == 0 {
			it.gs.runlock()
		}
	}
}

// PostingsIterators implements postingsIteratorProvider: all cursors are
// opened under a single read lock.
// PostingsIterators 实现 postingsIteratorProvider：所有游标都在同一把
// 读锁下打开。
func (l *lockedGlassStorage) PostingsIterators(terms []string, withPos bool) ([]postingIter, error) {
	l.rlock()
	refs := new(int)
	out := make([]postingIter, len(terms))
	for i, term := range terms {
		pc, err := glass.OpenPostingCursor(l.tables[glass.Postlist], term)
		if err != nil {
			for _, x := range out {
				if x != nil {
					x.Close()
				}
			}
			l.runlock()
			return nil, err
		}
		*refs++
		out[i] = &glassPostingIter{gs: l, pc: pc, withPos: withPos, term: term, refs: refs}
	}
	return out, nil
}

// PostingsNoPos returns the (docid, wdf) list of term without positions.
// PostingsNoPos 返回 term 的 (docid, wdf) 列表，不含位置。
func (gs *glassStorage) PostingsNoPos(term string) ([]posting, error) {
	if pl, ok := gs.postingsCache[term]; ok {
		return pl, nil
	}
	pl, err := gs.postingList(term)
	if err != nil {
		return nil, err
	}
	out := make([]posting, len(pl.Entries))
	for i, e := range pl.Entries {
		out[i] = posting{DocID: e.DocID, Wdf: e.Wdf}
	}
	if gs.postingsCache == nil {
		gs.postingsCache = map[string][]posting{}
	}
	gs.postingsCache[term] = out
	return out, nil
}

// WdfUpperBound / DocLengthLowerBound expose the glass version statistics.
// DocLenTable returns all document lengths as a slice indexed by docID-1.
// WdfUpperBound / DocLengthLowerBound 暴露 glass 版本统计信息。
// DocLenTable 返回全部文档长度，为按 docID-1 索引的切片。
func (gs *glassStorage) DocLenTable() []uint32 {
	if gs.docLensTable != nil {
		return gs.docLensTable
	}
	if err := gs.loadDocLens(); err != nil {
		return nil
	}
	t := make([]uint32, gs.version.LastDocID+1)
	for id, l := range gs.docLens {
		if int(id) < len(t) {
			t[id] = l
		}
	}
	gs.docLensTable = t
	return t
}

func (gs *glassStorage) WdfUpperBound() uint32       { return gs.version.WdfUB }
func (gs *glassStorage) DocLengthLowerBound() uint32 { return gs.version.DocLenLB }

// Positions returns the position list of term in docID.
// Positions 返回 term 在 docID 中的位置列表。
func (gs *glassStorage) Positions(docID uint32, term string) ([]uint32, error) {
	tag, found, err := gs.tables[glass.Position].Get(glass.PositionKey(docID, term))
	if err != nil {
		return nil, glassReadError(err)
	}
	if !found {
		return nil, nil
	}
	pos, err := glass.DecodePositions(tag)
	if err != nil {
		return nil, glassReadError(err)
	}
	return pos, nil
}

// ---------- documents ----------
// ---------- 文档 ----------

// GetDoc returns a document with its data, values and length.
// doclenList is GlassPostListTable::doclen_pl: the cached postlist of the
// document length table, moved with jump_to for each lookup
// (GlassPostListTable::get_doclength).
// GetDoc 返回包含数据、value 和长度的文档。
// doclenList 是 GlassPostListTable::doclen_pl：文档长度表的缓存倒排表，
// 每次查询通过 jump_to 移动（GlassPostListTable::get_doclength）。
func (gs *glassStorage) doclenList() (pl *glass.PostList, err error) {
	if gs.doclenPl == nil {
		// GlassPostList's constructor throws (here: a block of a newer
		// revision than the snapshot is DatabaseModifiedError).
		// GlassPostList 的构造函数会抛异常（这里：比快照更新的修订号的
		// 块会变成 DatabaseModifiedError）。
		defer func() {
			if r := recover(); r != nil {
				if e, ok := r.(error); ok {
					pl, err = nil, glassReadError(e)
				} else {
					pl, err = nil, newError("DatabaseError", "%v", r)
				}
			}
		}()
		// The cached list lives as long as the database: a match spy may
		// fetch a document while a match is in progress, and that match's
		// EndMatch must not release this list.
		// 该缓存列表与数据库同生命周期：匹配 spy 可能在匹配进行中取文档，
		// 那次匹配的 EndMatch 不得释放本列表。
		gs.doclenPl = glass.OpenPostListPersistent(gs.tables[glass.Postlist], gs.tables[glass.Position], "")
	}
	return gs.doclenPl, nil
}

// getDoclength is GlassDatabase::get_doclength: false when the document does
// not exist.
// getDoclength 即 GlassDatabase::get_doclength：文档不存在时返回 false。
func (gs *glassStorage) getDoclength(docID uint32) (uint32, bool, error) {
	pl, err := gs.doclenList()
	if err != nil {
		return 0, false, err
	}
	ok := pl.JumpTo(docID)
	if err := pl.Err(); err != nil {
		return 0, false, glassReadError(err)
	}
	if !ok {
		return 0, false, nil
	}
	return pl.GetWDF(), true, nil
}

// GetDoc is GlassDatabase::open_document(did, lazy = false) plus the reads
// the Document API performs: existence through the document length table,
// the data payload from the docdata table, and every value through the
// value manager (GlassDocument::fetch_data / fetch_all_values).
// GetDoc 是 GlassDatabase::open_document(did, lazy = false) 加上 Document
// API 所执行的读取：通过文档长度表判断存在性，从 docdata 表取数据负载，
// 并通过 value manager 取每个 value（GlassDocument::fetch_data /
// fetch_all_values）。
func (gs *glassStorage) GetDoc(docID uint32) (*docRecord, error) {
	if docID == 0 {
		return nil, nil
	}
	rec, cached := gs.docCache[docID]
	if cached {
		return rec, nil
	}
	// This will report DocNotFoundError if the document doesn't exist.
	// 如果文档不存在，这里会报告 DocNotFoundError。
	doclen, exists, err := gs.getDoclength(docID)
	if err != nil || !exists {
		return nil, err
	}
	rec = &docRecord{DocID: docID, Values: map[ValueSlot]string{}, DocLen: doclen}
	tag, found, err := gs.tables[glass.Docdata].Get(glass.DocDataKey(docID))
	if err != nil {
		return nil, glassReadError(err)
	}
	if found {
		rec.Data = string(tag)
	}
	vm, err := gs.valueManagerOnce()
	if err != nil {
		return nil, err
	}
	values, err := vm.GetAllValues(docID)
	if err != nil {
		return nil, glassReadError(err)
	}
	for slot, v := range values {
		rec.Values[ValueSlot(slot)] = v
	}
	gs.docCache[docID] = rec
	return rec, nil
}

// OpenDocument is GlassDatabase::open_document(did, lazy = true): nothing
// is read; the storage itself is the document's fetcher.
// OpenDocument 即 GlassDatabase::open_document(did, lazy = true)：不读取
// 任何内容；存储本身就是该文档的取数器。
func (gs *glassStorage) OpenDocument(docID uint32) (docSource, error) {
	if docID == 0 {
		return nil, newError("InvalidArgumentError", "document id 0 is invalid")
	}
	// A document that does not exist is DocNotFoundError here (this
	// package's API reports it at open rather than at the first fetch).
	// 这里对不存在的文档返回 DocNotFoundError（本包的 API 在打开时
	// 报告，而不是在第一次取数时）。
	if _, exists, err := gs.getDoclength(docID); err != nil {
		return nil, err
	} else if !exists {
		return nil, newError("DocNotFoundError", "Document id %d not found", docID)
	}
	return glassDocSource{gs: gs}, nil
}

// glassDocSource is GlassDocument's view of the database.
// glassDocSource 是 GlassDocument 对数据库的视图。
type glassDocSource struct{ gs *glassStorage }

// FetchValue is GlassDocument::fetch_value.
// FetchValue 即 GlassDocument::fetch_value。
func (s glassDocSource) FetchValue(did uint32, slot ValueSlot) (string, error) {
	vm, err := s.gs.valueManagerOnce()
	if err != nil {
		return "", err
	}
	v, err := vm.GetValue(did, uint32(slot))
	if err != nil {
		return "", glassReadError(err)
	}
	return v, nil
}

// FetchAllValues is GlassDocument::fetch_all_values.
// FetchAllValues 即 GlassDocument::fetch_all_values。
func (s glassDocSource) FetchAllValues(did uint32) (map[ValueSlot]string, error) {
	vm, err := s.gs.valueManagerOnce()
	if err != nil {
		return nil, err
	}
	vals, err := vm.GetAllValues(did)
	if err != nil {
		return nil, glassReadError(err)
	}
	out := make(map[ValueSlot]string, len(vals))
	for slot, v := range vals {
		out[ValueSlot(slot)] = v
	}
	return out, nil
}

// FetchData is GlassDocument::fetch_data (get_document_data).
// FetchData 即 GlassDocument::fetch_data（get_document_data）。
func (s glassDocSource) FetchData(did uint32) (string, error) {
	tag, found, err := s.gs.tables[glass.Docdata].Get(glass.DocDataKey(did))
	if err != nil {
		return "", glassReadError(err)
	}
	if !found {
		return "", nil
	}
	return string(tag), nil
}

// valueManagerOnce is GlassDatabase::get_value_manager: the value manager
// is created on first use (open() drops it with the other caches).
// valueManagerOnce 即 GlassDatabase::get_value_manager：value manager
// 首次使用时创建（open() 会随其他缓存一起丢弃它）。
func (gs *glassStorage) valueManagerOnce() (*glass.ValueManager, error) {
	if gs.valueManager == nil {
		gs.valueManager = glass.NewValueManager(gs.tables[glass.Postlist], gs.tables[glass.Termlist])
	}
	return gs.valueManager, nil
}

// loadDocLens reads the whole document length list once per open snapshot
// (only the original evaluator's DocLenTable needs it; it uses its own
// reader so that the cached lookup cursor is not disturbed).
// loadDocLens 每个打开的快照读取一次完整的文档长度列表（只有原求值器的
// DocLenTable 需要它；它使用自己的读取器，以免扰动缓存的查询游标）。
func (gs *glassStorage) loadDocLens() error {
	if gs.docLensLoaded {
		return gs.docLensErr
	}
	gs.docLensLoaded = true
	dl, err := glass.ReadPostingList(gs.tables[glass.Postlist], "")
	if err != nil {
		gs.docLensErr = glassReadError(err)
		return gs.docLensErr
	}
	m := make(map[uint32]uint32, len(dl.Entries))
	for _, e := range dl.Entries {
		m[e.DocID] = e.Wdf
	}
	gs.docLens = m
	return nil
}

// DocLen implements docLenProvider: the document length without decoding the
// document (GlassPostListTable::get_doclength).
// DocLen 实现 docLenProvider：不解码文档即可取得文档长度
// （GlassPostListTable::get_doclength）。
func (gs *glassStorage) DocLen(docID uint32) uint32 {
	l, _, err := gs.getDoclength(docID)
	if err != nil {
		return 0
	}
	return l
}

// docLen is DocLen with an error result (a stale snapshot reports
// DatabaseModifiedError, as libxapian's readers do).
// docLen 是带错误结果的 DocLen（过期的快照会报告
// DatabaseModifiedError，与 libxapian 的读取器一致）。
func (gs *glassStorage) docLen(docID uint32) (uint32, error) {
	l, _, err := gs.getDoclength(docID)
	return l, err
}

// DocTerms implements docTermsProvider: a document's terms with wdf.
// DocTerms 实现 docTermsProvider：返回文档的词及其 wdf。
func (gs *glassStorage) DocTerms(docID uint32) ([]termPosting, error) {
	tag, found, err := gs.tables[glass.Termlist].Get(glass.TermlistKey(docID))
	if err != nil {
		return nil, glassReadError(err)
	}
	if !found {
		return nil, nil
	}
	tl, err := glass.DecodeTermList(tag)
	if err != nil {
		return nil, glassReadError(err)
	}
	out := make([]termPosting, 0, len(tl.Entries))
	for _, e := range tl.Entries {
		out = append(out, termPosting{Term: e.Term, Wdf: e.Wdf})
	}
	return out, nil
}

// loadValues reads the values of docID from every used slot.
// loadValues 从每个已使用的 slot 读取 docID 的 value。
func (gs *glassStorage) loadValues(docID uint32, rec *docRecord) error {
	tag, found, err := gs.tables[glass.Termlist].Get(glass.UsedSlotsKey(docID))
	if err != nil {
		return glassReadError(err)
	}
	if !found {
		return nil
	}
	for _, slot := range glass.DecodeUsedSlots(tag) {
		v, err := gs.value(docID, slot)
		if err != nil {
			return err
		}
		if v != nil {
			rec.Values[ValueSlot(slot)] = *v
		}
	}
	return nil
}

// value reads one stored value by locating its value stream chunk.  The
// chunk covering docID is remembered per slot so that a later lookup for a
// docid inside the same chunk needs no B-tree descent or tag decompression.
// value 通过定位 value 流块来读取一个已存储的 value。每个 slot 会记住
// 覆盖 docID 的块，因此之后查询同一块内的 docid 时无需再做 B 树下降
// 或 tag 解压。
func (gs *glassStorage) value(docID, slot uint32) (*string, error) {
	if vc := gs.valueChunks[slot]; vc != nil && valueChunkCovers(vc, docID) {
		return valueInChunk(vc, docID), nil
	}
	c := gs.tables[glass.Postlist].Cursor()
	found, err := c.FindGE(glass.ValueChunkKey(slot, docID))
	if err != nil {
		return nil, glassReadError(err)
	}
	if !found {
		// FindGE leaves the cursor on the last key <= the search key: that
		// is the chunk covering docID, or a key of another slot/type (which
		// the checks below reject).  Do not step back further.
		// FindGE 将游标留在小于等于查找键的最后一个键上：那要么是覆盖
		// docID 的块，要么是其他 slot/类型的键（下面的检查会拒绝）。不要
		// 再继续后退。
		if !c.Valid() {
			return nil, nil
		}
	}
	key := c.Key()
	if len(key) < 3 || key[0] != 0 || key[1] != 0xd8 {
		return nil, nil
	}
	r := glass.NewReader(key)
	r.Skip(2)
	if r.Uint() != uint64(slot) {
		return nil, nil
	}
	firstDid := uint32(r.UintPreservingSort())
	tag, err := c.Tag()
	if err != nil {
		return nil, glassReadError(err)
	}
	vc, err := glass.DecodeValueChunk(tag, firstDid)
	if err != nil {
		return nil, glassReadError(err)
	}
	if gs.valueChunks == nil {
		gs.valueChunks = map[uint32]*glass.ValueChunk{}
	}
	gs.valueChunks[slot] = vc
	return valueInChunk(vc, docID), nil
}

// valueChunkCovers reports whether docID lies between a chunk's first and
// last docid (docids without a value in the slot are simply absent from
// the entry list).
// valueChunkCovers 报告 docID 是否位于块的第一个与最后一个 docid 之间
// （在该 slot 中没有 value 的 docid 只是不在这份条目列表中）。
func valueChunkCovers(vc *glass.ValueChunk, docID uint32) bool {
	if len(vc.Entries) == 0 || docID < vc.Entries[0].DocID {
		return false
	}
	return docID <= vc.Entries[len(vc.Entries)-1].DocID
}

// valueInChunk returns the entry for docID, or nil when it has no value.
// valueInChunk 返回 docID 对应的条目；没有 value 时返回 nil。
func valueInChunk(vc *glass.ValueChunk, docID uint32) *string {
	lo, hi := 0, len(vc.Entries)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if vc.Entries[mid].DocID < docID {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo < len(vc.Entries) && vc.Entries[lo].DocID == docID {
		return &vc.Entries[lo].Value
	}
	return nil
}

// ValueAt returns the value stored in slot for docID, or "" when the
// document has no value in that slot.  It is the single-slot counterpart of
// GetDoc used by sort and collapse keys (Xapian::ValueStreamDocument).
// ValueAt 返回 docID 在 slot 中存储的 value；该文档在该 slot 中没有
// value 时返回 ""。它是排序键与折叠键使用的 GetDoc 的单 slot 对应物
// （Xapian::ValueStreamDocument）。
func (gs *glassStorage) ValueAt(docID, slot uint32) (string, error) {
	v, err := gs.value(docID, slot)
	if err != nil || v == nil {
		return "", err
	}
	return *v, nil
}

// ValueCount returns a value slot's statistics.
// ValueCount 返回一个 value slot 的统计信息。
func (gs *glassStorage) ValueCount(slot ValueSlot) (glass.ValueStats, bool) {
	tag, found, err := gs.tables[glass.Postlist].Get(glass.ValueStatsKey(uint32(slot)))
	if err != nil || !found {
		return glass.ValueStats{}, false
	}
	vs, err := glass.DecodeValueStats(tag)
	return vs, err == nil
}

// Metadata returns the metadata value stored under key ("" if none).
// Metadata 返回保存在 key 下的元数据值（不存在时为 ""）。
func (gs *glassStorage) Metadata(key string) (string, bool) {
	tag, found, err := gs.tables[glass.Postlist].Get(glass.MetadataKey(key))
	if err != nil || !found {
		return "", false
	}
	return string(tag), true
}

// ---------- spelling and synonyms ----------
// ---------- 拼写与同义词 ----------

func (gs *glassStorage) spelling() map[string]uint32 {
	out := map[string]uint32{}
	c := gs.tables[glass.Spelling].Cursor()
	if err := c.Rewind(); err != nil {
		return out
	}
	for {
		if err := c.Next(); err != nil {
			return out
		}
		if !c.Valid() {
			return out
		}
		key := c.Key()
		if len(key) > 1 && key[0] == 'W' {
			tag, err := c.Tag()
			if err != nil {
				continue
			}
			out[string(key[1:])] = uint32(glass.NewReader(tag).UintLast())
		}
	}
}

func (gs *glassStorage) SpellingFreq(word string) uint32 {
	tag, found, err := gs.tables[glass.Spelling].Get([]byte("W" + word))
	if err != nil || !found {
		return 0
	}
	return uint32(glass.NewReader(tag).UintLast())
}

func (gs *glassStorage) Spellings() []spellingEntry {
	m := gs.spelling()
	out := make([]spellingEntry, 0, len(m))
	for w, f := range m {
		out = append(out, spellingEntry{Word: w, Freq: f})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Word < out[j].Word })
	return out
}

func (gs *glassStorage) Synonyms(term string) []string {
	tag, found, err := gs.tables[glass.Synonym].Get([]byte(term))
	if err != nil || !found {
		return nil
	}
	return glass.DecodeSynonyms(tag)
}

func (gs *glassStorage) SynonymKeys() []string {
	var out []string
	c := gs.tables[glass.Synonym].Cursor()
	if err := c.Rewind(); err != nil {
		return nil
	}
	for {
		if err := c.Next(); err != nil {
			return nil
		}
		if !c.Valid() {
			break
		}
		if len(c.Key()) > 0 {
			out = append(out, string(c.Key()))
		}
	}
	sort.Strings(out)
	return out
}

// ---------- unsupported write paths ----------
// ---------- 不支持的写入路径 ----------

func (gs *glassStorage) readOnlyErr() error {
	return newError("InvalidOperationError", "glass databases are opened read-only by this handle; use OpenWritableGlass to modify")
}

func (gs *glassStorage) Add(*docRecord, []termPosting) (uint32, error)   { return 0, gs.readOnlyErr() }
func (gs *glassStorage) Replace(uint32, *docRecord, []termPosting) error { return gs.readOnlyErr() }
func (gs *glassStorage) Delete(uint32) error                             { return gs.readOnlyErr() }
func (gs *glassStorage) Commit() error                                   { return gs.readOnlyErr() }
func (gs *glassStorage) AddSpelling(string, uint32) error                { return gs.readOnlyErr() }
func (gs *glassStorage) RemoveSpelling(string, uint32) (uint32, error) {
	return 0, gs.readOnlyErr()
}
func (gs *glassStorage) AddSynonym(string, string) error    { return gs.readOnlyErr() }
func (gs *glassStorage) RemoveSynonym(string, string) error { return gs.readOnlyErr() }
func (gs *glassStorage) ClearSynonyms(string) error         { return gs.readOnlyErr() }

// Close releases the table files.
// Close 释放表文件。
func (gs *glassStorage) Close() error {
	gs.closeTables()
	if gs.single != nil {
		err := gs.single.Close()
		gs.single = nil
		return err
	}
	return nil
}

// resetCaches drops everything derived from the old version.
// resetCaches 丢弃所有从旧版本派生的内容。
func (gs *glassStorage) resetCaches() {
	gs.postCache = map[string]*glass.PostingList{}
	gs.postingsCache = map[string][]posting{}
	gs.valueChunks = map[uint32]*glass.ValueChunk{}
	gs.docCache = map[uint32]*docRecord{}
	gs.terms = nil
	gs.docLens = nil
	gs.docLensTable = nil
	gs.docLensLoaded = false
	gs.docLensErr = nil
	// The value manager and the doclen list keep cursors on the old tables.
	// value manager 与文档长度列表在旧表上持有游标。
	gs.valueManager = nil
	if gs.doclenPl != nil {
		gs.doclenPl.Release()
		gs.doclenPl = nil
	}
}

// Reopen reloads the database if the version file changed on disk.  A
// single-file database is reopened by path, since a compaction may have
// replaced the file itself.  The caller (lockedGlassStorage) holds the
// exclusive lock: the version compare below reads gs.version.
// Reopen 在磁盘上的版本文件发生变化时重新加载数据库。单文件数据库
// 按路径重新打开，因为压缩（compaction）可能已经替换了文件本身。
// 调用方（lockedGlassStorage）持有独占锁：下面的版本比较会读取
// gs.version。
func (gs *glassStorage) Reopen() (bool, error) {
	if gs.single != nil {
		sf, err := glass.OpenSingleFile(gs.dir)
		if err != nil {
			return false, newError("DatabaseOpeningError", "%v", err)
		}
		v := sf.Version()
		if v.Revision == gs.version.Revision && v.UUID == gs.version.UUID {
			_ = sf.Close()
			return false, nil
		}
		gs.closeTables()
		gs.resetCaches()
		old := gs.single
		gs.single = sf
		if err := gs.open(); err != nil {
			// Keep serving the previous snapshot.
			// 继续使用上一个快照提供服务。
			gs.single = old
			_ = sf.Close()
			if err2 := gs.open(); err2 != nil {
				return false, err
			}
			return false, nil
		}
		_ = old.Close()
		return true, nil
	}
	v, err := glass.ReadVersionFile(gs.dir)
	if err != nil {
		return false, newError("DatabaseOpeningError", "%v", err)
	}
	if v.Revision == gs.version.Revision && v.UUID == gs.version.UUID {
		return false, nil
	}
	old := gs.version
	gs.closeTables()
	gs.resetCaches()
	if err := gs.open(); err != nil {
		// A commit may be in flight (version file being replaced): keep
		// serving the previous snapshot instead of leaving the handle
		// without tables.
		// 提交可能正在进行（版本文件正在被替换）：继续使用上一个快照，
		// 而不是让句柄处于没有表的状态。
		gs.version = old
		if err2 := gs.open(); err2 != nil {
			return false, err
		}
		return false, nil
	}
	return true, nil
}

// lockedGlassStorage serialises the users of a read-only glass handle.  The
// glass Table keeps a mutable block cache and glassStorage keeps decoded
// caches, so reads are serialised among themselves (readMu) and against
// Reopen/Close (mu).  Everything below the storage interface still runs on
// the embedded *glassStorage without re-locking.
// lockedGlassStorage 串行化只读 glass 句柄的使用者。glass Table 持有
// 可变的块缓存，glassStorage 持有解码缓存，因此读操作之间（readMu）
// 以及与 Reopen/Close 之间（mu）都要串行化。存储接口以下的所有操作
// 仍然在嵌入的 *glassStorage 上运行，不会再次加锁。
type lockedGlassStorage struct {
	*glassStorage
	readMu sync.Mutex
}

var _ storage = (*lockedGlassStorage)(nil)
var _ termsPrefixProvider = (*lockedGlassStorage)(nil)
var _ slotValueReader = (*lockedGlassStorage)(nil)
var _ docLenProvider = (*lockedGlassStorage)(nil)
var _ docTermsProvider = (*lockedGlassStorage)(nil)
var _ positionLister = (*lockedGlassStorage)(nil)
var _ extraStorage = (*lockedGlassStorage)(nil)
var _ reopener = (*lockedGlassStorage)(nil)

func (l *lockedGlassStorage) rlock()   { l.mu.RLock(); l.readMu.Lock() }
func (l *lockedGlassStorage) runlock() { l.readMu.Unlock(); l.mu.RUnlock() }

func (l *lockedGlassStorage) DocCount() uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.DocCount()
}
func (l *lockedGlassStorage) NextDocID() uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.NextDocID()
}
func (l *lockedGlassStorage) TotalDocLen() uint64 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.TotalDocLen()
}
func (l *lockedGlassStorage) AvgDocLen() float64 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.AvgDocLen()
}
func (l *lockedGlassStorage) TermInfo(term string) (termInfo, bool) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.TermInfo(term)
}
func (l *lockedGlassStorage) AllTerms() []string {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.AllTerms()
}

func (l *lockedGlassStorage) TermsWithPrefix(prefix string) []string {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.TermsWithPrefix(prefix)
}

func (l *lockedGlassStorage) ValueAt(docID, slot uint32) (string, error) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.ValueAt(docID, slot)
}
func (l *lockedGlassStorage) PostingsNoPos(term string) ([]posting, error) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.PostingsNoPos(term)
}

func (l *lockedGlassStorage) WdfUpperBound() uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.WdfUpperBound()
}

func (l *lockedGlassStorage) DocLengthLowerBound() uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.DocLengthLowerBound()
}

func (l *lockedGlassStorage) Postings(term string) ([]posting, error) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.Postings(term)
}
func (l *lockedGlassStorage) Positions(docID uint32, term string) ([]uint32, error) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.Positions(docID, term)
}

// OpenDocument is lockedGlassStorage's open_document: every fetch takes the
// read lock for its duration.
// OpenDocument 是 lockedGlassStorage 的 open_document：每次取数期间都
// 持有读锁。
func (l *lockedGlassStorage) OpenDocument(docID uint32) (docSource, error) {
	l.rlock()
	defer l.runlock()
	if _, err := l.glassStorage.OpenDocument(docID); err != nil {
		return nil, err
	}
	return lockedDocSource{l: l}, nil
}

type lockedDocSource struct{ l *lockedGlassStorage }

func (s lockedDocSource) FetchValue(did uint32, slot ValueSlot) (string, error) {
	s.l.rlock()
	defer s.l.runlock()
	return s.l.docSource().FetchValue(did, slot)
}

func (s lockedDocSource) FetchAllValues(did uint32) (map[ValueSlot]string, error) {
	s.l.rlock()
	defer s.l.runlock()
	return s.l.docSource().FetchAllValues(did)
}

func (s lockedDocSource) FetchData(did uint32) (string, error) {
	s.l.rlock()
	defer s.l.runlock()
	return s.l.docSource().FetchData(did)
}

// docSource returns the wrapped storage's fetcher.
// docSource 返回被包装存储的取数器。
func (l *lockedGlassStorage) docSource() docSource { return glassDocSource{gs: l.glassStorage} }

func (l *lockedGlassStorage) GetDoc(docID uint32) (*docRecord, error) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.GetDoc(docID)
}
func (l *lockedGlassStorage) DocLenTable() []uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.DocLenTable()
}

func (l *lockedGlassStorage) DocLen(docID uint32) uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.DocLen(docID)
}
func (l *lockedGlassStorage) DocTerms(docID uint32) ([]termPosting, error) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.DocTerms(docID)
}
func (l *lockedGlassStorage) ValueCount(slot ValueSlot) (glass.ValueStats, bool) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.ValueCount(slot)
}
func (l *lockedGlassStorage) Metadata(key string) (string, bool) {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.Metadata(key)
}
func (l *lockedGlassStorage) SpellingFreq(word string) uint32 {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.SpellingFreq(word)
}
func (l *lockedGlassStorage) Spellings() []spellingEntry {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.Spellings()
}
func (l *lockedGlassStorage) Synonyms(term string) []string {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.Synonyms(term)
}
func (l *lockedGlassStorage) SynonymKeys() []string {
	l.rlock()
	defer l.runlock()
	return l.glassStorage.SynonymKeys()
}
func (l *lockedGlassStorage) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.glassStorage.Close()
}

func (l *lockedGlassStorage) Reopen() (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.glassStorage.Reopen()
}
