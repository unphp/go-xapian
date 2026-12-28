// Copyright (C) 2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2019,2021,2024 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/collapser.{h,cc} (class CollapseData:
// the items kept for one collapse key, as a heap whose front is the worst of
// them; class Collapser: the collapse table, check/process/finalise and the
// lower bound; class CollapserLite for the remote merge) and
// matcher/spymaster.h (SpyMaster).
// 移植自 xapian-core 2.2.1：matcher/collapser.{h,cc}
// （CollapseData 类：为折叠键保留的条目，以堆存储且堆顶最差；
// Collapser 类：折叠表、check/process/finalise 与下界；
// CollapserLite 类用于远程合并）以及 matcher/spymaster.h（SpyMaster）。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

import "container/heap"

// collapseResult is collapse_result.
// collapseResult 对应 collapse_result。
type collapseResult int

// The outcomes of Collapser::check.
// Collapser::check 的结果。
const (
	collapseEmpty collapseResult = iota
	collapseNew
	collapseAdd
	collapseReject
	collapseReplace
)

// collapseItem is one entry of CollapseData::items: a result index and the
// docid it held when it was added.
// collapseItem 是 CollapseData::items 的一项：结果索引以及加入时
// 它所持有的 docid。
type collapseItem struct {
	item uint32
	did  uint32
}

// CollapseData is class CollapseData.
// CollapseData 对应 class CollapseData。
type CollapseData struct {
	items          []collapseItem
	nextBestWeight float64
	collapseCount  uint32
}

// newCollapseData is CollapseData(item, did).
// newCollapseData 是 CollapseData(item, did)。
func newCollapseData(item, did uint32) CollapseData {
	return CollapseData{items: []collapseItem{{item, did}}}
}

// itemsHeap is items as a binary heap ordered so that the front is the worst
// kept result (Heap::* with comp = mcmp(results[a.first], results[b.first])).
// itemsHeap 将 items 组织成二叉堆，堆顶是保留结果中最差的一个
// （Heap::*，比较函数为 mcmp(results[a.first], results[b.first])）。
type itemsHeap struct {
	items   []collapseItem
	results *[]Result
	mcmp    MSetCmp
}

func (h *itemsHeap) Len() int { return len(h.items) }
func (h *itemsHeap) Less(i, j int) bool {
	return h.mcmp(&(*h.results)[h.items[i].item], &(*h.results)[h.items[j].item])
}
func (h *itemsHeap) Swap(i, j int) { h.items[i], h.items[j] = h.items[j], h.items[i] }
func (h *itemsHeap) Push(x interface{}) {
	h.items = append(h.items, x.(collapseItem))
}
func (h *itemsHeap) Pop() interface{} {
	old := h.items
	n := len(old)
	x := old[n-1]
	h.items = old[:n-1]
	return x
}

// heapOf adapts the items to container/heap operations over the first n.
// heapOf 将 items 适配为对前 n 个元素进行 container/heap 操作。
type itemsHeapN struct {
	itemsHeap
	n int
}

func (h *itemsHeapN) Len() int         { return h.n }
func (h *itemsHeapN) Push(interface{}) {}
func (h *itemsHeapN) Pop() interface{} { return nil }

// checkItem is CollapseData::check_item.
// checkItem 是 CollapseData::check_item。
func (c *CollapseData) checkItem(results *[]Result, result *Result, collapseMax uint32, mcmp MSetCmp, oldItem *uint32) collapseResult {
	if uint32(len(c.items)) < collapseMax {
		return collapseAdd
	}
	h := &itemsHeapN{itemsHeap: itemsHeap{items: c.items, results: results, mcmp: mcmp}, n: len(c.items)}
	if c.collapseCount == 0 && collapseMax != 1 {
		heap.Init(h)
	}
	c.collapseCount++
	oldItemCandidate := c.items[0].item
	oldResult := &(*results)[oldItemCandidate]
	if c.items[0].did != oldResult.GetDocID() {
		c.nextBestWeight = result.GetWeight()
		return collapseReplace
	}
	if mcmp(oldResult, result) {
		if result.GetWeight() > c.nextBestWeight {
			c.nextBestWeight = result.GetWeight()
		}
		return collapseReject
	}
	*oldItem = oldItemCandidate
	c.nextBestWeight = oldResult.GetWeight()
	c.items[0] = collapseItem{*oldItem, result.GetDocID()}
	heap.Fix(h, 0)
	return collapseReplace
}

// setItem is CollapseData::set_item.
// setItem 是 CollapseData::set_item。
func (c *CollapseData) setItem(item uint32) { c.items[0].item = item }

// addItem is CollapseData::add_item.
// addItem 是 CollapseData::add_item。
func (c *CollapseData) addItem(results *[]Result, item, collapseMax uint32, mcmp MSetCmp) {
	result := &(*results)[item]
	if uint32(len(c.items)) < collapseMax {
		c.items = append(c.items, collapseItem{item, result.GetDocID()})
		return
	}
	c.items[0] = collapseItem{item, result.GetDocID()}
	h := &itemsHeapN{itemsHeap: itemsHeap{items: c.items, results: results, mcmp: mcmp}, n: len(c.items)}
	heap.Fix(h, 0)
}

// resultHasMoved is CollapseData::result_has_moved.
// resultHasMoved 是 CollapseData::result_has_moved。
func (c *CollapseData) resultHasMoved(from, to uint32) {
	for i := range c.items {
		if c.items[i].item == from {
			c.items[i].item = to
			return
		}
	}
}

// getNextBestWeight is CollapseData::get_next_best_weight.
// getNextBestWeight 是 CollapseData::get_next_best_weight。
func (c *CollapseData) getNextBestWeight() float64 { return c.nextBestWeight }

// getCollapseCount is CollapseData::get_collapse_count.
// getCollapseCount 是 CollapseData::get_collapse_count。
func (c *CollapseData) getCollapseCount() uint32 { return c.collapseCount }

// Collapser is class Collapser.
// Collapser 对应 class Collapser。
type Collapser struct {
	table          map[string]*CollapseData
	entryCount     uint32
	noCollapseKey  uint32
	dupsIgnored    uint32
	docsConsidered uint32
	slot           uint32
	collapseMax    uint32
	results        *[]Result
	mcmp           MSetCmp
	ptr            *CollapseData
	// OldItem is the public member old_item.
	// OldItem 是公开成员 old_item。
	OldItem uint32
}

// NewCollapser is Collapser(slot, collapse_max, results, mcmp).
// NewCollapser 是 Collapser(slot, collapse_max, results, mcmp)。
func NewCollapser(slot, collapseMax uint32, results *[]Result, mcmp MSetCmp) *Collapser {
	return &Collapser{table: map[string]*CollapseData{}, slot: slot, collapseMax: collapseMax, results: results, mcmp: mcmp}
}

// Active is Collapser::operator bool().
// Active 是 Collapser::operator bool()。
func (c *Collapser) Active() bool { return c != nil && c.collapseMax != 0 }

// Check is Collapser::check.
// Check 是 Collapser::check。
func (c *Collapser) Check(result *Result, vsdoc *ValueStreamDocument) collapseResult {
	c.ptr = nil
	c.docsConsidered++
	result.SetCollapseKey(vsdoc.GetValue(c.slot))
	if result.GetCollapseKey() == "" {
		c.noCollapseKey++
		return collapseEmpty
	}
	data, seen := c.table[result.GetCollapseKey()]
	if !seen {
		d := newCollapseData(0, result.GetDocID())
		data = &d
		c.table[result.GetCollapseKey()] = data
	}
	c.ptr = data
	if !seen {
		c.entryCount++
		return collapseNew
	}
	res := data.checkItem(c.results, result, c.collapseMax, c.mcmp, &c.OldItem)
	switch res {
	case collapseAdd:
		c.entryCount++
	case collapseReject, collapseReplace:
		c.dupsIgnored++
	}
	return res
}

// Process is Collapser::process.
// Process 是 Collapser::process。
func (c *Collapser) Process(action collapseResult, item uint32) {
	switch action {
	case collapseNew:
		c.ptr.setItem(item)
	case collapseAdd:
		c.ptr.addItem(c.results, item, c.collapseMax, c.mcmp)
	}
}

// ResultHasMoved is Collapser::result_has_moved.
// ResultHasMoved 是 Collapser::result_has_moved。
func (c *Collapser) ResultHasMoved(from, to uint32) {
	key := (*c.results)[to].GetCollapseKey()
	if key == "" {
		return
	}
	data, ok := c.table[key]
	if !ok {
		return
	}
	data.resultHasMoved(from, to)
}

// getCollapseCount is Collapser::get_collapse_count.
// getCollapseCount 是 Collapser::get_collapse_count。
func (c *Collapser) getCollapseCount(collapseKey string, percentThreshold int, minWeight float64) uint32 {
	data := c.table[collapseKey]
	if percentThreshold == 0 {
		return data.getCollapseCount()
	}
	if data.getNextBestWeight() < minWeight {
		return 0
	}
	return 1
}

// GetDocsConsidered is Collapser::get_docs_considered.
// GetDocsConsidered 是 Collapser::get_docs_considered。
func (c *Collapser) GetDocsConsidered() uint32 { return c.docsConsidered }

// GetDupsIgnored is Collapser::get_dups_ignored.
// GetDupsIgnored 是 Collapser::get_dups_ignored。
func (c *Collapser) GetDupsIgnored() uint32 { return c.dupsIgnored }

// GetEntries is Collapser::get_entries.
// GetEntries 是 Collapser::get_entries。
func (c *Collapser) GetEntries() uint32 { return c.entryCount }

// GetMatchesLowerBound is Collapser::get_matches_lower_bound.
// GetMatchesLowerBound 是 Collapser::get_matches_lower_bound。
func (c *Collapser) GetMatchesLowerBound() uint32 {
	return c.noCollapseKey + c.entryCount
}

// Finalise is Collapser::finalise.
// Finalise 是 Collapser::finalise。
func (c *Collapser) Finalise(minWeight float64, percentThreshold int) {
	if c.entryCount == 0 || len(*c.results) == 0 {
		return
	}
	todo := c.entryCount
	for i := range *c.results {
		result := &(*c.results)[i]
		key := result.GetCollapseKey()
		if key == "" {
			continue
		}
		result.SetCollapseCount(c.getCollapseCount(key, percentThreshold, minWeight))
		todo--
		if todo == 0 {
			break
		}
	}
}

// CollapserLite is class CollapserLite (the merge of several MSets).
// CollapserLite 对应 class CollapserLite（多个 MSet 的合并）。
type CollapserLite struct {
	table          map[string]uint32
	entryCount     uint32
	noCollapseKey  uint32
	dupsIgnored    uint32
	docsConsidered uint32
	collapseMax    uint32
}

// NewCollapserLite is CollapserLite(collapse_max).
// NewCollapserLite 是 CollapserLite(collapse_max)。
func NewCollapserLite(collapseMax uint32) *CollapserLite {
	return &CollapserLite{table: map[string]uint32{}, collapseMax: collapseMax}
}

// Active is CollapserLite::operator bool().
// Active 是 CollapserLite::operator bool()。
func (c *CollapserLite) Active() bool { return c != nil && c.collapseMax != 0 }

// Add is CollapserLite::add.
// Add 是 CollapserLite::add。
func (c *CollapserLite) Add(key string) bool {
	c.docsConsidered++
	if key == "" {
		c.noCollapseKey++
		return true
	}
	n, seen := c.table[key]
	if !seen {
		c.table[key] = 1
	} else if n == c.collapseMax {
		c.dupsIgnored++
		return false
	} else {
		c.table[key] = n + 1
	}
	c.entryCount++
	return true
}

// GetDocsConsidered is CollapserLite::get_docs_considered.
// GetDocsConsidered 是 CollapserLite::get_docs_considered。
func (c *CollapserLite) GetDocsConsidered() uint32 { return c.docsConsidered }

// GetDupsIgnored is CollapserLite::get_dups_ignored.
// GetDupsIgnored 是 CollapserLite::get_dups_ignored。
func (c *CollapserLite) GetDupsIgnored() uint32 { return c.dupsIgnored }

// GetEntries is CollapserLite::get_entries.
// GetEntries 是 CollapserLite::get_entries。
func (c *CollapserLite) GetEntries() uint32 { return c.entryCount }

// GetMatchesLowerBound is CollapserLite::get_matches_lower_bound.
// GetMatchesLowerBound 是 CollapserLite::get_matches_lower_bound。
func (c *CollapserLite) GetMatchesLowerBound() uint32 { return c.noCollapseKey + c.entryCount }

// Finalise is CollapserLite::finalise.
// Finalise 是 CollapserLite::finalise。
func (c *CollapserLite) Finalise(results *[]Result, percentThreshold int) {
	if len(c.table) == 0 || len(*results) == 0 {
		return
	}
	todo := c.entryCount
	for i := range *results {
		result := &(*results)[i]
		key := result.GetCollapseKey()
		if key == "" {
			continue
		}
		if percentThreshold != 0 {
			result.SetCollapseCount(1)
		} else {
			result.SetCollapseCount(result.GetCollapseCount() + c.table[key])
		}
		todo--
		if todo == 0 {
			break
		}
	}
}

// SpyMaster is class SpyMaster.
// SpyMaster 对应 class SpyMaster。
type SpyMaster struct {
	spies []Spy
}

// NewSpyMaster is SpyMaster(&matchspies).
// NewSpyMaster 是 SpyMaster(&matchspies)。
func NewSpyMaster(spies []Spy) SpyMaster {
	if len(spies) == 0 {
		return SpyMaster{}
	}
	return SpyMaster{spies: spies}
}

// Active is SpyMaster::operator bool().
// Active 是 SpyMaster::operator bool()。
func (s *SpyMaster) Active() bool { return len(s.spies) != 0 }

// Call is SpyMaster::operator()(doc, weight).
// Call 是 SpyMaster::operator()(doc, weight)。
func (s *SpyMaster) Call(did uint32, weight float64) {
	for _, spy := range s.spies {
		spy(did, weight)
	}
}
