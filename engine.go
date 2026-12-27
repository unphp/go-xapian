// Package xapian is a pure-Go, cgo-free reimplementation of the core Xapian
// search engine API (https://xapian.org).
//
// It is a drop-in replacement for the cgo binding: the exported API mirrors
// Xapian 2.2.1 semantics (Database, Document, QueryParser, Query, Enquire,
// MSet, TermGenerator, Stem, sortable value codecs) while storing indexes in
// its own self-contained format with no dependency on libxapian or C++.
// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (include/xapian/database.h (backend interface)); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import "errors"

// posting is one entry in a term's inverted list.  Pos is non-empty only for
// positional postings (produced by TermGenerator); boolean terms have Wdf=0.
type posting struct {
	DocID uint32
	Wdf   uint32
	Pos   []uint32
}

// termPosting is the in-memory form used while building a document.
type termPosting struct {
	Term string
	Wdf  uint32
	Pos  []uint32
}

// termInfo is a term's entry in the on-disk term dictionary.
type termInfo struct {
	Offset   uint64 // byte offset of the postings list in the postings file
	Length   uint32 // byte length of the postings list
	DocFreq  uint32 // number of documents carrying the term
	TotalWdf uint64 // sum of wdf over the postings list
}

// docRecord is a stored document (data blob, value slots, and term length sum).
type docRecord struct {
	DocID  uint32
	Data   string
	Values map[ValueSlot]string
	DocLen uint32 // sum of wdf of all non-boolean terms
}

// docLocation points to a document record inside a base segment's docs file.
type docLocation struct {
	Offset uint32
	Length uint32
}

// docLenProvider is an optional storage capability that returns a document's
// length without decoding the whole document record.
type docLenProvider interface {
	DocLen(docID uint32) uint32
}

// reopener is an optional storage capability of read-only handles: reload
// after the on-disk database changed (Xapian::Database::reopen).
type reopener interface {
	Reopen() (bool, error)
}

// postingIter iterates a term's postings in ascending docid order without
// materialising the whole list.  Callers must Close it.
type postingIter interface {
	// Next returns the following posting; ok is false at the end.
	Next() (posting, bool, error)
	// SkipTo returns the first posting with DocID >= did; ok is false if
	// none.  did may be below the current position.
	SkipTo(did uint32) (posting, bool, error)
	// Len is the number of postings in the list.
	Len() int
	Close()
}

// postingsIteratorProvider is an optional storage capability returning
// lazy iterators for a group of terms in one go (storages that serialise
// readers with a non-reentrant lock open the whole group under one lock).
// A nil result (with nil error) means the storage cannot iterate these
// terms lazily and the caller must use Postings.  The caller must Close
// every returned iterator.
type postingsIteratorProvider interface {
	PostingsIterators(terms []string, withPos bool) ([]postingIter, error)
}

// postingsNoPosProvider is an optional storage capability that returns a
// term's postings without positions.  Non-positional queries use it to skip
// the per-document position lookups that Postings performs on some backends.
type postingsNoPosProvider interface {
	PostingsNoPos(term string) ([]posting, error)
}

// docLenTableProvider is an optional storage capability that returns every
// document length at once (indexed by docID-1; 0 for absent documents), so a
// query evaluation takes the handle lock once instead of once per posting.
type docLenTableProvider interface {
	DocLenTable() []uint32
}

// statsProvider is an optional storage capability exposing collection
// bounds used for exact BM25 upper bounds (Xapian::Database::
// get_wdf_upper_bound / get_doclength_lower_bound).  Zero means unknown.
type statsProvider interface {
	WdfUpperBound() uint32
	DocLengthLowerBound() uint32
}

// docTermsProvider is an optional storage capability that returns a document's
// term list (with wdf) without scanning the whole term dictionary.
type docTermsProvider interface {
	DocTerms(docID uint32) ([]termPosting, error)
}

// termsPrefixProvider is an optional storage capability that enumerates the
// terms starting with prefix, in ascending order, without scanning the whole
// dictionary (Xapian::Database::allterms_begin(prefix)).  Storages without it
// fall back to filtering AllTerms().
type termsPrefixProvider interface {
	TermsWithPrefix(prefix string) []string
}

// slotValueReader is an optional storage capability that returns one stored
// value slot of a document ("" when absent) without materialising the whole
// document (Xapian::Database::get_document(did).get_value(slot) via the
// value stream).  Storages without it fall back to GetDoc.
type slotValueReader interface {
	ValueAt(docID, slot uint32) (string, error)
}

// errDocTermsUnavailable signals that a storage implementation has no
// per-document term list (for example a database generated by an older
// version); callers fall back to scanning all terms.
var errDocTermsUnavailable = errors.New("xapian: document term list unavailable")

// storage is the merged view of an immutable base segment plus a delta log.
// All methods are safe for concurrent use by multiple readers; a writable
// handle holds an exclusive process-level lock and serialises its own writes.
type storage interface {
	DocCount() uint32
	NextDocID() uint32
	TotalDocLen() uint64
	AvgDocLen() float64

	TermInfo(term string) (termInfo, bool)
	AllTerms() []string
	Postings(term string) ([]posting, error)
	GetDoc(docID uint32) (*docRecord, error)

	// Writable API.  Changes made by Add/Replace/Delete are immediately
	// visible to reads through the same handle; Commit persists them.
	Add(doc *docRecord, terms []termPosting) (uint32, error)
	Replace(docID uint32, doc *docRecord, terms []termPosting) error
	Delete(docID uint32) error
	Commit() error
	Close() error
}
