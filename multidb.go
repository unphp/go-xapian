// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/database.cc (multi-database).
// multi-database sharding
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"sort"
	"strings"
)

// multiStorage presents multiple storage shards as one read-only database,
// mirroring Xapian's Database::add_database() multi-database behaviour.
//
// Docids are mapped by adding a per-shard offset: shard i's local docid is
// shifted by the sum of the maximum docids of all preceding shards.  This
// matches Xapian's convention (and preserves gaps left by deleted documents).
type multiStorage struct {
	shards []storage
	owned  []bool // owned[i] means Close() should close shards[i]
	bases  []uint32
	maxDoc uint32 // maximum global docid in any shard
	closed bool
}

func newMultiStorage(shards ...storage) *multiStorage {
	owned := make([]bool, len(shards))
	for i := range owned {
		owned[i] = true
	}
	return newMultiStorageOwned(shards, owned)
}

func newMultiStorageOwned(shards []storage, owned []bool) *multiStorage {
	m := &multiStorage{}
	base := uint32(0)
	for i, sh := range shards {
		if sh == nil {
			continue
		}
		m.shards = append(m.shards, sh)
		m.bases = append(m.bases, base)
		o := false
		if i < len(owned) {
			o = owned[i]
		}
		m.owned = append(m.owned, o)
		last := uint32(0)
		if n := sh.NextDocID(); n > 0 {
			last = n - 1
		}
		if base+last > m.maxDoc {
			m.maxDoc = base + last
		}
		base += last
	}
	return m
}

// shardsInfo returns the storage shards behind db (flattening an existing
// multi-database) together with ownership flags.  Shards already owned by db
// stay owned; anything added from another Database is borrowed.
func (db *Database) shardsInfo() ([]storage, []bool) {
	if db == nil || db.st == nil {
		return nil, nil
	}
	if m, ok := db.st.(*multiStorage); ok {
		return append([]storage(nil), m.shards...), append([]bool(nil), m.owned...)
	}
	return []storage{db.st}, []bool{true}
}

func (m *multiStorage) DocCount() uint32 {
	var n uint32
	for _, sh := range m.shards {
		n += sh.DocCount()
	}
	return n
}

func (m *multiStorage) NextDocID() uint32 { return m.maxDoc + 1 }

func (m *multiStorage) TotalDocLen() uint64 {
	var n uint64
	for _, sh := range m.shards {
		n += sh.TotalDocLen()
	}
	return n
}

func (m *multiStorage) AvgDocLen() float64 {
	n := m.DocCount()
	if n == 0 {
		return 0
	}
	return float64(m.TotalDocLen()) / float64(n)
}

func (m *multiStorage) TermInfo(term string) (termInfo, bool) {
	var ti termInfo
	found := false
	for _, sh := range m.shards {
		t, ok := sh.TermInfo(term)
		if !ok {
			continue
		}
		found = true
		ti.DocFreq += t.DocFreq
		ti.TotalWdf += t.TotalWdf
	}
	return ti, found
}

func (m *multiStorage) AllTerms() []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		for _, t := range sh.AllTerms() {
			set[t] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// TermsWithPrefix unions the prefixed terms of every shard (each shard's
// prefix provider is used when available) in ascending order.
func (m *multiStorage) TermsWithPrefix(prefix string) []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		var ts []string
		if tp, ok := sh.(termsPrefixProvider); ok {
			ts = tp.TermsWithPrefix(prefix)
		} else {
			for _, t := range sh.AllTerms() {
				if strings.HasPrefix(t, prefix) {
					ts = append(ts, t)
				}
			}
		}
		for _, t := range ts {
			set[t] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func (m *multiStorage) PostingsNoPos(term string) ([]posting, error) {
	var out []posting
	for i, sh := range m.shards {
		var pl []posting
		var err error
		if np, ok := sh.(postingsNoPosProvider); ok {
			pl, err = np.PostingsNoPos(term)
		} else {
			pl, err = sh.Postings(term)
		}
		if err != nil {
			return nil, err
		}
		base := m.bases[i]
		for _, p := range pl {
			out = append(out, posting{DocID: p.DocID + base, Wdf: p.Wdf})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DocID < out[j].DocID })
	return out, nil
}

// WdfUpperBound / DocLengthLowerBound combine the shards' bounds.
// DocLenTable concatenates the shards' tables with the shard offsets.
func (m *multiStorage) DocLenTable() []uint32 {
	var out []uint32
	for i, sh := range m.shards {
		tp, ok := sh.(docLenTableProvider)
		if !ok {
			return nil
		}
		t := tp.DocLenTable()
		if t == nil {
			return nil
		}
		base := m.bases[i]
		for len(out) < int(base)+len(t) {
			out = append(out, 0)
		}
		copy(out[base:], t)
	}
	return out
}

func (m *multiStorage) WdfUpperBound() uint32 {
	var ub uint32
	for _, sh := range m.shards {
		if sp, ok := sh.(statsProvider); ok {
			if v := sp.WdfUpperBound(); v > ub {
				ub = v
			}
		} else {
			return 0
		}
	}
	return ub
}

func (m *multiStorage) DocLengthLowerBound() uint32 {
	if len(m.shards) == 0 {
		return 0
	}
	lb := uint32(0)
	first := true
	for _, sh := range m.shards {
		sp, ok := sh.(statsProvider)
		if !ok {
			return 0
		}
		v := sp.DocLengthLowerBound()
		if v == 0 {
			return 0
		}
		if first || v < lb {
			lb, first = v, false
		}
	}
	return lb
}

func (m *multiStorage) Postings(term string) ([]posting, error) {
	var out []posting
	for i, sh := range m.shards {
		pl, err := sh.Postings(term)
		if err != nil {
			return nil, err
		}
		base := m.bases[i]
		for _, p := range pl {
			p.DocID += base
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *multiStorage) GetDoc(docID uint32) (*docRecord, error) {
	for i, sh := range m.shards {
		base := m.bases[i]
		local := docID - base
		if docID <= base || local == 0 {
			continue
		}
		// Only ask this shard when the docid falls within its range.  The range
		// end is derived from the shard's current NextDocID so a shard that has
		// grown since the composite was built is still handled conservatively.
		if n := sh.NextDocID(); n > 0 && local >= n {
			continue
		}
		rec, err := sh.GetDoc(local)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			rec.DocID = docID
			return rec, nil
		}
	}
	return nil, nil
}

// DocLen returns the length of a document in one of the shards, using the
// shard's fast length table when available.
func (m *multiStorage) DocLen(docID uint32) uint32 {
	if docID == 0 {
		return 0
	}
	for i, sh := range m.shards {
		base := m.bases[i]
		local := docID - base
		if docID <= base || local == 0 {
			continue
		}
		if n := sh.NextDocID(); n > 0 && local >= n {
			continue
		}
		if p, ok := sh.(docLenProvider); ok {
			return p.DocLen(local)
		}
		rec, err := sh.GetDoc(local)
		if err != nil {
			return 0
		}
		if rec != nil {
			return rec.DocLen
		}
	}
	return 0
}

// DocTerms returns a document's term list from the shard that owns it.
func (m *multiStorage) DocTerms(docID uint32) ([]termPosting, error) {
	if docID == 0 {
		return nil, nil
	}
	for i, sh := range m.shards {
		base := m.bases[i]
		local := docID - base
		if docID <= base || local == 0 {
			continue
		}
		if n := sh.NextDocID(); n > 0 && local >= n {
			continue
		}
		if p, ok := sh.(docTermsProvider); ok {
			return p.DocTerms(local)
		}
		return nil, errDocTermsUnavailable
	}
	return nil, nil
}

func (m *multiStorage) unsupported(op string) error {
	return newError("InvalidOperationError", "%s is not supported on a read-only multi-database", op)
}

func (m *multiStorage) Add(*docRecord, []termPosting) (uint32, error) {
	return 0, m.unsupported("add_document")
}

func (m *multiStorage) Replace(uint32, *docRecord, []termPosting) error {
	return m.unsupported("replace_document")
}

func (m *multiStorage) Delete(uint32) error { return m.unsupported("delete_document") }

func (m *multiStorage) Commit() error { return m.unsupported("commit") }

// Close releases shards owned by this composite.  Shards borrowed from other
// Database handles are left open (matching Xapian's reference-counted shards).
func (m *multiStorage) Close() error {
	if m.closed {
		return nil
	}
	m.closed = true
	var firstErr error
	for i, sh := range m.shards {
		if i < len(m.owned) && m.owned[i] {
			if err := sh.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// --- spelling dictionary and synonym tables (read-only aggregation) ---

func (m *multiStorage) AddSpelling(string, uint32) error {
	return m.unsupported("add_spelling")
}

func (m *multiStorage) RemoveSpelling(string, uint32) (uint32, error) {
	return 0, m.unsupported("remove_spelling")
}

func (m *multiStorage) SpellingFreq(word string) uint32 {
	var f uint32
	for _, sh := range m.shards {
		if ex, ok := sh.(extraStorage); ok {
			f += ex.SpellingFreq(word)
		}
	}
	return f
}

func (m *multiStorage) Spellings() []spellingEntry {
	totals := make(map[string]uint32)
	for _, sh := range m.shards {
		ex, ok := sh.(extraStorage)
		if !ok {
			continue
		}
		for _, e := range ex.Spellings() {
			totals[e.Word] += e.Freq
		}
	}
	out := make([]spellingEntry, 0, len(totals))
	for w, f := range totals {
		if f > 0 {
			out = append(out, spellingEntry{Word: w, Freq: f})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Word < out[j].Word })
	return out
}

func (m *multiStorage) AddSynonym(string, string) error { return m.unsupported("add_synonym") }

func (m *multiStorage) RemoveSynonym(string, string) error {
	return m.unsupported("remove_synonym")
}

func (m *multiStorage) ClearSynonyms(string) error { return m.unsupported("clear_synonyms") }

func (m *multiStorage) Synonyms(term string) []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		ex, ok := sh.(extraStorage)
		if !ok {
			continue
		}
		for _, s := range ex.Synonyms(term) {
			set[s] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func (m *multiStorage) SynonymKeys() []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		ex, ok := sh.(extraStorage)
		if !ok {
			continue
		}
		for _, k := range ex.SynonymKeys() {
			set[k] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var _ storage = (*multiStorage)(nil)
var _ extraStorage = (*multiStorage)(nil)
var _ docLenProvider = (*multiStorage)(nil)
var _ docTermsProvider = (*multiStorage)(nil)
