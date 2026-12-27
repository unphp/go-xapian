// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (include/xapian/*.h); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

// spellingEntry is one entry of the spelling dictionary: a word and its
// frequency (the number of times it has been added during indexing).
type spellingEntry struct {
	Word string
	Freq uint32
}

// extraStorage is an optional storage capability implementing the spelling
// dictionary and synonym tables.  diskStorage persists these tables alongside
// the inverted index; remoteStorage forwards them over RPC; multiStorage
// aggregates (read-only) across its shards.
//
// The methods are safe for concurrent use.  Mutating methods return an error
// when the storage itself is not writable; Database-level methods check
// writability first and surface ErrReadOnly.
type extraStorage interface {
	AddSpelling(word string, freqinc uint32) error
	RemoveSpelling(word string, freqdec uint32) (uint32, error)
	SpellingFreq(word string) uint32
	Spellings() []spellingEntry

	AddSynonym(term, synonym string) error
	RemoveSynonym(term, synonym string) error
	ClearSynonyms(term string) error
	Synonyms(term string) []string
	SynonymKeys() []string
}

// Spelling is a public spelling-dictionary entry, sorted by Word ascending.
type Spelling struct {
	Word string
	Freq uint32
}
