// Package xapian is a thin, idiomatic Go binding for the Xapian search
// engine library (https://xapian.org), built with cgo on top of a small
// extern "C" shim (shim.cc) because Xapian exposes no flat C API.
//
// The surface covered here is the everyday core: writable/read databases,
// document indexing, query parsing and ranked result sets.  See README.md
// for build requirements and known Xapian 2.x API changes.
package xapian

/*
#cgo CFLAGS: -I${SRCDIR}
#include "shim.h"
#include <stdlib.h>
*/
import "C"

import (
	"runtime"
	"unsafe"
)

// Version returns the version string of the linked Xapian library, e.g. "2.2.1".
func Version() string { return C.GoString(C.gx_version()) }

// Database is a handle to an open Xapian database (read-only or writable).
//
// Treat each handle as single-goroutine unless you add your own locking.
// Closing is optional — a finalizer releases the handle when it becomes
// unreachable — but explicit Close is recommended for deterministic release.
type Database struct {
	h        unsafe.Pointer // points to a Xapian::Database / WritableDatabase
	writable bool
	closed   bool
}

// Xapian open-mode action codes (mirror of xapian/constants.h).
const (
	dbCreateOrOpen = 0x00 // create if missing, else open  (Xapian default)
	dbCreate       = 0x02 // fail if the database already exists
	dbOpen         = 0x03 // fail if the database does not exist
)

// Open opens an existing database read-only.  It fails if the database does
// not exist yet; initialise one first with OpenWritable or Create.
func Open(path string) (*Database, error) { return openDB(path, dbOpen, false) }

// OpenWritable opens a writable handle, creating the database on disk first
// if it does not exist (Xapian's DB_CREATE_OR_OPEN default behaviour).
func OpenWritable(path string) (*Database, error) {
	return openDB(path, dbCreateOrOpen, true)
}

// Create creates a brand-new database and fails if one already exists there.
func Create(path string) (*Database, error) { return openDB(path, dbCreate, true) }

func openDB(path string, flags uint32, writable bool) (*Database, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var h unsafe.Pointer
	if writable {
		h = C.gx_db_open_writable(cpath, C.uint(flags))
	} else {
		h = C.gx_db_open(cpath, C.uint(flags))
	}
	if h == nil {
		return nil, lastError()
	}
	db := &Database{h: h, writable: writable}
	runtime.SetFinalizer(db, (*Database).Close)
	return db, nil
}

// Close releases the underlying database handle.  Calling it more than once
// is a no-op.  Note that Xapian persists committed changes itself; call
// Commit before handing a writable database to other processes.
func (db *Database) Close() {
	if db == nil || db.closed || db.h == nil {
		return
	}
	db.closed = true
	C.gx_db_free(db.h)
	db.h = nil
	runtime.SetFinalizer(db, nil)
}

// Writable reports whether this handle supports indexing operations.
func (db *Database) Writable() bool { return db.writable && !db.closed }

// DocCount returns the number of documents currently in the database.
func (db *Database) DocCount() (uint, error) {
	if db.closed {
		return 0, ErrClosed
	}
	return uint(C.gx_db_doccount(db.h)), nil
}

// GetDocument fetches a stored document by its id.  Document id 0 is invalid.
func (db *Database) GetDocument(docID uint) (*Document, error) {
	if db.closed {
		return nil, ErrClosed
	}
	h := C.gx_db_get_document(db.h, C.uint(docID))
	if h == nil {
		return nil, lastError()
	}
	doc := &Document{h: h}
	runtime.SetFinalizer(doc, (*Document).Close)
	return doc, nil
}

// Commit flushes buffered changes of a writable database to disk.
func (db *Database) Commit() error {
	if db.closed {
		return ErrClosed
	}
	if !db.writable {
		return ErrReadOnly
	}
	if C.gx_db_commit(db.h) != 0 {
		return lastError()
	}
	return nil
}

// AddDocument indexes doc and returns its newly assigned document id.
func (db *Database) AddDocument(doc *Document) (uint, error) {
	if db.closed {
		return 0, ErrClosed
	}
	if !db.writable {
		return 0, ErrReadOnly
	}
	id := C.gx_db_add_document(db.h, doc.h)
	if id == 0 {
		return 0, lastError()
	}
	return uint(id), nil
}

// ReplaceDocument overwrites the document stored under docID.
func (db *Database) ReplaceDocument(docID uint, doc *Document) error {
	if db.closed {
		return ErrClosed
	}
	if !db.writable {
		return ErrReadOnly
	}
	if C.gx_db_replace_document(db.h, C.uint(docID), doc.h) != 0 {
		return lastError()
	}
	return nil
}

// DeleteDocument removes the document with the given id.  Deleting an
// already-absent id is not an error in Xapian.
func (db *Database) DeleteDocument(docID uint) error {
	if db.closed {
		return ErrClosed
	}
	if !db.writable {
		return ErrReadOnly
	}
	if C.gx_db_delete_document(db.h, C.uint(docID)) != 0 {
		return lastError()
	}
	return nil
}

// DeleteDocumentByTerm removes the single document carrying uniqueTerm as a
// boolean filter term.  Errors if no or more than one such document exists
// (Xapian semantics).
func (db *Database) DeleteDocumentByTerm(uniqueTerm string) error {
	if db.closed {
		return ErrClosed
	}
	if !db.writable {
		return ErrReadOnly
	}
	cs := C.CString(uniqueTerm)
	defer C.free(unsafe.Pointer(cs))
	if C.gx_db_delete_document_term(db.h, cs) != 0 {
		return lastError()
	}
	return nil
}

// ReplaceDocumentByTerm indexes doc under uniqueTerm: if a document already
// carries that term it is replaced (keeping its docid), otherwise a new
// document is added — an upsert keyed by the term.  Returns the docid in use.
func (db *Database) ReplaceDocumentByTerm(uniqueTerm string, doc *Document) (uint, error) {
	if db.closed {
		return 0, ErrClosed
	}
	if !db.writable {
		return 0, ErrReadOnly
	}
	cs := C.CString(uniqueTerm)
	defer C.free(unsafe.Pointer(cs))
	id := C.gx_db_replace_document_term(db.h, cs, doc.h)
	if id == 0 {
		return 0, lastError()
	}
	return uint(id), nil
}
