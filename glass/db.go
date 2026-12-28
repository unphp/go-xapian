// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_database.cc, glass_version.cc.
// glass database open/commit, version file
// 移植自 xapian-core 2.2.1：backends/glass/glass_database.cc、glass_version.cc。
// glass 数据库打开/提交、版本文件。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// DB is a writable glass database: the six tables plus the version file.
//
// Writes are staged in memory and applied to the tables on Commit, which
// writes a new revision the way libxapian does — modified blocks are written
// to new blocks (copy-on-write), the table files are fsynced, and the new
// version file is written last and renamed over iamglass so that a reader
// always sees either the old or the new revision.
// DB 是可写的 glass 数据库：六张表加上版本文件。
//
// 写入先暂存在内存中，在 Commit 时应用到各表；Commit 会像 libxapian 一样
// 写出一个新修订号——被修改的块写入新块（写时复制），各表文件执行 fsync，
// 新的版本文件最后写入并重命名为 iamglass，因此读者看到的
// 总是旧修订号或新修订号之一。
type DB struct {
	dir     string
	version *Version
	writers [NumTables]*Writer

	// Staged document changes keyed by docid.
	// 按 docid 键控的暂存文档变更。
	docs      map[uint32]*stagedDoc
	deleted   map[uint32]bool
	spellings map[string]int64
	synOps    []synOp
	meta      map[string]string
	staged    bool
	// open state
	// 打开状态
	closed bool
	// baseRev is the revision the writers were opened against.
	// baseRev 是各写入器打开时所基于的修订号。
	baseRev uint32
	// lockFile holds the writer lock (flintlock) for an existing database.
	// lockFile 保存已有数据库的写者锁（flintlock）。
	lockFile *os.File
	// changes collects the blocks written by the commit in progress so a
	// changeset can be written for replication; nil unless MaxChangesets > 0.
	// changes 收集当前进行中的提交所写入的块，以便写出用于复制的变更集；除非 MaxChangesets > 0，否则为 nil。
	changes         *changesetWriter
	maxChangesets   uint32
	oldestChangeset uint32
}

type stagedDoc struct {
	rec   docRecord
	terms []termPosting
}

// docRecord and termPosting mirror the main package's types (kept local to
// avoid an import cycle).
// docRecord 和 termPosting 与主包中的类型对应（保留在本地以避免循环导入）。
type docRecord struct {
	DocID  uint32
	Data   string
	Values map[uint32]string
	DocLen uint32
}

type termPosting struct {
	Term string
	Wdf  uint32
	Pos  []uint32
}

type synOp struct {
	kind      byte // 'a' add, 'r' remove, 'c' clear（中文：'a' 表示添加，'r' 表示移除，'c' 表示清空）
	term, syn string
}

// ErrClosed is returned by operations on a committed-and-closed DB.
// 对已提交并关闭的 DB 执行操作时返回 ErrClosed。
var ErrClosed = errors.New("glass: database is closed")

// Options controls OpenWritable.
// Options 控制 OpenWritable 的行为。
type Options struct {
	// Create creates the database if it does not exist (DB_CREATE_OR_OPEN).
	// Create 在数据库不存在时创建它（DB_CREATE_OR_OPEN）。
	Create bool
	// BlockSize is the B-tree block size (2048..65536, power of two);
	// 0 selects glass's default of 8192.
	// BlockSize 是 B 树的块大小（2048..65536，2 的幂）；0 表示采用 glass 默认值 8192。
	BlockSize int
	// MaxChangesets is the number of changeset files to retain for
	// replication (Xapian's XAPIAN_MAX_CHANGESETS).  0 (the default) keeps
	// none, so replicas always need a full copy.
	// MaxChangesets 是保留下来用于复制的变更集文件数量（对应 Xapian 的 XAPIAN_MAX_CHANGESETS）。0（默认值）表示一个也不保留，因此副本总是需要完整复制。
	MaxChangesets uint32
}

// OpenWritable opens the glass database in dir for writing, taking the
// writer lock (flintlock) like libxapian does.
// OpenWritable 以写模式打开 dir 中的 glass 数据库，并像 libxapian 一样获取写者锁（flintlock）。
func OpenWritable(dir string, opts Options) (*DB, error) {
	if dir == "" {
		return nil, errors.New("glass: empty database path")
	}
	if _, err := os.Stat(filepath.Join(dir, "iamglass")); err != nil {
		if !os.IsNotExist(err) {
			return nil, err
		}
		if !opts.Create {
			return nil, fmt.Errorf("glass: %s: DatabaseNotFoundError", dir)
		}
		return createDB(dir, opts)
	}
	return openExisting(dir, opts)
}

func createDB(dir string, opts Options) (*DB, error) {
	bs := opts.BlockSize
	if bs == 0 {
		bs = DefaultBlockSize
	}
	if bs < 2048 || bs > 65536 || bs&(bs-1) != 0 {
		return nil, fmt.Errorf("glass: invalid block size %d", bs)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "flintlock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	lock.Close()
	// Remove any stale files from a previous database at this path.
	// 删除此路径下上一个数据库残留的任何过期文件。
	for _, n := range TableFiles {
		os.Remove(filepath.Join(dir, n+".glass"))
	}
	os.Remove(filepath.Join(dir, "iamglass"))
	v := &Version{Revision: 0}
	if _, err := rand.Read(v.UUID[:]); err != nil {
		return nil, err
	}
	for i := range v.Roots {
		v.Roots[i] = RootInfo{BlockSize: bs, FakeRoot: true, Sequential: true,
			CompressMin: compressMinFor(i)}
	}
	db := &DB{dir: dir, version: v, baseRev: 0,
		maxChangesets: opts.MaxChangesets}
	if err := db.openTables(true); err != nil {
		return nil, err
	}
	// libxapian's DB_CREATE leaves a valid (empty) revision-0 database
	// immediately, so do the same.
	// libxapian 的 DB_CREATE 会立即留下一个有效的（空）修订号 0 数据库，这里也照此处理。
	if err := db.writeInitialVersion(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func openExisting(dir string, opts Options) (*DB, error) {
	v, err := ReadVersionFile(dir)
	if err != nil {
		return nil, err
	}
	// Take the writer lock (an exclusive flock on flintlock).
	// 获取写者锁（对 flintlock 加排他 flock）。
	lockPath := filepath.Join(dir, "flintlock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := flockExclusive(lock); err != nil {
		lock.Close()
		return nil, fmt.Errorf("glass: %s: DatabaseLockError: database is locked by another writer", dir)
	}
	db := &DB{dir: dir, version: v, baseRev: v.Revision,
		maxChangesets: opts.MaxChangesets, oldestChangeset: v.OldestCS}
	if db.oldestChangeset == 0 {
		db.oldestChangeset = v.Revision
	}
	db.lockFile = lock
	if err := db.openTables(false); err != nil {
		lock.Close()
		return nil, err
	}
	return db, nil
}

func compressMinFor(tableID int) uint32 {
	switch tableID {
	case Postlist, Position:
		return 0
	default:
		return CompressMin
	}
}

func (db *DB) openTables(create bool) error {
	for id := 0; id < NumTables; id++ {
		w, err := NewWriter(db.dir, id, db.version.Roots[id], db.baseRev, create)
		if err != nil {
			db.closeTables()
			return err
		}
		db.writers[id] = w
	}
	return nil
}

func (db *DB) closeTables() {
	for id, w := range db.writers {
		if w != nil {
			w.Close()
			db.writers[id] = nil
		}
	}
}

// Revision returns the revision on disk (the last committed revision).
// Revision 返回磁盘上的修订号（最近一次提交的修订号）。
func (db *DB) Revision() uint32 { return db.version.Revision }

// UUID returns the database UUID.
// UUID 返回数据库的 UUID。
func (db *DB) UUID() [16]byte { return db.version.UUID }

// Bounds returns the collection statistics used for exact weight upper
// bounds: the wdf upper bound and the document length lower bound.
// Bounds 返回用于精确权重上界的集合统计：wdf 上界和文档长度下界。
func (db *DB) Bounds() (wdfUB, docLenLB uint32) {
	return db.version.WdfUB, db.version.DocLenLB
}

func (db *DB) stage() {
	if db.docs == nil {
		db.docs = map[uint32]*stagedDoc{}
		db.deleted = map[uint32]bool{}
		db.spellings = map[string]int64{}
		db.meta = map[string]string{}
	}
}

// AddDocument stages a new document and returns its docid.
// dropEmptyValues mirrors Xapian::Document::add_value: empty values are
// not stored (an empty value removes any existing one).
// AddDocument 暂存一个新文档并返回其 docid。
// dropEmptyValues 对应 Xapian::Document::add_value：空值不会存储
// （空值会移除已有的值）。
func dropEmptyValues(rec *docRecord) {
	for slot, v := range rec.Values {
		if v == "" {
			delete(rec.Values, slot)
		}
	}
}

// cloneRecord returns rec with its own values map, and cloneTerms returns a
// deep copy of terms (including each position list), so that callers may
// reuse or mutate their inputs after staging a document.  libxapian likewise
// copies the document's data when add_document/replace_document stores it.
// cloneRecord 返回拥有独立 values 映射的 rec，cloneTerms 返回词项的
// 深拷贝（包括每个位置列表），因此调用方在暂存文档后可以立即
// 复用或修改其输入。libxapian 在 add_document/replace_document 存储文档时
// 同样会复制文档数据。
func cloneRecord(rec docRecord) docRecord {
	if rec.Values != nil {
		vals := make(map[uint32]string, len(rec.Values))
		for k, v := range rec.Values {
			vals[k] = v
		}
		rec.Values = vals
	}
	return rec
}

func cloneTerms(terms []termPosting) []termPosting {
	if len(terms) == 0 {
		return nil
	}
	out := make([]termPosting, len(terms))
	for i, tp := range terms {
		out[i] = tp
		if len(tp.Pos) > 0 {
			out[i].Pos = append([]uint32(nil), tp.Pos...)
		}
	}
	return out
}

// AddDocument stages a new document and returns its docid.  Like
// GlassWritableDatabase::add_document it rejects terms over
// MAX_SAFE_TERM_LENGTH at this point, leaving nothing staged and consuming
// no docid.  The record and terms (including positions) are copied, so the
// caller's slices and maps can be reused immediately.
// AddDocument 暂存一个新文档并返回其 docid。与
// GlassWritableDatabase::add_document 一样，它会在此处拒绝超过
// MAX_SAFE_TERM_LENGTH 的词项，此时不暂存任何内容，也不消耗
// docid。记录和词项（包括位置）都会被复制，因此
// 调用方的切片和映射可以立即复用。
func (db *DB) AddDocument(rec docRecord, terms []termPosting) (uint32, error) {
	if err := checkTerms(terms); err != nil {
		return 0, err
	}
	db.stage()
	rec = cloneRecord(rec)
	terms = cloneTerms(terms)
	dropEmptyValues(&rec)
	did := db.version.LastDocID + 1
	for db.deleted[did] || db.docs[did] != nil {
		did++
	}
	db.version.LastDocID = did
	rec.DocID = did
	db.docs[did] = &stagedDoc{rec: rec, terms: terms}
	delete(db.deleted, did)
	return did, nil
}

// maxSafeTermLength is libxapian's MAX_SAFE_TERM_LENGTH: longer terms
// cannot be stored (the termlist length byte would overflow).
// maxSafeTermLength 是 libxapian 的 MAX_SAFE_TERM_LENGTH：更长的词项
// 无法存储（词表长度字节会溢出）。
const maxSafeTermLength = 245

// ErrTermTooLong is returned for terms over maxSafeTermLength.
// 词项超过 maxSafeTermLength 时返回 ErrTermTooLong。
var ErrTermTooLong = errors.New("glass: InvalidArgumentError: Term too long (> 245)")

// checkTerms rejects terms libxapian rejects on add/replace.
// checkTerms 拒绝 libxapian 在添加/替换时会拒绝的词项。
func checkTerms(terms []termPosting) error {
	for _, tp := range terms {
		if len(tp.Term) > maxSafeTermLength {
			return fmt.Errorf("%w: %s", ErrTermTooLong, tp.Term)
		}
	}
	return nil
}

// ReplaceDocument stages a replacement of an existing document.  As in
// libxapian, a docid above the high-water mark (or an unused one) makes the
// document be added instead of replaced.
// ReplaceDocument 暂存对已有文档的替换。与
// libxapian 一样，超过高水位标记的 docid（或未使用的 docid）会使
// 该文档被添加而不是替换。
func (db *DB) ReplaceDocument(did uint32, rec docRecord, terms []termPosting) error {
	db.stage()
	if err := checkTerms(terms); err != nil {
		return err
	}
	rec = cloneRecord(rec)
	terms = cloneTerms(terms)
	dropEmptyValues(&rec)
	if did == 0 {
		return fmt.Errorf("glass: InvalidArgumentError: docid 0 is invalid")
	}
	if db.docs[did] == nil && !db.docExists(did) {
		// Unused docid: add (GlassWritableDatabase::replace_document).  A
		// deletion staged earlier in this commit is undone by the replace.
		// 未使用的 docid：添加（GlassWritableDatabase::replace_document）。本次提交中
		// 更早暂存的删除会被此次替换撤销。
		if did > db.version.LastDocID {
			db.version.LastDocID = did
		}
		rec.DocID = did
		db.docs[did] = &stagedDoc{rec: rec, terms: terms}
		delete(db.deleted, did)
		return nil
	}
	rec.DocID = did
	db.docs[did] = &stagedDoc{rec: rec, terms: terms}
	delete(db.deleted, did)
	return nil
}

// DeleteDocument stages a document deletion (a no-op for absent ids).
// DeleteDocument 暂存一次文档删除（对不存在的 id 是空操作）。
func (db *DB) DeleteDocument(did uint32) error {
	db.stage()
	if db.docs[did] != nil || db.docExists(did) {
		db.deleted[did] = true
		delete(db.docs, did)
		return nil
	}
	// GlassWritableDatabase::delete_document throws DocumentNotFound for a
	// docid that does not exist.
	// GlassWritableDatabase::delete_document 对不存在的
	// docid 抛出 DocumentNotFound。
	return fmt.Errorf("glass: DocNotFoundError: Document %d not found", did)
}

// docExists reports whether did exists in the committed state.
// docExists 报告 did 在已提交状态中是否存在。
func (db *DB) docExists(did uint32) bool {
	if did == 0 || did > db.version.LastDocID {
		return false
	}
	_, found, _ := db.writers[Termlist].Get(TermlistKey(did))
	return found
}

// readDoc returns the committed document (data, values, length, terms).
// readDoc 返回已提交的文档（数据、值、长度、词项）。
func (db *DB) readDoc(did uint32) (*stagedDoc, error) {
	if !db.docExists(did) {
		return nil, fmt.Errorf("glass: DocNotFoundError: document %d not found", did)
	}
	sd := &stagedDoc{rec: docRecord{DocID: did, Values: map[uint32]string{}}}
	if tag, found, _ := db.writers[Docdata].Get(DocDataKey(did)); found {
		sd.rec.Data = string(tag)
	}
	tag, found, _ := db.writers[Termlist].Get(TermlistKey(did))
	if found {
		if tl, err := DecodeTermList(tag); err == nil {
			sd.rec.DocLen = tl.DocLen
			for _, e := range tl.Entries {
				sd.terms = append(sd.terms, termPosting{Term: e.Term, Wdf: e.Wdf})
			}
		}
	}
	// Positions.
	// 位置。
	for i := range sd.terms {
		if pos, err := db.positions(did, sd.terms[i].Term); err == nil && len(pos) > 0 {
			sd.terms[i].Pos = pos
		}
	}
	// Values.
	// 值。
	if tag, found, _ := db.writers[Termlist].Get(UsedSlotsKey(did)); found {
		for _, slot := range DecodeUsedSlots(tag) {
			if v, err := db.value(did, slot); err == nil && v != nil {
				sd.rec.Values[slot] = *v
			}
		}
	}
	return sd, nil
}

func (db *DB) positions(did uint32, term string) ([]uint32, error) {
	tag, found, err := db.writers[Position].Get(PositionKey(did, term))
	if err != nil || !found {
		return nil, err
	}
	return DecodePositions(tag)
}

func (db *DB) value(did, slot uint32) (*string, error) {
	c := db.writers[Postlist].Cursor()
	found, err := c.FindGE(ValueChunkKey(slot, did))
	if err != nil {
		return nil, err
	}
	if !found {
		// FindGE already left the cursor on the last key <= the search key
		// (the chunk covering did, or another key the checks below reject).
		// FindGE 已将游标留在最后一个 <= 搜索键的键上
		// （覆盖 did 的块，或其他会被下面检查拒绝的键）。
		if !c.Valid() {
			return nil, nil
		}
	}
	key := c.Key()
	if len(key) < 3 || key[0] != 0 || key[1] != 0xd8 {
		return nil, nil
	}
	r := NewReader(key)
	r.Skip(2)
	if r.Uint() != uint64(slot) {
		return nil, nil
	}
	firstDid := uint32(r.UintPreservingSort())
	tag, err := c.Tag()
	if err != nil {
		return nil, err
	}
	vc, err := DecodeValueChunk(tag, firstDid)
	if err != nil {
		return nil, err
	}
	for _, e := range vc.Entries {
		if e.DocID == did {
			return &e.Value, nil
		}
		if e.DocID > did {
			return nil, nil
		}
	}
	return nil, nil
}

// AddSpelling stages a spelling frequency change; zero removes the word.
// AddSpelling 暂存拼写频率的变化；频率为零会删除该词。
func (db *DB) AddSpelling(word string, freqinc int64) {
	db.stage()
	db.spellings[word] += freqinc
}

// AddSynonym stages add_synonym.
// AddSynonym 暂存 add_synonym。
func (db *DB) AddSynonym(term, synonym string) {
	db.stage()
	db.synOps = append(db.synOps, synOp{'a', term, synonym})
}

// RemoveSynonym stages remove_synonym.
// RemoveSynonym 暂存 remove_synonym。
func (db *DB) RemoveSynonym(term, synonym string) {
	db.stage()
	db.synOps = append(db.synOps, synOp{'r', term, synonym})
}

// ClearSynonyms stages clear_synonyms.
// ClearSynonyms 暂存 clear_synonyms。
func (db *DB) ClearSynonyms(term string) {
	db.stage()
	db.synOps = append(db.synOps, synOp{'c', term, ""})
}

// SetMetadata stages set_metadata ("" deletes the key).
// SetMetadata 暂存 set_metadata（"" 表示删除该键）。
func (db *DB) SetMetadata(key, value string) {
	db.stage()
	db.meta[key] = value
}

// HasChanges reports whether anything is staged.
// HasChanges 报告是否有任何暂存的变更。
func (db *DB) HasChanges() bool {
	return len(db.docs) > 0 || len(db.deleted) > 0 || len(db.spellings) > 0 ||
		len(db.synOps) > 0 || len(db.meta) > 0
}

// ---------- read access over the staged + committed state ----------
// ---------- 对暂存态 + 已提交态的读取访问 ----------

// PostingList returns term's current posting list (including staged changes
// once committed; staged documents are not visible until Commit).
// PostingList 返回 term 当前的倒排表（提交后包含暂存的变更；
// 暂存的文档在 Commit 之前不可见）。
func (db *DB) PostingList(term string) (*PostingList, error) {
	return readPostingListWriter(db.writers[Postlist], term)
}

// Terms lists every term in the postlist table, in order.
// Terms 按顺序列出倒排表中的每个词项。
func (db *DB) Terms() []string {
	var out []string
	w := db.writers[Postlist]
	if _, err := w.FindGE(nil); err != nil {
		return nil
	}
	for {
		key, err := w.Next()
		if err != nil || key == nil {
			return out
		}
		if len(key) == 0 || key[0] == 0 {
			continue
		}
		term, n := readStringPreservingSort(key)
		if n != len(key) {
			continue // continuation chunk of a long posting list（中文：长倒排表的后续块）
		}
		out = append(out, term)
	}
}

// Doc returns a committed document (nil when absent).
// Doc 返回已提交的文档（不存在时返回 nil）。
func (db *DB) Doc(did uint32) *DocInfo {
	sd, err := db.readDoc(did)
	if err != nil {
		return nil
	}
	return &DocInfo{Data: sd.rec.Data, Values: sd.rec.Values, DocLen: sd.rec.DocLen,
		Terms: sd.terms}
}

// DocInfo is a document as read back from the database.
// DocInfo 是从数据库读回的文档。
type DocInfo struct {
	Data   string
	Values map[uint32]string
	DocLen uint32
	Terms  []TermPosting
}

// Positions returns the position list of term in did.
// Positions 返回 did 中文档 term 的位置列表。
func (db *DB) Positions(did uint32, term string) ([]uint32, error) {
	return db.positions(did, term)
}

// Version returns the database's version state (document count, last
// document id, bounds) without reading anything.
// Version 无需读取任何内容即可返回数据库的版本状态（文档数、
// 最后文档 id、界限统计）。
func (db *DB) Version() *Version { return db.version }

// Synonyms returns the synonyms of term.
// Synonyms 返回 term 的同义词。
func (db *DB) Synonyms(term string) []string {
	tag, found, _ := db.writers[Synonym].Get([]byte(term))
	if !found {
		return nil
	}
	return DecodeSynonyms(tag)
}

// SynonymKeys lists every term that has synonyms.
// SynonymKeys 列出所有拥有同义词的词项。
func (db *DB) SynonymKeys() []string {
	var out []string
	w := db.writers[Synonym]
	if _, err := w.FindGE(nil); err != nil {
		return nil
	}
	for {
		key, err := w.Next()
		if err != nil || key == nil {
			return out
		}
		if len(key) > 0 {
			out = append(out, string(key))
		}
	}
}

// SpellingFreq returns a word's spelling frequency.
// SpellingFreq 返回某个词的拼写频率。
func (db *DB) SpellingFreq(word string) uint32 {
	tag, found, _ := db.writers[Spelling].Get([]byte("W" + word))
	if !found {
		return 0
	}
	return uint32(NewReader(tag).UintLast())
}

// Spellings lists the spelling dictionary.
// Spellings 列出拼写词典。
func (db *DB) Spellings() map[string]uint32 {
	out := map[string]uint32{}
	w := db.writers[Spelling]
	if _, err := w.FindGE(nil); err != nil {
		return out
	}
	for {
		key, err := w.Next()
		if err != nil || key == nil {
			return out
		}
		if len(key) > 1 && key[0] == 'W' {
			if tag, err := w.Tag(); err == nil {
				out[string(key[1:])] = uint32(NewReader(tag).UintLast())
			}
		}
	}
}

// Metadata returns a metadata value.
// Metadata 返回一个元数据值。
func (db *DB) Metadata(key string) (string, bool) {
	tag, found, _ := db.writers[Postlist].Get(MetadataKey(key))
	if !found {
		return "", false
	}
	return string(tag), true
}

// ValueStats returns a slot's value statistics.
// ValueStats 返回某个槽位的值统计。
func (db *DB) ValueStats(slot uint32) (ValueStats, bool) {
	tag, found, _ := db.writers[Postlist].Get(ValueStatsKey(slot))
	if !found {
		return ValueStats{}, false
	}
	vs, err := DecodeValueStats(tag)
	return vs, err == nil
}

// DocIDs lists the live document ids in order.
// DocIDs 按顺序列出存活的文档 id。
func (db *DB) DocIDs() []uint32 {
	dl, err := readPostingListWriter(db.writers[Postlist], "")
	if err != nil {
		return nil
	}
	out := make([]uint32, 0, len(dl.Entries))
	for _, e := range dl.Entries {
		out = append(out, e.DocID)
	}
	return out
}

// Stats returns the current database statistics (doccount, lastdocid, total
// length) computed from the document length list.
// Stats 返回从文档长度列表计算出的当前数据库统计（doccount、lastdocid、
// 总长度）。
func (db *DB) Stats() (docCount, lastDocID uint32, totalLen uint64) {
	for _, did := range db.DocIDs() {
		docCount++
		if did > lastDocID {
			lastDocID = did
		}
		sd, err := db.readDoc(did)
		if err == nil {
			totalLen += uint64(sd.rec.DocLen)
		}
	}
	// lastdocid also counts staged additions.
	// lastdocid 也会计入暂存的添加。
	for did := range db.docs {
		if did > lastDocID {
			lastDocID = did
		}
	}
	for did := range db.deleted {
		if did > lastDocID {
			lastDocID = did
		}
	}
	return docCount, lastDocID, totalLen
}

// Cancel discards staged changes (cancel_transaction / ~WritableDatabase).
// Cancel 丢弃暂存变更（cancel_transaction / ~WritableDatabase）。
func (db *DB) Cancel() {
	db.docs, db.deleted, db.spellings, db.synOps, db.meta = nil, nil, nil, nil, nil
}

// Close releases the writer lock; uncommitted changes are discarded.
// Close 释放写者锁；未提交的变更会被丢弃。
func (db *DB) Close() error {
	db.closeTables()
	if db.lockFile != nil {
		flockRelease(db.lockFile)
		db.lockFile.Close()
		db.lockFile = nil
	}
	db.closed = true
	return nil
}

// DocRecord and TermPosting are the public aliases of the staging types used
// by AddDocument / ReplaceDocument.
// DocRecord 和 TermPosting 是 AddDocument / ReplaceDocument 所使用的
// 暂存类型的公开别名。
type DocRecord = docRecord
type TermPosting = termPosting

// SetMaxChangesets sets how many changeset files Commit keeps for
// replication (Xapian's XAPIAN_MAX_CHANGESETS); 0 keeps none.
// SetMaxChangesets 设置 Commit 保留多少个变更集文件用于
// 复制（对应 Xapian 的 XAPIAN_MAX_CHANGESETS）；0 表示不保留。
func (db *DB) SetMaxChangesets(n uint32) { db.maxChangesets = n }

// Changesets returns the revisions of the changeset files retained on disk,
// in ascending order.
// Changesets 按升序返回磁盘上保留的
// 变更集文件的修订号。
func (db *DB) Changesets() []uint32 {
	var out []uint32
	for r := db.oldestChangeset; r < db.baseRev; r++ {
		if _, err := os.Stat(filepath.Join(db.dir, fmt.Sprintf("changes%d", r))); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// AddDoc is a convenience for adding a document made of positional terms.
// AddDoc 是添加由带位置词项构成的文档的便捷函数。
func AddDoc(db *DB, text string, terms ...string) {
	var tps []TermPosting
	for i, term := range terms {
		tps = append(tps, TermPosting{Term: term, Wdf: 1, Pos: []uint32{uint32(i + 1)}})
	}
	_, _ = db.AddDocument(DocRecord{Data: text}, tps)
}
