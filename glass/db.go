// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_database.cc, glass_version.cc.
// glass database open/commit, version file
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
type DB struct {
	dir     string
	version *Version
	writers [NumTables]*Writer

	// Staged document changes keyed by docid.
	docs      map[uint32]*stagedDoc
	deleted   map[uint32]bool
	spellings map[string]int64
	synOps    []synOp
	meta      map[string]string
	staged    bool
	// open state
	closed bool
	// baseRev is the revision the writers were opened against.
	baseRev uint32
	// lockFile holds the writer lock (flintlock) for an existing database.
	lockFile *os.File
	// changes collects the blocks written by the commit in progress so a
	// changeset can be written for replication; nil unless MaxChangesets > 0.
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
	kind      byte // 'a' add, 'r' remove, 'c' clear
	term, syn string
}

// ErrClosed is returned by operations on a committed-and-closed DB.
var ErrClosed = errors.New("glass: database is closed")

// Options controls OpenWritable.
type Options struct {
	// Create creates the database if it does not exist (DB_CREATE_OR_OPEN).
	Create bool
	// BlockSize is the B-tree block size (2048..65536, power of two);
	// 0 selects glass's default of 8192.
	BlockSize int
	// MaxChangesets is the number of changeset files to retain for
	// replication (Xapian's XAPIAN_MAX_CHANGESETS).  0 (the default) keeps
	// none, so replicas always need a full copy.
	MaxChangesets uint32
}

// OpenWritable opens the glass database in dir for writing, taking the
// writer lock (flintlock) like libxapian does.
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
func (db *DB) Revision() uint32 { return db.version.Revision }

// UUID returns the database UUID.
func (db *DB) UUID() [16]byte { return db.version.UUID }

// Bounds returns the collection statistics used for exact weight upper
// bounds: the wdf upper bound and the document length lower bound.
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
const maxSafeTermLength = 245

// ErrTermTooLong is returned for terms over maxSafeTermLength.
var ErrTermTooLong = errors.New("glass: InvalidArgumentError: Term too long (> 245)")

// checkTerms rejects terms libxapian rejects on add/replace.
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
func (db *DB) DeleteDocument(did uint32) error {
	db.stage()
	if db.docs[did] != nil || db.docExists(did) {
		db.deleted[did] = true
		delete(db.docs, did)
		return nil
	}
	// GlassWritableDatabase::delete_document throws DocumentNotFound for a
	// docid that does not exist.
	return fmt.Errorf("glass: DocNotFoundError: Document %d not found", did)
}

// docExists reports whether did exists in the committed state.
func (db *DB) docExists(did uint32) bool {
	if did == 0 || did > db.version.LastDocID {
		return false
	}
	_, found, _ := db.writers[Termlist].Get(TermlistKey(did))
	return found
}

// readDoc returns the committed document (data, values, length, terms).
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
	for i := range sd.terms {
		if pos, err := db.positions(did, sd.terms[i].Term); err == nil && len(pos) > 0 {
			sd.terms[i].Pos = pos
		}
	}
	// Values.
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
func (db *DB) AddSpelling(word string, freqinc int64) {
	db.stage()
	db.spellings[word] += freqinc
}

// AddSynonym stages add_synonym.
func (db *DB) AddSynonym(term, synonym string) {
	db.stage()
	db.synOps = append(db.synOps, synOp{'a', term, synonym})
}

// RemoveSynonym stages remove_synonym.
func (db *DB) RemoveSynonym(term, synonym string) {
	db.stage()
	db.synOps = append(db.synOps, synOp{'r', term, synonym})
}

// ClearSynonyms stages clear_synonyms.
func (db *DB) ClearSynonyms(term string) {
	db.stage()
	db.synOps = append(db.synOps, synOp{'c', term, ""})
}

// SetMetadata stages set_metadata ("" deletes the key).
func (db *DB) SetMetadata(key, value string) {
	db.stage()
	db.meta[key] = value
}

// HasChanges reports whether anything is staged.
func (db *DB) HasChanges() bool {
	return len(db.docs) > 0 || len(db.deleted) > 0 || len(db.spellings) > 0 ||
		len(db.synOps) > 0 || len(db.meta) > 0
}

// ---------- read access over the staged + committed state ----------

// PostingList returns term's current posting list (including staged changes
// once committed; staged documents are not visible until Commit).
func (db *DB) PostingList(term string) (*PostingList, error) {
	return readPostingListWriter(db.writers[Postlist], term)
}

// Terms lists every term in the postlist table, in order.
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
			continue // continuation chunk of a long posting list
		}
		out = append(out, term)
	}
}

// Doc returns a committed document (nil when absent).
func (db *DB) Doc(did uint32) *DocInfo {
	sd, err := db.readDoc(did)
	if err != nil {
		return nil
	}
	return &DocInfo{Data: sd.rec.Data, Values: sd.rec.Values, DocLen: sd.rec.DocLen,
		Terms: sd.terms}
}

// DocInfo is a document as read back from the database.
type DocInfo struct {
	Data   string
	Values map[uint32]string
	DocLen uint32
	Terms  []TermPosting
}

// Positions returns the position list of term in did.
func (db *DB) Positions(did uint32, term string) ([]uint32, error) {
	return db.positions(did, term)
}

// Version returns the database's version state (document count, last
// document id, bounds) without reading anything.
func (db *DB) Version() *Version { return db.version }

// Synonyms returns the synonyms of term.
func (db *DB) Synonyms(term string) []string {
	tag, found, _ := db.writers[Synonym].Get([]byte(term))
	if !found {
		return nil
	}
	return DecodeSynonyms(tag)
}

// SynonymKeys lists every term that has synonyms.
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
func (db *DB) SpellingFreq(word string) uint32 {
	tag, found, _ := db.writers[Spelling].Get([]byte("W" + word))
	if !found {
		return 0
	}
	return uint32(NewReader(tag).UintLast())
}

// Spellings lists the spelling dictionary.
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
func (db *DB) Metadata(key string) (string, bool) {
	tag, found, _ := db.writers[Postlist].Get(MetadataKey(key))
	if !found {
		return "", false
	}
	return string(tag), true
}

// ValueStats returns a slot's value statistics.
func (db *DB) ValueStats(slot uint32) (ValueStats, bool) {
	tag, found, _ := db.writers[Postlist].Get(ValueStatsKey(slot))
	if !found {
		return ValueStats{}, false
	}
	vs, err := DecodeValueStats(tag)
	return vs, err == nil
}

// DocIDs lists the live document ids in order.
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
func (db *DB) Cancel() {
	db.docs, db.deleted, db.spellings, db.synOps, db.meta = nil, nil, nil, nil, nil
}

// Close releases the writer lock; uncommitted changes are discarded.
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
type DocRecord = docRecord
type TermPosting = termPosting

// SetMaxChangesets sets how many changeset files Commit keeps for
// replication (Xapian's XAPIAN_MAX_CHANGESETS); 0 keeps none.
func (db *DB) SetMaxChangesets(n uint32) { db.maxChangesets = n }

// Changesets returns the revisions of the changeset files retained on disk,
// in ascending order.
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
func AddDoc(db *DB, text string, terms ...string) {
	var tps []TermPosting
	for i, term := range terms {
		tps = append(tps, TermPosting{Term: term, Wdf: 1, Pos: []uint32{uint32(i + 1)}})
	}
	_, _ = db.AddDocument(DocRecord{Data: text}, tps)
}
