// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/matchspy.cc); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// API 与行为遵循 libxapian 2.2.1（api/matchspy.cc）；实现为原创。

package xapian

import (
	"sort"
	"sync"
)

// MatchSpy is called for every matching document during Enquire.GetMSet with
// the document (a fresh copy) and its relevance weight.  It mirrors
// Xapian::MatchSpy; use it to collect value facets (ValueCountMatchSpy) or
// custom statistics during a search.
// 在 Enquire.GetMSet 期间，MatchSpy 会为每个匹配的文档被调用，传入
// 该文档（一份新副本）及其相关度权重。它对应 Xapian::MatchSpy；
// 可用于收集值分面（ValueCountMatchSpy）或搜索期间的自定义统计。
type MatchSpy interface {
	Match(doc *Document, weight float64)
}

// AddMatchSpy registers a spy to be called for each matching document.  Spies
// accumulate across GetMSet calls until the Enquire is closed; a single spy is
// called for every document that matches the query (not just the page being
// returned), matching Xapian's MatchSpy behaviour.
// AddMatchSpy 注册一个 spy，使其为每个匹配文档被调用。spy 会在多次
// GetMSet 调用之间累积，直到 Enquire 关闭；单个 spy 会为每个匹配
// 该查询的文档被调用（而不只是要返回的那一页），与 Xapian 的
// MatchSpy 行为一致。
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
// ClearMatchSpies 移除所有已注册的匹配 spy。
func (e *Enquire) ClearMatchSpies() {
	if e != nil {
		e.matchSpies = nil
	}
}

// FacetValue is one value/count pair produced by ValueCountMatchSpy.
// FacetValue 是 ValueCountMatchSpy 产生的一个 值/计数 对。
type FacetValue struct {
	Value string
	Count uint
}

// ValueCountMatchSpy counts the frequencies of values in a particular value
// slot across matching documents.  It mirrors Xapian::ValueCountMatchSpy, the
// standard building block for faceted search.
// ValueCountMatchSpy 统计匹配文档中某个 value slot 内各值的出现
// 频率。它对应 Xapian::ValueCountMatchSpy，是分面搜索的标准构件。
type ValueCountMatchSpy struct {
	slot ValueSlot

	mu     sync.Mutex
	total  uint
	values map[string]uint
}

// NewValueCountMatchSpy returns a spy counting the values stored in slot.
// NewValueCountMatchSpy 返回统计 slot 中所存值的 spy。
func NewValueCountMatchSpy(slot ValueSlot) *ValueCountMatchSpy {
	return &ValueCountMatchSpy{slot: slot, values: make(map[string]uint)}
}

// Slot returns the value slot this spy counts.
// Slot 返回该 spy 统计的 value slot。
func (s *ValueCountMatchSpy) Slot() ValueSlot {
	if s == nil {
		return BadValueSlot
	}
	return s.slot
}

// Match implements MatchSpy.  Empty values are ignored, matching Xapian; Total
// still counts every matching document.
// Match 实现 MatchSpy。空值被忽略，与 Xapian 一致；Total 仍计入
// 每个匹配的文档。
func (s *ValueCountMatchSpy) Match(doc *Document, weight float64) {
	if s == nil || doc == nil || doc.closed {
		return
	}
	// get_value, not the raw map: a document opened from a glass database
	// fetches its values lazily, so the map is empty until it is read.
	// get_value（而不是原始 map）：从 glass 数据库打开的文档惰性取值，
	// 在读取之前 map 为空。
	val, err := doc.Value(s.slot)
	if err != nil {
		val = ""
	}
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
// Total 返回已统计的匹配文档数（包括该 slot 中没有值的文档）。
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
// Values 按值升序返回每个不同的值及其频率。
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
// TopValues 至多返回 maxValues 个值，按频率降序、再按值升序排列。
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
