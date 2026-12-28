// Copyright (C) 2007,2008,2009,2010,2011,2013,2014,2015,2016,2017,2019 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/phrasepostlist.{h,cc} (PhrasePostList:
// OP_PHRASE / OP_NEAR with slop), matcher/exactphrasepostlist.{h,cc}
// (ExactPhrasePostList) and matcher/nearpostlist.{h,cc} (NearPostList).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：matcher/phrasepostlist.{h,cc}（PhrasePostList：
// 带 slop 的 OP_PHRASE / OP_NEAR）、matcher/exactphrasepostlist.{h,cc}
// （ExactPhrasePostList）以及 matcher/nearpostlist.{h,cc}（NearPostList）。

package matcher

import (
	"sort"
)

// termfreqOf lets a SelectPostList override its child's term frequency
// (PhrasePostList sets termfreq = pl->get_termfreq() / 3, etc.).
// termfreqOf 让 SelectPostList 覆盖其子项的词频
// （PhrasePostList 将 termfreq 设为 pl->get_termfreq() / 3 等）。
func (s *SelectPostList) setTermfreq(tf uint32) { s.Termfreq = tf }

// GetTermfreq is PostList::get_termfreq: the override when set, else the
// child's.
// GetTermfreq 即 PostList::get_termfreq：若设置了覆盖值则返回覆盖值，
// 否则返回子项的值。
func (s *SelectPostList) GetTermfreq() uint32 {
	if s.Termfreq != 0 {
		return s.Termfreq
	}
	return s.Pl.GetTermfreq()
}

// minWDF returns the smallest wdf among the terms (the get_wdf of all three
// positional lists).
// minWDF 返回各词项中最小的 wdf（所有三个位置列表的 get_wdf）。
func minWDF(terms []PostList) uint32 {
	wdf := terms[0].GetWDF()
	for _, t := range terms[1:] {
		if w := t.GetWDF(); w < wdf {
			wdf = w
		}
	}
	return wdf
}

// PhrasePostList is class PhrasePostList: the terms within window positions
// of each other, in order.
// PhrasePostList 即 class PhrasePostList：各词项按顺序位于彼此的
// window 个位置范围内。
type PhrasePostList struct {
	*SelectPostList
	window   uint32
	terms    []PostList
	poslists []PositionList
}

// NewPhrasePostList is PhrasePostList(source, estimate_op, window, terms,
// pltree).
// NewPhrasePostList 对应 PhrasePostList(source, estimate_op, window, terms, pltree)。
func NewPhrasePostList(source PostList, estimateOp *EstimateOp, window uint32, terms []PostList, pltree PLTree) *PhrasePostList {
	p := &PhrasePostList{window: window, terms: append([]PostList{}, terms...), poslists: make([]PositionList, len(terms))}
	p.SelectPostList = NewSelectPostList(source, estimateOp, pltree, p.testDoc)
	p.setTermfreq(source.GetTermfreq() / 3)
	return p
}

// startPositionList is PhrasePostList::start_position_list.
// startPositionList 即 PhrasePostList::start_position_list。
func (p *PhrasePostList) startPositionList(i int) error {
	var err error
	p.poslists[i], err = p.terms[i].ReadPositionList()
	return err
}

// testDoc is PhrasePostList::test_doc.
// testDoc 即 PhrasePostList::test_doc。
func (p *PhrasePostList) testDoc() bool {
	if err := p.startPositionList(0); err != nil {
		return false
	}
	if !p.poslists[0].Next() {
		p.Rejected++
		return false
	}
	readHwm := 0
	for {
		base := p.poslists[0].GetPosition()
		pos := base
		i := 0
		var b uint32
		for {
			i++
			if i == len(p.terms) {
				p.Accepted++
				return true
			}
			if i > readHwm {
				readHwm = i
				if err := p.startPositionList(i); err != nil {
					p.Rejected++
					return false
				}
			}
			if !p.poslists[i].SkipTo(pos + 1) {
				p.Rejected++
				return false
			}
			pos = p.poslists[i].GetPosition()
			if uint64(pos)+uint64(len(p.terms)-i) > uint64(^uint32(0)) {
				// add_overflows(pos, terms.size() - i, b)
				// 判断加法是否溢出：add_overflows(pos, terms.size() - i, b)。
				break
			}
			b = pos + uint32(len(p.terms)-i)
			if b-base > p.window {
				break
			}
		}
		if !p.poslists[0].SkipTo(b - p.window) {
			p.Rejected++
			return false
		}
	}
}

// GetWDF is PhrasePostList::get_wdf.
// GetWDF 即 PhrasePostList::get_wdf。
func (p *PhrasePostList) GetWDF() uint32 { return minWDF(p.terms) }

// Description is PhrasePostList::get_description.
// Description 即 PhrasePostList::get_description。
func (p *PhrasePostList) Description() string {
	return "(Phrase " + uitoa(p.window) + " " + p.Pl.Description() + ")"
}

// ExactPhrasePostList is class ExactPhrasePostList: adjacent terms in order.
// ExactPhrasePostList 即 class ExactPhrasePostList：按顺序相邻的词项。
type ExactPhrasePostList struct {
	*SelectPostList
	terms    []PostList
	poslists []PositionList
	order    []int
}

// NewExactPhrasePostList is ExactPhrasePostList(source, estimate_op, terms,
// pltree).
// NewExactPhrasePostList 对应 ExactPhrasePostList(source, estimate_op, terms, pltree)。
func NewExactPhrasePostList(source PostList, estimateOp *EstimateOp, terms []PostList, pltree PLTree) *ExactPhrasePostList {
	e := &ExactPhrasePostList{terms: append([]PostList{}, terms...), poslists: make([]PositionList, len(terms)), order: make([]int, len(terms))}
	for i := range e.order {
		e.order[i] = i
	}
	e.SelectPostList = NewSelectPostList(source, estimateOp, pltree, e.testDoc)
	e.setTermfreq(source.GetTermfreq() / 4)
	return e
}

// startPositionList is ExactPhrasePostList::start_position_list.
// startPositionList 即 ExactPhrasePostList::start_position_list。
func (e *ExactPhrasePostList) startPositionList(i int) error {
	var err error
	e.poslists[i], err = e.terms[e.order[i]].ReadPositionList()
	return err
}

// testDoc is ExactPhrasePostList::test_doc.
// testDoc 即 ExactPhrasePostList::test_doc。
func (e *ExactPhrasePostList) testDoc() bool {
	n := len(e.terms)
	sort.SliceStable(e.order, func(a, b int) bool {
		return e.terms[e.order[a]].GetWDF() < e.terms[e.order[b]].GetWDF()
	})
	if err := e.startPositionList(0); err != nil {
		e.Rejected++
		return false
	}
	if !e.poslists[0].SkipTo(uint32(e.order[0])) {
		e.Rejected++
		return false
	}
	if err := e.startPositionList(1); err != nil {
		e.Rejected++
		return false
	}
	if e.poslists[0].GetApproxSize() > e.poslists[1].GetApproxSize() {
		if !e.poslists[1].SkipTo(uint32(e.order[1])) {
			e.Rejected++
			return false
		}
		e.poslists[0], e.poslists[1] = e.poslists[1], e.poslists[0]
		e.order[0], e.order[1] = e.order[1], e.order[0]
	}
	readHwm := 1
	idx0 := uint32(e.order[0])
	base := e.poslists[0].GetPosition() - idx0
	i := 1
	for {
		if i > readHwm {
			readHwm = i
			if err := e.startPositionList(i); err != nil {
				e.Rejected++
				return false
			}
		}
		idx := uint32(e.order[i])
		required := base + idx
		if !e.poslists[i].SkipTo(required) {
			break
		}
		got := e.poslists[i].GetPosition()
		if got == required {
			i++
			if i == n {
				e.Accepted++
				return true
			}
			continue
		}
		if !e.poslists[0].SkipTo(got - idx + idx0) {
			break
		}
		base = e.poslists[0].GetPosition() - idx0
		i = 1
	}
	e.Rejected++
	return false
}

// GetWDF is ExactPhrasePostList::get_wdf.
// GetWDF 即 ExactPhrasePostList::get_wdf。
func (e *ExactPhrasePostList) GetWDF() uint32 { return minWDF(e.terms) }

// Description is ExactPhrasePostList::get_description.
// Description 即 ExactPhrasePostList::get_description。
func (e *ExactPhrasePostList) Description() string {
	return "(ExactPhrase " + e.Pl.Description() + ")"
}

// posHeap is NearPostList's poslists array used as a heap with Cmp
// (operator()(a, b) = a->get_position() > b->get_position()): a binary heap
// whose front is the position list with the smallest current position.
// less(a, b) reports "a is ordered before b" (the heap's front candidate).
// posHeap 是把 NearPostList 的 poslists 数组用作以 Cmp
// （operator()(a, b) = a->get_position() > b->get_position()）比较的堆：
// 一个二叉堆，其堆顶是当前位置最小的位置列表。less(a, b) 表示“a 排在 b
// 之前”（即堆顶候选者）。
type posHeap struct {
	items []PositionList
	n     int
}

func (h *posHeap) less(a, b PositionList) bool { return a.GetPosition() < b.GetPosition() }

// push is Heap::push(poslists, end, Cmp()).
// push 即 Heap::push(poslists, end, Cmp())。
func (h *posHeap) push(x PositionList) {
	h.items = append(h.items[:h.n], x)
	h.n++
	// sift up
	// 上浮。
	i := h.n - 1
	for i > 0 {
		parent := (i - 1) / 2
		if !h.less(h.items[i], h.items[parent]) {
			break
		}
		h.items[i], h.items[parent] = h.items[parent], h.items[i]
		i = parent
	}
}

// pop is Heap::pop(poslists, end, Cmp()): remove the top.
// pop 即 Heap::pop(poslists, end, Cmp())：移除堆顶。
func (h *posHeap) pop() {
	// std::pop_heap with cmp > : the top is the minimum; move it to the end.
	// 比较器为 > 的 std::pop_heap：堆顶是最小值；将其移到末尾。
	h.n--
	if h.n == 0 {
		return
	}
	h.items[0], h.items[h.n] = h.items[h.n], h.items[0]
	h.siftDown(0)
}

// replace is Heap::replace(poslists, end, Cmp()).
// replace 即 Heap::replace(poslists, end, Cmp())。
func (h *posHeap) replace() { h.siftDown(0) }

// make is Heap::make(poslists, end, Cmp()).
// make 即 Heap::make(poslists, end, Cmp())。
func (h *posHeap) make() {
	for i := h.n/2 - 1; i >= 0; i-- {
		h.siftDown(i)
	}
}

func (h *posHeap) siftDown(i int) {
	for {
		l := 2*i + 1
		if l >= h.n {
			return
		}
		smallest := l
		if r := l + 1; r < h.n && h.less(h.items[r], h.items[l]) {
			smallest = r
		}
		if !h.less(h.items[smallest], h.items[i]) {
			return
		}
		h.items[i], h.items[smallest] = h.items[smallest], h.items[i]
		i = smallest
	}
}

// NearPostList is class NearPostList: the terms within window positions of
// each other, in any order.
// NearPostList 即 class NearPostList：各词项以任意顺序位于彼此的
// window 个位置范围内。
type NearPostList struct {
	*SelectPostList
	window uint32
	terms  []PostList
	heap   posHeap
}

// NewNearPostList is NearPostList(source, estimate_op, window, terms,
// pltree).
// NewNearPostList 对应 NearPostList(source, estimate_op, window, terms, pltree)。
func NewNearPostList(source PostList, estimateOp *EstimateOp, window uint32, terms []PostList, pltree PLTree) *NearPostList {
	n := &NearPostList{window: window, terms: append([]PostList{}, terms...), heap: posHeap{items: make([]PositionList, len(terms))}}
	n.SelectPostList = NewSelectPostList(source, estimateOp, pltree, n.testDoc)
	n.setTermfreq(source.GetTermfreq() / 2)
	return n
}

// testDoc is NearPostList::test_doc.
// testDoc 即 NearPostList::test_doc。
func (n *NearPostList) testDoc() bool {
	terms := n.terms
	sort.SliceStable(terms, func(a, b int) bool { return terms[a].GetWDF() < terms[b].GetWDF() })
	h := &n.heap
	h.n = 0
	var err error
	h.items[0], err = terms[0].ReadPositionList()
	if err != nil {
		n.Rejected++
		return false
	}
	h.n = 1
	if !h.items[0].Next() {
		n.Rejected++
		return false
	}
	last := h.items[0].GetPosition()
	for {
		if last-h.items[0].GetPosition() < n.window {
			if h.n != len(terms) {
				posl, err := terms[h.n].ReadPositionList()
				if err != nil {
					n.Rejected++
					return false
				}
				if last < n.window {
					if !posl.Next() {
						n.Rejected++
						return false
					}
				} else if !posl.SkipTo(last - n.window + 1) {
					n.Rejected++
					return false
				}
				pos := posl.GetPosition()
				if pos > last {
					last = pos
				}
				h.push(posl)
				continue
			}
			pos := h.items[0].GetPosition()
			h.pop()
			i := h.n
			for {
				if h.items[0].GetPosition() == pos {
					if !h.items[0].Next() {
						n.Rejected++
						return false
					}
					newpos := h.items[0].GetPosition()
					if newpos-h.items[i-1].GetPosition() >= n.window {
						last = newpos
						break
					}
					h.replace()
					continue
				}
				pos = h.items[0].GetPosition()
				h.pop()
				i--
				if i == 0 {
					n.Accepted++
					return true
				}
			}
			h.n = len(terms)
			h.make()
			continue
		}
		if !h.items[0].SkipTo(last - n.window + 1) {
			break
		}
		if p := h.items[0].GetPosition(); p > last {
			last = p
		}
		h.replace()
	}
	n.Rejected++
	return false
}

// GetWDF is NearPostList::get_wdf.
// GetWDF 即 NearPostList::get_wdf。
func (n *NearPostList) GetWDF() uint32 { return minWDF(n.terms) }

// Description is NearPostList::get_description.
// Description 即 NearPostList::get_description。
func (n *NearPostList) Description() string {
	return "(Near " + uitoa(n.window) + " " + n.Pl.Description() + ")"
}
