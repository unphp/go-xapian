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

// ValueSlot identifies a document value slot.  Xapian slots are unsigned
// 32-bit numbers; 0xFFFFFFFF (BadValueSlot) is reserved.
type ValueSlot = uint32

// BadValueSlot is the reserved "no value" slot number.
const BadValueSlot ValueSlot = 0xffffffff

// Document holds indexed content: an opaque data blob plus terms and value
// slots.  Build one with NewDocument, fill it via the Add*/Set* methods, then
// hand it to Database.AddDocument / ReplaceDocument.
//
// Note on Xapian 2.x: every value slot stores an arbitrary string (there is
// no separate numeric/boolean value API any more); encode numbers etc. with
// strconv if you need them for sorting or faceting.
type Document struct {
	h      unsafe.Pointer
	closed bool
}

// NewDocument returns an empty document ready to be filled and indexed.
func NewDocument() (*Document, error) {
	h := C.gx_doc_new()
	if h == nil {
		return nil, lastError()
	}
	doc := &Document{h: h}
	runtime.SetFinalizer(doc, (*Document).Close)
	return doc, nil
}

// Close releases the document handle (no-op if already closed).
func (d *Document) Close() {
	if d == nil || d.closed || d.h == nil {
		return
	}
	d.closed = true
	C.gx_doc_free(d.h)
	d.h = nil
	runtime.SetFinalizer(d, nil)
}

// SetData replaces the document's opaque data blob.  Xapian treats it as an
// uninterpreted byte string (JSON, protobuf, …); UTF-8 text round-trips fine.
func (d *Document) SetData(data string) error {
	if d.closed {
		return ErrClosed
	}
	cs := C.CString(data) // NUL-terminated; length passed separately anyway
	defer C.free(unsafe.Pointer(cs))
	if C.gx_doc_set_data(d.h, cs, C.ulong(len(data))) != 0 {
		return lastError()
	}
	return nil
}

// Data returns the stored data blob (empty string when unset).
func (d *Document) Data() (string, error) {
	if d.closed {
		return "", ErrClosed
	}
	var n C.ulong
	p := C.gx_doc_get_data_copy(d.h, &n)
	if p == nil {
		return "", lastError()
	}
	defer C.gx_mem_free(unsafe.Pointer(p))
	return string(unsafe.Slice((*byte)(unsafe.Pointer(p)), uint(n))), nil
}

// AddTerm indexes term with the given within-document frequency increment
// (default 1 when called via AddTerm).  Terms are normally lower-cased by
// your own convention or by a stemmer-enabled QueryParser setup.
func (d *Document) AddTerm(term string, wdfInc uint32) error {
	if d.closed {
		return ErrClosed
	}
	cs := C.CString(term)
	defer C.free(unsafe.Pointer(cs))
	if C.gx_doc_add_term(d.h, cs, C.uint(wdfInc)) != 0 {
		return lastError()
	}
	return nil
}

// AddBooleanTerm adds a wdf-zero filter term used for boolean queries and
// deletion-by-unique-term (e.g. "Q12345").  Re-adding an existing term is a
// no-op in Xapian.
func (d *Document) AddBooleanTerm(term string) error {
	if d.closed {
		return ErrClosed
	}
	cs := C.CString(term)
	defer C.free(unsafe.Pointer(cs))
	if C.gx_doc_add_boolean_term(d.h, cs) != 0 {
		return lastError()
	}
	return nil
}

// AddValue stores value in slot.  In Xapian 2.x all values are opaque strings;
// pass an empty string to clear the slot (same as RemoveValue).
func (d *Document) AddValue(slot ValueSlot, value string) error {
	if d.closed {
		return ErrClosed
	}
	cs := C.CString(value)
	defer C.free(unsafe.Pointer(cs))
	if C.gx_doc_add_value(d.h, C.uint(slot), cs, C.ulong(len(value))) != 0 {
		return lastError()
	}
	return nil
}

// DocID returns the document id this Document came from (0 when it was built
// locally and never indexed, or came from a non-database source).
func (d *Document) DocID() uint {
	if d.closed {
		return 0
	}
	return uint(C.gx_doc_get_docid(d.h))
}

// ValuesCount returns Xapian::Document::values_count(): the number of value
// slots actually SET in this document (Xapian counts used slots, not the
// highest index — setting only slot 3 yields a count of 1).
func (d *Document) ValuesCount() uint32 {
	if d.closed {
		return 0
	}
	return uint32(C.gx_doc_values_count(d.h))
}

// Value returns the raw bytes stored in slot.  Unset slots yield an empty
// string without error (Xapian 2.x get_value semantics — it does not throw).
func (d *Document) Value(slot ValueSlot) (string, error) {
	if d.closed {
		return "", ErrClosed
	}
	var n C.ulong
	p := C.gx_doc_get_value_copy(d.h, C.uint(slot), &n)
	if p == nil {
		return "", lastError()
	}
	defer C.gx_mem_free(unsafe.Pointer(p))
	return string(unsafe.Slice((*byte)(unsafe.Pointer(p)), uint(n))), nil
}
