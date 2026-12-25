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

// Stem wraps Xapian::Stem — a language stemmer used at index time (via
// TermGenerator) or query time.  Common languages: "english", "zh", …
type Stem struct {
	h      unsafe.Pointer
	closed bool
}

// NewStem creates a stemmer for the given language ("english" etc.).
func NewStem(language string) (*Stem, error) {
	clang := C.CString(language)
	defer C.free(unsafe.Pointer(clang))
	h := C.gx_stem_new(clang)
	if h == nil {
		return nil, lastError()
	}
	s := &Stem{h: h}
	runtime.SetFinalizer(s, (*Stem).Close)
	return s, nil
}

// Close releases the stemmer handle (no-op if already closed).
func (s *Stem) Close() {
	if s == nil || s.closed || s.h == nil {
		return
	}
	s.closed = true
	C.gx_stem_free(s.h)
	s.h = nil
	runtime.SetFinalizer(s, nil)
}

// TermGenerator wraps Xapian::TermGenerator: tokenizes text (honouring an
// optional Stem and case folding) and adds the resulting terms — optionally
// with a term prefix — into a bound Document.  This is the index-time
// counterpart of QueryParser's field prefixes.
type TermGenerator struct {
	h      unsafe.Pointer
	closed bool
}

// NewTermGenerator returns an unconfigured generator; call SetDocument (and
// optionally SetStemmer) before IndexText*.
func NewTermGenerator() (*TermGenerator, error) {
	h := C.gx_tg_new()
	if h == nil {
		return nil, lastError()
	}
	tg := &TermGenerator{h: h}
	runtime.SetFinalizer(tg, (*TermGenerator).Close)
	return tg, nil
}

// Close releases the generator handle (no-op if already closed).
func (tg *TermGenerator) Close() {
	if tg == nil || tg.closed || tg.h == nil {
		return
	}
	tg.closed = true
	C.gx_tg_free(tg.h)
	tg.h = nil
	runtime.SetFinalizer(tg, nil)
}

// SetStemmer binds a stemmer used for subsequent IndexText* calls.
func (tg *TermGenerator) SetStemmer(s *Stem) error {
	if tg.closed {
		return ErrClosed
	}
	if C.gx_tg_set_stemmer(tg.h, s.h) != 0 {
		return lastError()
	}
	return nil
}

// SetDocument binds the destination document for indexed terms.
func (tg *TermGenerator) SetDocument(d *Document) error {
	if tg.closed {
		return ErrClosed
	}
	if d == nil || d.h == nil {
		return errors.New("xapian: nil document")
	}
	if C.gx_tg_set_document(tg.h, d.h) != 0 {
		return lastError()
	}
	return nil
}

// IndexText tokenizes text and adds its terms (no prefix).  wdfInc is the
// per-term weight increment; pass 1 for normal content.
func (tg *TermGenerator) IndexText(text string, wdfInc uint32) error {
	return tg.index(text, wdfInc, "", false)
}

// IndexTextWithPrefix adds terms prefixed with prefix (mirrors Xapian field
// prefixes used together with QueryParser.AddPrefix on the query side).
func (tg *TermGenerator) IndexTextWithPrefix(text string, wdfInc uint32, prefix string) error {
	return tg.index(text, wdfInc, prefix, true)
}

func (tg *TermGenerator) index(text string, wdfInc uint32, prefix string, hasPrefix bool) error {
	if tg.closed {
		return ErrClosed
	}
	ctext := C.CString(text)
	defer C.free(unsafe.Pointer(ctext))
	var cprefix *C.char
	if hasPrefix {
		cprefix = C.CString(prefix)
		defer C.free(unsafe.Pointer(cprefix))
	}
	if C.gx_tg_index_text(tg.h, ctext, C.ulong(len(text)), C.uint(wdfInc), cprefix) != 0 {
		return lastError()
	}
	return nil
}



// SortableSerialise encodes a float64 into Xapian's sortable byte string,
// suitable for Document.AddValue when the slot is used for range/sort queries
// (Enquire.SetSortByValue).  The returned slice owns its bytes.
func SortableSerialise(value float64) ([]byte, error) {
	var n C.ulong
	p := C.gx_sortable_serialise_copy(C.double(value), &n)
	if p == nil {
		return nil, lastError()
	}
	defer C.gx_mem_free(unsafe.Pointer(p))
	out := make([]byte, uint(n))
	copy(out, unsafe.Slice((*byte)(unsafe.Pointer(p)), uint(n)))
	return out, nil
}

// SortableUnserialise decodes bytes produced by SortableSerialise.  Invalid
// input yields 0 (the shim catches conversion failures).
func SortableUnserialise(data []byte) float64 {
	var p *C.char
	if len(data) > 0 {
		p = (*C.char)(unsafe.Pointer(unsafe.SliceData(data)))
	}
	return float64(C.gx_sortable_unserialise(p, C.ulong(len(data))))
}
