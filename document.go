// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/document.cc); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

// ValueSlot identifies a document value slot.  Xapian slots are unsigned
// 32-bit numbers; 0xFFFFFFFF (BadValueSlot) is reserved.
type ValueSlot = uint32

// BadValueSlot is the reserved "no value" slot number.
const BadValueSlot ValueSlot = 0xffffffff

// Document holds indexed content: an opaque data blob plus terms and value
// slots.  Build one with NewDocument, fill it via the Add*/Set* methods, then
// hand it to Database.AddDocument / ReplaceDocument.
//
// In Xapian 2.x every value slot stores an arbitrary string; encode numbers
// with SortableSerialise if you need them for sorting or range queries.
type Document struct {
	docID  uint32
	data   string
	terms  map[string]*docTerm
	values map[ValueSlot]string
	closed bool
	// src is the database of a document opened from one (GlassDocument):
	// data and values are fetched from it on first use.
	src          docSource
	dataFetched  bool
	valuesLoaded bool
}

// docFromSource is new GlassDocument(db, did, value_manager, docdata_table):
// nothing is read until asked for.
func docFromSource(did uint32, src docSource) *Document {
	return &Document{docID: did, terms: make(map[string]*docTerm), values: make(map[ValueSlot]string), src: src}
}

// fetchData is Document::Internal::get_data's one-time fetch.
func (d *Document) fetchData() error {
	if d.src != nil && !d.dataFetched {
		var err error
		d.data, err = d.src.FetchData(d.docID)
		if err != nil {
			return err
		}
		d.dataFetched = true
	}
	return nil
}

// fetchAllValues is Document::Internal::ensure_values_fetched.
func (d *Document) fetchAllValues() error {
	if d.src != nil && !d.valuesLoaded {
		vals, err := d.src.FetchAllValues(d.docID)
		if err != nil {
			return err
		}
		d.values = vals
		d.valuesLoaded = true
	}
	return nil
}

// docTerm accumulates the wdf and (optional) positional postings of one term
// inside a document.
type docTerm struct {
	wdf uint32
	pos []uint32
}

// NewDocument returns an empty document ready to be filled and indexed.
func NewDocument() (*Document, error) {
	return &Document{
		terms:  make(map[string]*docTerm),
		values: make(map[ValueSlot]string),
	}, nil
}

// Close marks the document handle closed (no-op if already closed).
func (d *Document) Close() {
	if d == nil {
		return
	}
	d.closed = true
}

func (d *Document) checkOpen() error {
	if d == nil || d.closed {
		return ErrClosed
	}
	return nil
}

// SetData replaces the document's opaque data blob.  Xapian treats it as an
// uninterpreted byte string (JSON, protobuf, …); UTF-8 text round-trips fine.
func (d *Document) SetData(data string) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	d.data = data
	return nil
}

// Data returns the stored data blob (empty string when unset).
func (d *Document) Data() (string, error) {
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	if err := d.fetchData(); err != nil {
		return "", err
	}
	return d.data, nil
}

// AddTerm indexes term with the given within-document frequency increment
// (default 1 when called via AddTerm).  Terms are normally lower-cased by
// your own convention or by a stemmer-enabled TermGenerator.
func (d *Document) AddTerm(term string, wdfInc uint32) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if term == "" {
		return newError("InvalidArgumentError", "empty term is not allowed")
	}
	t := d.terms[term]
	if t == nil {
		t = &docTerm{}
		d.terms[term] = t
	}
	t.wdf += wdfInc
	return nil
}

// AddBooleanTerm adds a wdf-zero filter term used for boolean queries and
// deletion-by-unique-term (e.g. "Q12345").  Re-adding an existing term is a
// no-op in Xapian.
func (d *Document) AddBooleanTerm(term string) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if term == "" {
		return newError("InvalidArgumentError", "empty term is not allowed")
	}
	if _, ok := d.terms[term]; !ok {
		d.terms[term] = &docTerm{wdf: 0}
	}
	return nil
}

// AddValue stores value in slot.  In Xapian 2.x all values are opaque strings;
// pass an empty string to clear the slot (same as RemoveValue).
func (d *Document) AddValue(slot ValueSlot, value string) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if slot == BadValueSlot {
		return newError("InvalidArgumentError", "invalid value slot %d", slot)
	}
	if value == "" {
		delete(d.values, slot)
	} else {
		d.values[slot] = value
	}
	return nil
}

// DocID returns the document id this Document came from (0 when it was built
// locally and never indexed, or came from a non-database source).
func (d *Document) DocID() uint {
	if d == nil || d.closed {
		return 0
	}
	return uint(d.docID)
}

// ValuesCount returns the number of value slots actually SET in this document
// (setting only slot 3 yields a count of 1).
func (d *Document) ValuesCount() uint32 {
	if d == nil || d.closed {
		return 0
	}
	if d.src != nil {
		// values_count() ensures the values are fetched.
		if err := d.fetchAllValues(); err != nil {
			return 0
		}
	}
	return uint32(len(d.values))
}

// Value returns the raw bytes stored in slot.  Unset slots yield an empty
// string without error (Xapian 2.x get_value semantics).
func (d *Document) Value(slot ValueSlot) (string, error) {
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	if d.src != nil && !d.valuesLoaded {
		if v, ok := d.values[slot]; ok {
			return v, nil
		}
		// get_value(slot): fetch_value(slot) reads that one slot.
		v, err := d.src.FetchValue(d.docID, slot)
		if err != nil {
			return "", err
		}
		if v != "" {
			d.values[slot] = v
		}
		return v, nil
	}
	return d.values[slot], nil
}

// snapshot converts a Document into the storage layer's record and term list.
func (d *Document) snapshot() (*docRecord, []termPosting) {
	if d.src != nil {
		// A document from a database that is being re-added: materialise it.
		_ = d.fetchData()
		_ = d.fetchAllValues()
	}
	values := make(map[ValueSlot]string, len(d.values))
	for k, v := range d.values {
		values[k] = v
	}
	rec := &docRecord{
		DocID:  d.docID,
		Data:   d.data,
		Values: values,
	}
	terms := make([]termPosting, 0, len(d.terms))
	for name, t := range d.terms {
		if t.wdf > 0 {
			rec.DocLen += t.wdf
		}
		terms = append(terms, termPosting{Term: name, Wdf: t.wdf, Pos: append([]uint32(nil), t.pos...)})
	}
	return rec, terms
}

// addPosting adds a positional term occurrence (used by TermGenerator).
// Positions are 0-based; wdfInc is the per-term weight increment.
func (d *Document) addPosting(term string, wdfInc uint32, pos uint32) {
	t := d.terms[term]
	if t == nil {
		t = &docTerm{}
		d.terms[term] = t
	}
	t.wdf += wdfInc
	t.pos = append(t.pos, pos)
}

func docFromRecord(rec *docRecord) *Document {
	d := &Document{
		docID:  rec.DocID,
		data:   rec.Data,
		terms:  make(map[string]*docTerm),
		values: make(map[ValueSlot]string, len(rec.Values)),
	}
	for k, v := range rec.Values {
		d.values[k] = v
	}
	return d
}
