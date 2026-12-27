// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/database.cc, api/document.cc); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"os"
	"path/filepath"
	"sync"

	"github.com/unphp/go-xapian/glass"
)

// Version returns a version string identifying the compatible Xapian API level
// and the pure-Go engine.
func Version() string { return "2.2.1-purego" }

// Database is a handle to an open database (read-only or writable).
//
// Reads are safe across goroutines.  A writable handle holds an exclusive
// process-level lock; treat writes as single-goroutine unless you add locking.
// Closing is optional for read-only handles (GC reclaims them), but explicit
// Close is recommended for deterministic release of the writer lock.
type Database struct {
	st       storage
	writable bool
	// glass marks a read-only libxapian glass database (OpenGlass).
	glass bool

	mu     sync.RWMutex
	closed bool
}

// Open-mode constants dbCreateOrOpen / dbCreate / dbOpen are defined in storage.go.

// Open opens an existing database read-only.  It fails if the database does
// not exist yet; initialise one first with OpenWritable or Create.
func Open(path string) (*Database, error) { return openDB(path, dbOpen, false) }

// CreateGlass creates a brand-new libxapian glass database at path and
// opens it for writing.  The result is readable by libxapian (and by
// OpenGlass); only one writer may hold the database at a time.  The database
// is written in glass format from the start, so nothing needs migrating.
func CreateGlass(path string) (*Database, error) {
	st, err := openGlassWritableStorage(path, true)
	if err != nil {
		return nil, err
	}
	return &Database{st: st, writable: true, glass: true}, nil
}

// OpenWritableGlass opens an existing glass database for writing (creating
// it when it does not exist), storing documents in libxapian's format.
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
func (db *Database) Glass() bool { return db != nil && db.glass }

// UUID returns the database's UUID (glass databases only; "" otherwise).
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
func OpenWritable(path string) (*Database, error) {
	return openDB(path, dbCreateOrOpen, true)
}

// Create creates a brand-new database and fails if one already exists there.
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
	borrowed := make([]bool, len(otherShards)) // other Database keeps ownership
	shards = append(shards, otherShards...)
	owned = append(owned, borrowed...)
	db.st = newMultiStorageOwned(shards, owned)
	return nil
}

// TermFrequency returns the number of documents containing term
// (Xapian::Database::get_termfreq).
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
func (db *Database) TermExists(term string) bool {
	if err := db.check(); err != nil {
		return false
	}
	_, ok := db.st.TermInfo(term)
	return ok
}

// AllTerms returns every indexed term in ascending order
// (Xapian::Database::allterms_begin/end).
func (db *Database) AllTerms() []string {
	if err := db.check(); err != nil {
		return nil
	}
	return db.st.AllTerms()
}

// PostingEntry is one document of a posting list: its id and within-document
// frequency.
type PostingEntry struct {
	DocID uint
	Wdf   uint32
}

// PostList returns the documents containing term in ascending docid order
// (Xapian::Database::postlist_begin/end).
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
type positionLister interface {
	Positions(docID uint32, term string) ([]uint32, error)
}

// PositionList returns the positions of term in docID, ascending
// (Xapian::Database::positionlist_begin/end).  Documents indexed without
// positional information yield an empty list.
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
func (db *Database) Writable() bool {
	if db == nil {
		return false
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	return db.writable && !db.closed
}

// DocCount returns the number of documents currently in the database.
func (db *Database) DocCount() (uint, error) {
	if err := db.check(); err != nil {
		return 0, err
	}
	return uint(db.st.DocCount()), nil
}

// GetDocument fetches a stored document by its id.  Document id 0 is invalid.
func (db *Database) GetDocument(docID uint) (*Document, error) {
	if err := db.check(); err != nil {
		return nil, err
	}
	if docID == 0 {
		return nil, newError("InvalidArgumentError", "document id 0 is invalid")
	}
	rec, err := db.st.GetDoc(uint32(docID))
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, newError("DocNotFoundError", "Document id %d not found", docID)
	}
	return docFromRecord(rec), nil
}

// Commit flushes buffered changes of a writable database to disk.
func (db *Database) Commit() error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	return db.st.Commit()
}

// AddDocument indexes doc and returns its newly assigned document id.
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
func (db *Database) DeleteDocument(docID uint) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	return db.st.Delete(uint32(docID))
}

// findByTerm returns the single docid carrying term, or an error matching
// Xapian's delete_document(term) / replace_document(term) semantics.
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
