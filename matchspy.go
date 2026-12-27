// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/matchspy.cc); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"sort"
	"sync"
)

// MatchSpy is called for every matching document during Enquire.GetMSet with
// the document (a fresh copy) and its relevance weight.  It mirrors
// Xapian::MatchSpy; use it to collect value facets (ValueCountMatchSpy) or
// custom statistics during a search.
type MatchSpy interface {
	Match(doc *Document, weight float64)
}

// AddMatchSpy registers a spy to be called for each matching document.  Spies
// accumulate across GetMSet calls until the Enquire is closed; a single spy is
// called for every document that matches the query (not just the page being
// returned), matching Xapian's MatchSpy behaviour.
func (e *Enquire) AddMatchSpy(spy MatchSpy) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	if spy == nil {
		return newError("InvalidArgumentError", "nil MatchSpy")
	}
	e.matchSpies = append(e.matchSpies, spy)
	return nil
}

// ClearMatchSpies removes all registered match spies.
func (e *Enquire) ClearMatchSpies() {
	if e != nil {
		e.matchSpies = nil
	}
}

// FacetValue is one value/count pair produced by ValueCountMatchSpy.
type FacetValue struct {
	Value string
	Count uint
}

// ValueCountMatchSpy counts the frequencies of values in a particular value
// slot across matching documents.  It mirrors Xapian::ValueCountMatchSpy, the
// standard building block for faceted search.
type ValueCountMatchSpy struct {
	slot ValueSlot

	mu     sync.Mutex
	total  uint
	values map[string]uint
}

// NewValueCountMatchSpy returns a spy counting the values stored in slot.
func NewValueCountMatchSpy(slot ValueSlot) *ValueCountMatchSpy {
	return &ValueCountMatchSpy{slot: slot, values: make(map[string]uint)}
}

// Slot returns the value slot this spy counts.
func (s *ValueCountMatchSpy) Slot() ValueSlot {
	if s == nil {
		return BadValueSlot
	}
	return s.slot
}

// Match implements MatchSpy.  Empty values are ignored, matching Xapian; Total
// still counts every matching document.
func (s *ValueCountMatchSpy) Match(doc *Document, weight float64) {
	if s == nil || doc == nil || doc.closed {
		return
	}
	val := doc.values[s.slot]
	s.mu.Lock()
	s.total++
	if val != "" {
		if s.values == nil {
			s.values = make(map[string]uint)
		}
		s.values[val]++
	}
	s.mu.Unlock()
}

// Total returns the number of matching documents tallied (including documents
// with no value in the slot).
func (s *ValueCountMatchSpy) Total() uint {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.total
}

// Values returns every distinct value in ascending alphabetical order with its
// frequency.
func (s *ValueCountMatchSpy) Values() []FacetValue {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	out := make([]FacetValue, 0, len(s.values))
	for v, c := range s.values {
		out = append(out, FacetValue{Value: v, Count: c})
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Value < out[j].Value })
	return out
}

// TopValues returns at most maxValues values, ordered by descending frequency
// and then ascending value.
func (s *ValueCountMatchSpy) TopValues(maxValues uint) []FacetValue {
	out := s.Values()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Value < out[j].Value
	})
	if maxValues < uint(len(out)) {
		out = out[:maxValues]
	}
	return out
}
