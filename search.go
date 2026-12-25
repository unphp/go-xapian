package xapian

/*
#cgo CFLAGS: -I${SRCDIR}
#include "shim.h"
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"runtime"
	"unsafe"
)

// Enquire runs queries against a database and produces ranked result sets.
type Enquire struct {
	h      unsafe.Pointer
	closed bool
}

// NewEnquire creates an enquirer bound to db (writable or read-only).
func NewEnquire(db *Database) (*Enquire, error) {
	if db.closed {
		return nil, ErrClosed
	}
	h := C.gx_enq_new(db.h)
	if h == nil {
		return nil, lastError()
	}
	enq := &Enquire{h: h}
	runtime.SetFinalizer(enq, (*Enquire).Close)
	return enq, nil
}

// Close releases the enquirer handle (no-op if already closed).
func (e *Enquire) Close() {
	if e == nil || e.closed || e.h == nil {
		return
	}
	e.closed = true
	C.gx_enq_free(e.h)
	e.h = nil
	runtime.SetFinalizer(e, nil)
}

// SetQuery sets the query for subsequent GetMSet calls.
func (e *Enquire) SetQuery(q *Query) error {
	if e.closed {
		return ErrClosed
	}
	if C.gx_enq_set_query(e.h, q.h) != 0 {
		return lastError()
	}
	return nil
}

// SetSortByValue replaces relevance ranking with value-slot ordering.
// reverse=true gives descending order (largest serialised value first).
// Values should be sortable_serialise-encoded (see SortableSerialise).
func (e *Enquire) SetSortByValue(slot ValueSlot, reverse bool) error {
	if e.closed {
		return ErrClosed
	}
	r := C.int(0)
	if reverse {
		r = 1
	}
	if C.gx_enq_set_sort_by_value(e.h, C.uint(slot), r) != 0 {
		return lastError()
	}
	return nil
}

// GetMSet executes the current query and returns up to maxItems results
// starting at position first (0-based), ranked by relevance.  Pass checkAtLeast
// semantics later; this binding exposes the simple two-argument form.
func (e *Enquire) GetMSet(first, maxItems uint) (*MSet, error) {
	if e.closed {
		return nil, ErrClosed
	}
	h := C.gx_enq_get_mset(e.h, C.uint(first), C.uint(maxItems))
	if h == nil {
		return nil, lastError()
	}
	ms := &MSet{h: h}
	runtime.SetFinalizer(ms, (*MSet).Close)
	return ms, nil
}

// Result is one ranked hit in an MSet.
type Result struct {
	DocID  uint    // document id within the database
	Weight float64 // relevance weight (higher = better match under BM25-ish weighting)
}

// ErrIndexOutOfRange is returned when accessing a result slot beyond Len().
var ErrIndexOutOfRange = errors.New("xapian: result index out of range")

// MSet is an immutable ranked set of results produced by Enquire.GetMSet.
type MSet struct {
	h      unsafe.Pointer
	size   uint
	closed bool
}

// Close releases the MSet handle (no-op if already closed).  Document copies
// obtained from it remain valid independently afterwards.
func (m *MSet) Close() {
	if m == nil || m.closed || m.h == nil {
		return
	}
	m.closed = true
	C.gx_mset_free(m.h)
	m.h = nil
	runtime.SetFinalizer(m, nil)
}

// Len returns the number of results in the set.
func (m *MSet) Len() int {
	if m.closed {
		return 0
	}
	if m.size == 0 && m.h != nil {
		m.size = uint(C.gx_mset_size(m.h))
	}
	return int(m.size)
}

// GetMatchesEstimated returns Xapian::MSet::get_matches_estimated() — the
// estimated total number of documents matching the query, which can exceed
// Len() (the number of items actually fetched in this MSet).
func (m *MSet) GetMatchesEstimated() uint {
	if m.closed {
		return 0
	}
	return uint(C.gx_mset_get_matches_estimated(m.h))
}

// Item returns the lightweight summary (id + weight) of result i.
func (m *MSet) Item(i int) (Result, error) {
	if m.closed {
		return Result{}, ErrClosed
	}
	if i < 0 || i >= m.Len() {
		return Result{}, ErrIndexOutOfRange
	}
	docID := uint(C.gx_mset_docid(m.h, C.uint(i)))
	if docID == 0 { // a real document id is never 0
		return Result{}, lastError()
	}
	w := C.gx_mset_weight(m.h, C.uint(i))
	return Result{DocID: docID, Weight: float64(w)}, nil
}

// Document returns a full independent copy of the document behind result i,
// including its data blob and value slots.  The caller owns it (Close or GC).
func (m *MSet) Document(i int) (*Document, error) {
	if m.closed {
		return nil, ErrClosed
	}
	if i < 0 || i >= m.Len() {
		return nil, ErrIndexOutOfRange
	}
	h := C.gx_mset_document_copy(m.h, C.uint(i))
	if h == nil {
		return nil, lastError()
	}
	doc := &Document{h: h}
	runtime.SetFinalizer(doc, (*Document).Close)
	return doc, nil
}
