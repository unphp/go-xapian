// Copyright (C) 2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2019,2021,2022,2024 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/msetcmp.{h,cc} (the result orders),
// api/result.h (Result, convert_to_percent), matcher/protomset.h (ProtoMSet:
// the in-progress MSet with its worst-result heap, thresholds and the final
// bound/estimate calculation) and the local part of matcher/matcher.cc
// (Matcher::get_local_mset), with collapsing (matcher/collapser.go) and
// spies (matcher/spymaster.h).  A match decider, key maker and time limits
// are not ported (Enquire has no API for them here).
// 移植自 xapian-core 2.2.1：matcher/msetcmp.{h,cc}（结果排序）、
// api/result.h（Result、convert_to_percent）、matcher/protomset.h（ProtoMSet：
// 承载最差结果堆、阈值以及最终边界/估计计算的进行中 MSet），以及
// matcher/matcher.cc 的本地部分（Matcher::get_local_mset），并包含折叠
// （matcher/collapser.go）与 spy（matcher/spymaster.h）。匹配决策器、键生成器
// 与时间限制未移植（此处的 Enquire 没有对应 API）。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

import (
	"container/heap"
	"errors"
	"math"
	"sort"
	"time"
)

type SortSetting int

// The sort settings.
// 排序设置。
const (
	SortRel SortSetting = iota
	SortDocID
	SortVal
	SortValRel
	SortRelVal
)

// DocidOrder is Xapian::Enquire::docid_order.
// DocidOrder 即 Xapian::Enquire::docid_order。
type DocidOrder int

// The docid orders.
// docid 顺序。
const (
	Ascending DocidOrder = iota
	Descending
	DonCare
)

// Result is class Result (api/result.h).
// Result 即类 Result（api/result.h）。
type Result struct {
	weight  float64
	did     uint32
	sortKey string
	// collapseCount is Result::collapse_count.
	// collapseCount 即 Result::collapse_count。
	collapseCount uint32
	percent       int
	// collapseKey is Result::collapse_key (set by the Collapser).
	// collapseKey 即 Result::collapse_key（由 Collapser 设置）。
	collapseKey string
}

// NewResult is Result(weight, did).
// NewResult 即 Result(weight, did)。
func NewResult(weight float64, did uint32) Result { return Result{weight: weight, did: did} }

// GetDocID is Result::get_docid.
// GetDocID 即 Result::get_docid。
func (r *Result) GetDocID() uint32 { return r.did }

// GetWeight is Result::get_weight.
// GetWeight 即 Result::get_weight。
func (r *Result) GetWeight() float64 { return r.weight }

// SetWeight is Result::set_weight.
// SetWeight 即 Result::set_weight。
func (r *Result) SetWeight(w float64) { r.weight = w }

// GetSortKey is Result::get_sort_key.
// GetSortKey 即 Result::get_sort_key。
func (r *Result) GetSortKey() string { return r.sortKey }

// SetSortKey is Result::set_sort_key.
// SetSortKey 即 Result::set_sort_key。
func (r *Result) SetSortKey(k string) { r.sortKey = k }

// GetPercent is Result::get_percent.
// GetPercent 即 Result::get_percent。
func (r *Result) GetPercent() int { return r.percent }

// GetCollapseCount is Result::get_collapse_count.
// GetCollapseCount 即 Result::get_collapse_count。
func (r *Result) GetCollapseCount() uint32 { return r.collapseCount }

// SetCollapseCount is Result::set_collapse_count.
// SetCollapseCount 即 Result::set_collapse_count。
func (r *Result) SetCollapseCount(n uint32) { r.collapseCount = n }

// GetCollapseKey is Result::get_collapse_key.
// GetCollapseKey 即 Result::get_collapse_key。
func (r *Result) GetCollapseKey() string { return r.collapseKey }

// SetCollapseKey is Result::set_collapse_key.
// SetCollapseKey 即 Result::set_collapse_key。
func (r *Result) SetCollapseKey(k string) { r.collapseKey = k }

// MSetCmp is MSetCmp: true when a sorts before b.
// MSetCmp 即 MSetCmp：当 a 排在 b 之前时返回 true。
type MSetCmp func(a, b *Result) bool

func msetcmpByDocid(forwardDid bool) MSetCmp {
	return func(a, b *Result) bool {
		if forwardDid {
			return a.did < b.did
		}
		return a.did > b.did
	}
}

func msetcmpByRelevance(forwardDid bool) MSetCmp {
	return func(a, b *Result) bool {
		if a.weight > b.weight {
			return true
		}
		if a.weight < b.weight {
			return false
		}
		return msetcmpByDocid(forwardDid)(a, b)
	}
}

func msetcmpByValue(forwardValue, forwardDid bool) MSetCmp {
	return func(a, b *Result) bool {
		c := cmpString(a.sortKey, b.sortKey)
		if c > 0 {
			return forwardValue
		}
		if c < 0 {
			return !forwardValue
		}
		return msetcmpByDocid(forwardDid)(a, b)
	}
}

func msetcmpByValueThenRelevance(forwardValue, forwardDid bool) MSetCmp {
	return func(a, b *Result) bool {
		c := cmpString(a.sortKey, b.sortKey)
		if c > 0 {
			return forwardValue
		}
		if c < 0 {
			return !forwardValue
		}
		if a.weight > b.weight {
			return true
		}
		if a.weight < b.weight {
			return false
		}
		return msetcmpByDocid(forwardDid)(a, b)
	}
}

func msetcmpByRelevanceThenValue(forwardValue, forwardDid bool) MSetCmp {
	return func(a, b *Result) bool {
		if a.weight > b.weight {
			return true
		}
		if a.weight < b.weight {
			return false
		}
		c := cmpString(a.sortKey, b.sortKey)
		if c > 0 {
			return forwardValue
		}
		if c < 0 {
			return !forwardValue
		}
		return msetcmpByDocid(forwardDid)(a, b)
	}
}

func cmpString(a, b string) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	}
	return 0
}

// GetMSetCmpFunction is get_msetcmp_function.
// GetMSetCmpFunction 即 get_msetcmp_function。
func GetMSetCmpFunction(sortBy SortSetting, sortForward, sortValueForward bool) MSetCmp {
	switch sortBy {
	case SortDocID:
		return msetcmpByDocid(sortForward)
	case SortRel:
		return msetcmpByRelevance(sortForward)
	case SortVal:
		if sortForward {
			return msetcmpByValue(sortValueForward, true)
		}
		return msetcmpByValue(sortValueForward, false)
	case SortValRel:
		if sortForward {
			return msetcmpByValueThenRelevance(sortValueForward, true)
		}
		return msetcmpByValueThenRelevance(sortValueForward, false)
	default: // REL_VAL（中文：默认分支 REL_VAL）
		if sortForward {
			return msetcmpByRelevanceThenValue(sortValueForward, true)
		}
		return msetcmpByRelevanceThenValue(sortValueForward, false)
	}
}

// protoHeap is ProtoMSet's min_heap with MCmpAdaptor: the front is the worst
// result (std::heap with comp = mcmp).
// protoHeap 是带 MCmpAdaptor 的 ProtoMSet min_heap：堆顶是最差结果
// （等价于 comp = mcmp 的 std::heap）。
type protoHeap struct {
	idx       []int
	protomset *ProtoMSet
}

func (h *protoHeap) Len() int { return len(h.idx) }
func (h *protoHeap) Less(i, j int) bool {
	// container/heap keeps the "smallest" at the root; "smaller" is worse.
	// container/heap 把“最小”元素放在根部；这里“更小”即更差。
	return h.protomset.mcmp(&h.protomset.results[h.idx[j]], &h.protomset.results[h.idx[i]])
}
func (h *protoHeap) Swap(i, j int) { h.idx[i], h.idx[j] = h.idx[j], h.idx[i] }
func (h *protoHeap) Push(x interface{}) {
	h.idx = append(h.idx, x.(int))
}
func (h *protoHeap) Pop() interface{} {
	old := h.idx
	n := len(old)
	x := old[n-1]
	h.idx = old[:n-1]
	return x
}

// ProtoMSet is class ProtoMSet.
// ProtoMSet 即类 ProtoMSet。
type ProtoMSet struct {
	maxSize                uint32
	checkAtLeast           uint32
	sortBy                 SortSetting
	mcmp                   MSetCmp
	minWeight              float64
	maxWeight              float64
	minWeightPending       bool
	knownMatchingDocs      uint32
	results                []Result
	minHeap                *protoHeap
	first                  uint32
	totalSubqs             uint32
	maxWeightSubqsMatched  uint32
	percentThreshold       int
	percentThresholdFactor float64
	percentScale           float64
	pltree                 *PostListTree
	collapser              *Collapser
	maxPossible            float64
	stopOnceFull           bool
	// timeout is matcher/matchtimeout.h TimeOut: a deadline after which
	// checked_enough() lets the match stop once the result set is full.
	// timeout 对应 matcher/matchtimeout.h 的 TimeOut：超过该截止时间后，
	// 只要结果集已满，checked_enough() 就允许匹配停止。
	timeout *timeOut
}

// timeOut is class TimeOut (CLOCK_MONOTONIC timer with a flag).
// timeOut 即类 TimeOut（带标志位的 CLOCK_MONOTONIC 定时器）。
type timeOut struct {
	expired  int32
	deadline time.Time
}

func newTimeOut(limit float64) *timeOut {
	if limit <= 0 {
		return &timeOut{}
	}
	t := &timeOut{deadline: time.Now().Add(time.Duration(limit * float64(time.Second)))}
	if !t.deadline.After(time.Now()) {
		t.expired = 1
	}
	return t
}

// timedOut is TimeOut::timed_out.
// timedOut 即 TimeOut::timed_out。
func (t *timeOut) timedOut() bool {
	if t.expired != 0 {
		return true
	}
	if t.deadline.IsZero() {
		return false
	}
	if time.Now().After(t.deadline) {
		t.expired = 1
	}
	return t.expired == 1
}

// NewProtoMSet is ProtoMSet(first, max_items, check_at_least, mcmp, sort_by,
// total_subqs, pltree, collapse_key, collapse_max, percent_threshold,
// percent_threshold_factor, max_possible, stop_once_full, time_limit).
// collapseMax 0 means no collapsing, timeLimit <= 0 none.
// NewProtoMSet 即 ProtoMSet(first, max_items, check_at_least, mcmp, sort_by,
// total_subqs, pltree, collapse_key, collapse_max, percent_threshold,
// percent_threshold_factor, max_possible, stop_once_full, time_limit)。
// collapseMax 为 0 表示不折叠，timeLimit <= 0 表示不限制时间。
func NewProtoMSet(first, maxItems, checkAtLeast uint32, mcmp MSetCmp, sortBy SortSetting, totalSubqs uint32, pltree *PostListTree, collapseKey, collapseMax uint32, percentThreshold int, percentThresholdFactor, maxPossible float64, stopOnceFull bool, timeLimit float64) *ProtoMSet {
	p := &ProtoMSet{
		checkAtLeast: checkAtLeast, sortBy: sortBy, mcmp: mcmp, first: first,
		totalSubqs: totalSubqs, percentThreshold: percentThreshold,
		percentThresholdFactor: percentThresholdFactor, pltree: pltree,
		maxPossible: maxPossible, stopOnceFull: stopOnceFull,
		minHeap:   &protoHeap{},
		collapser: NewCollapser(collapseKey, collapseMax, nil, mcmp),
		timeout:   newTimeOut(timeLimit),
	}
	p.minHeap.protomset = p
	p.collapser.results = &p.results
	p.maxSize = first + maxItems
	if p.maxSize < 1 {
		p.maxSize = 1
	}
	return p
}

// GetCollapser is ProtoMSet::get_collapser.
// GetCollapser 即 ProtoMSet::get_collapser。
func (p *ProtoMSet) GetCollapser() *Collapser { return p.collapser }

func (p *ProtoMSet) size() uint32          { return uint32(len(p.results)) }
func (p *ProtoMSet) full() bool            { return p.size() == p.maxSize }
func (p *ProtoMSet) GetMinWeight() float64 { return p.minWeight }

// UpdateMaxWeight is ProtoMSet::update_max_weight.
// UpdateMaxWeight 即 ProtoMSet::update_max_weight。
func (p *ProtoMSet) UpdateMaxWeight(weight float64) {
	if weight <= p.maxWeight {
		return
	}
	p.maxWeight = weight
	p.maxWeightSubqsMatched = p.pltree.CountMatchingSubqs()
	if p.percentThreshold != 0 {
		p.SetNewMinWeight(weight * p.percentThresholdFactor)
	}
}

func (p *ProtoMSet) checkedEnough() bool {
	if p.knownMatchingDocs >= p.checkAtLeast {
		return true
	}
	// If we've got a time limit, it's OK to stop once the proto-mset is
	// full (ProtoMSet::checked_enough).
	// 如果设了时间限制，那么只要 proto-mset 已满就可以停止（ProtoMSet::checked_enough）。
	if p.knownMatchingDocs >= p.maxSize && p.timeout.timedOut() {
		return true
	}
	return false
}

// handleMinWeightPending is ProtoMSet::handle_min_weight_pending.
// handleMinWeightPending 即 ProtoMSet::handle_min_weight_pending。
func (p *ProtoMSet) handleMinWeightPending(finalising bool) bool {
	p.minWeightPending = false
	weightFirst := p.sortBy == SortRel || p.sortBy == SortRelVal
	newMinWeight := math.MaxFloat64
	j := uint32(0)
	minElt := uint32(0)
	for i := uint32(0); i != p.size(); i++ {
		if p.results[i].weight < p.minWeight {
			continue
		}
		if i != j {
			p.results[j] = p.results[i]
			if p.collapser.Active() {
				p.collapser.ResultHasMoved(i, j)
			}
		}
		if weightFirst && p.results[j].weight < newMinWeight {
			newMinWeight = p.results[j].weight
			minElt = j
		}
		j++
	}
	if weightFirst {
		if finalising {
			if p.knownMatchingDocs >= p.checkAtLeast {
				p.minWeight = newMinWeight
			}
		} else if p.checkedEnough() {
			p.minWeight = newMinWeight
		}
	}
	if j != p.size() {
		p.results = p.results[:j]
		if !finalising {
			return false
		}
	}
	if !finalising && minElt != 0 && !p.collapser.Active() {
		p.results[0], p.results[minElt] = p.results[minElt], p.results[0]
	}
	return true
}

// earlyReject is ProtoMSet::early_reject.
// earlyReject 即 ProtoMSet::early_reject。
func (p *ProtoMSet) earlyReject(newItem *Result, calculatedWeight bool, spymaster *SpyMaster) bool {
	if p.minHeap.Len() == 0 {
		return false
	}
	worstIdx := p.minHeap.idx[0]
	if p.mcmp(newItem, &p.results[worstIdx]) {
		return false
	}
	if !p.collapser.Active() {
		p.knownMatchingDocs++
		weight := newItem.weight
		if !calculatedWeight {
			weight = p.pltree.GetWeight()
		}
		if spymaster != nil {
			spymaster.Call(newItem.GetDocID(), weight)
		}
		p.UpdateMaxWeight(weight)
		return true
	}
	if p.checkedEnough() {
		weight := newItem.weight
		if !calculatedWeight {
			weight = p.pltree.GetWeight()
		}
		p.UpdateMaxWeight(weight)
		return true
	}
	return false
}

// process is ProtoMSet::process.
// process 即 ProtoMSet::process。
func (p *ProtoMSet) process(newItem Result, vsdoc *ValueStreamDocument) bool {
	p.UpdateMaxWeight(newItem.weight)
	if !p.collapser.Active() {
		p.add(newItem)
	} else {
		res := p.collapser.Check(&newItem, vsdoc)
		switch res {
		case collapseReject:
			return true
		case collapseReplace:
			p.replace(p.collapser.OldItem, newItem)
			return true
		}
		elt := p.add(newItem)
		if res != collapseEmpty && elt != ^uint32(0) {
			p.collapser.Process(res, elt)
		}
	}
	if p.stopOnceFull {
		if p.full() && p.checkedEnough() {
			return false
		}
	}
	return true
}

// add is ProtoMSet::add.
// add 即 ProtoMSet::add。
func (p *ProtoMSet) add(item Result) uint32 {
	p.knownMatchingDocs++
	if item.weight < p.minWeight {
		return ^uint32(0)
	}
	if item.weight > p.maxWeight {
		p.UpdateMaxWeight(item.weight)
	}
	if !p.full() {
		p.results = append(p.results, item)
		return p.size() - 1
	}
	if p.minHeap.Len() == 0 {
		if p.minWeightPending {
			if !p.handleMinWeightPending(false) {
				p.results = append(p.results, item)
				return p.size() - 1
			}
		}
		if p.size() == 0 {
			return ^uint32(0)
		}
		p.minHeap.idx = make([]int, p.size())
		for i := range p.minHeap.idx {
			p.minHeap.idx[i] = i
		}
		heap.Init(p.minHeap)
		if p.sortBy == SortRel || p.sortBy == SortRelVal {
			if p.checkedEnough() {
				p.minWeight = p.results[p.minHeap.idx[0]].weight
			}
		}
	}
	worstIdx := p.minHeap.idx[0]
	if !p.mcmp(&item, &p.results[worstIdx]) {
		return ^uint32(0)
	}
	p.results[worstIdx] = item
	heap.Fix(p.minHeap, 0)
	if p.sortBy == SortRel || p.sortBy == SortRelVal {
		if p.checkedEnough() {
			p.minWeight = p.results[p.minHeap.idx[0]].weight
		}
	}
	return uint32(worstIdx)
}

// replace is ProtoMSet::replace (used by the collapser).
// replace 即 ProtoMSet::replace（供折叠器使用）。
func (p *ProtoMSet) replace(oldItem uint32, b Result) {
	p.results[oldItem] = b
	if p.minHeap.Len() == 0 {
		return
	}
	for i, v := range p.minHeap.idx {
		if uint32(v) == oldItem {
			heap.Fix(p.minHeap, i)
			return
		}
	}
}

// SetNewMinWeight is ProtoMSet::set_new_min_weight.
// SetNewMinWeight 即 ProtoMSet::set_new_min_weight。
func (p *ProtoMSet) SetNewMinWeight(minWt float64) {
	if minWt <= p.minWeight {
		return
	}
	p.minWeight = minWt
	if len(p.results) == 0 {
		return
	}
	p.minHeap.idx = p.minHeap.idx[:0]
	p.minWeightPending = true
}

// finalisePercentages is ProtoMSet::finalise_percentages.
// finalisePercentages 即 ProtoMSet::finalise_percentages。
func (p *ProtoMSet) finalisePercentages() {
	if len(p.results) == 0 || p.maxWeight == 0.0 {
		return
	}
	p.percentScale = float64(p.maxWeightSubqsMatched) / float64(p.totalSubqs)
	p.percentScale /= p.maxWeight
	if p.percentThreshold == 0 {
		return
	}
	p.SetNewMinWeight(p.percentThresholdFactor / p.percentScale)
	if p.minWeightPending {
		p.handleMinWeightPending(true)
	}
}

// MSet is the result of a match (the fields of Xapian::MSet::Internal the
// public API exposes).
// MSet 是匹配的结果（即公开 API 暴露的 Xapian::MSet::Internal 字段）。
type MSet struct {
	First                    uint32
	MatchesLowerBound        uint32
	MatchesEstimated         uint32
	MatchesUpperBound        uint32
	UncollapsedLowerBound    uint32
	UncollapsedEstimated     uint32
	UncollapsedUpperBound    uint32
	MaxPossible, MaxAttained float64
	Results                  []Result
	PercentScale             float64
}

// GetMatchesEstimated is MSet::get_matches_estimated (round_estimate).
// GetMatchesEstimated 即 MSet::get_matches_estimated（round_estimate）。
func (m *MSet) GetMatchesEstimated() uint32 {
	return RoundEstimate(m.MatchesLowerBound, m.MatchesUpperBound, m.MatchesEstimated)
}

// GetUncollapsedMatchesEstimated is MSet::get_uncollapsed_matches_estimated.
// GetUncollapsedMatchesEstimated 即 MSet::get_uncollapsed_matches_estimated。
func (m *MSet) GetUncollapsedMatchesEstimated() uint32 {
	return RoundEstimate(m.UncollapsedLowerBound, m.UncollapsedUpperBound, m.UncollapsedEstimated)
}

// finalise is ProtoMSet::finalise (without a match decider).
// finalise 即 ProtoMSet::finalise（不含匹配决策器）。
func (p *ProtoMSet) finalise(mdecider bool, locals []*LocalSubMatch, estimates []*EstimateOp, maxItems uint32) *MSet {
	p.finalisePercentages()
	var matchesLowerBound, matchesEstimated, matchesUpperBound uint32
	var uncollapsedLowerBound, uncollapsedEstimated, uncollapsedUpperBound uint32
	if !p.collapser.Active() && (!p.full() || p.knownMatchingDocs < p.checkAtLeast) {
		// An untruncated match without collapsing has exact bounds.
		// 未截断且未折叠的匹配具有精确边界。
		var m uint32
		if !p.full() {
			m = p.size()
		} else {
			m = p.knownMatchingDocs
		}
		matchesLowerBound, matchesEstimated, matchesUpperBound = m, m, m
		uncollapsedLowerBound, uncollapsedEstimated, uncollapsedUpperBound = m, m, m
	} else {
		for i, est := range estimates {
			if est != nil {
				e := locals[i].Resolve(est)
				matchesLowerBound += e.Min
				matchesEstimated += e.Est
				matchesUpperBound += e.Max
			}
		}
		uncollapsedLowerBound = matchesLowerBound
		uncollapsedEstimated = matchesEstimated
		uncollapsedUpperBound = matchesUpperBound
		if !p.full() {
			matchesLowerBound = p.size()
			matchesEstimated = matchesLowerBound
			matchesUpperBound = matchesLowerBound
			if matchesLowerBound > uncollapsedLowerBound {
				uncollapsedLowerBound = matchesLowerBound
			}
		} else {
			estimateScale := 1.0
			uniqueRate := 1.0
			if p.collapser.Active() {
				matchesLowerBound = p.collapser.GetMatchesLowerBound()
				docsConsidered := p.collapser.GetDocsConsidered()
				dupsIgnored := p.collapser.GetDupsIgnored()
				if docsConsidered > 0 {
					unique := float64(docsConsidered - dupsIgnored)
					uniqueRate = unique / float64(docsConsidered)
				}
				matchesUpperBound -= dupsIgnored
			}
			if mdecider && p.percentThreshold == 0 && !p.collapser.Active() {
				if p.knownMatchingDocs > matchesLowerBound {
					matchesLowerBound = p.knownMatchingDocs
				}
			}
			if p.percentThreshold != 0 {
				estimateScale *= 1.0 - p.percentThresholdFactor
				matchesLowerBound = p.size()
				if p.collapser.Active() {
					uncollapsedLowerBound = matchesLowerBound
				}
			}
			if p.collapser.Active() && estimateScale != 1.0 {
				uncollapsedEstimated = uint32(float64(uncollapsedEstimated)*estimateScale + 0.5)
			}
			estimateScale *= uniqueRate
			if estimateScale != 1.0 {
				matchesEstimated = uint32(float64(matchesEstimated)*estimateScale + 0.5)
				if matchesEstimated < matchesLowerBound {
					matchesEstimated = matchesLowerBound
				}
			}
			if p.collapser.Active() || mdecider {
				// Clamp the estimate to the range given by the bounds.
				// 将估计值限制在边界给出的范围内。
				matchesEstimated = clampU32(matchesEstimated, matchesLowerBound, matchesUpperBound)
			} else if p.percentThreshold == 0 {
				if p.knownMatchingDocs > matchesLowerBound {
					matchesLowerBound = p.knownMatchingDocs
				}
				if p.knownMatchingDocs > matchesEstimated {
					matchesEstimated = p.knownMatchingDocs
				}
			}
			if p.collapser.Active() {
				if !mdecider && p.percentThreshold == 0 {
					if p.knownMatchingDocs > uncollapsedLowerBound {
						uncollapsedLowerBound = p.knownMatchingDocs
					}
				}
				if matchesLowerBound > uncollapsedLowerBound {
					uncollapsedLowerBound = matchesLowerBound
				}
				if uncollapsedEstimated < uncollapsedLowerBound {
					uncollapsedEstimated = uncollapsedLowerBound
				} else if uncollapsedEstimated > uncollapsedUpperBound {
					uncollapsedEstimated = uncollapsedUpperBound
				}
			} else {
				uncollapsedLowerBound = matchesLowerBound
				uncollapsedEstimated = matchesEstimated
				uncollapsedUpperBound = matchesUpperBound
			}
		}
	}
	if p.first != 0 {
		if p.first > p.size() {
			p.results = nil
		} else {
			// nth_element over the reversed range puts the best "first"
			// results at the end of results; erase drops them, leaving
			// ranks first .. first + maxitems.
			// 在反转区间上做 nth_element 会把最好的“first”条结果放到
			// results 末尾；erase 丢弃它们，只留下名次 first .. first + maxitems 的结果。
			nthElementResult(p.results, int(p.first), p.mcmp)
			p.results = p.results[p.first:]
		}
	} else if maxItems == 0 {
		p.results = nil
	}
	if len(p.results) != 0 {
		sort.SliceStable(p.results, func(i, j int) bool { return p.mcmp(&p.results[i], &p.results[j]) })
		p.collapser.Finalise(p.minWeight, p.percentThreshold)
		p.calculatePercentages()
	}
	return &MSet{
		First: p.first, MatchesUpperBound: matchesUpperBound,
		MatchesLowerBound: matchesLowerBound, MatchesEstimated: matchesEstimated,
		UncollapsedUpperBound: uncollapsedUpperBound, UncollapsedLowerBound: uncollapsedLowerBound,
		UncollapsedEstimated: uncollapsedEstimated, MaxPossible: p.maxPossible,
		MaxAttained: p.maxWeight, Results: p.results, PercentScale: p.percentScale,
	}
}

// nthElementResult orders r so that the `nth` results that sort first under
// mcmp (the best) are in r[:nth]; the caller drops them.
// nthElementResult 对 r 排序，使按 mcmp 排在最前（最好）的 `nth` 条结果位于
// r[:nth]；调用方随后丢弃它们。
func nthElementResult(r []Result, nth int, mcmp MSetCmp) {
	if nth <= 0 || nth >= len(r) {
		return
	}
	sort.SliceStable(r, func(i, j int) bool { return mcmp(&r[i], &r[j]) })
}

// calculatePercentages is MSet::Internal::convert_to_percent applied to
// every result (percent_scale_factor = percent_scale * 100.0).
// calculatePercentages 对每条结果应用 MSet::Internal::convert_to_percent
// （percent_scale_factor = percent_scale * 100.0）。
func (p *ProtoMSet) calculatePercentages() {
	factor := p.percentScale * 100.0
	for i := range p.results {
		p.results[i].percent = convertToPercent(p.results[i].weight, factor)
	}
}

// ConvertToPercent exposes MSet::convert_to_percent for a weight.
// ConvertToPercent 对外暴露 MSet::convert_to_percent，输入是权重。
func ConvertToPercent(m *MSet, weight float64) int {
	return convertToPercent(weight, m.PercentScale*100.0)
}

func convertToPercent(weight, factor float64) int {
	var percent int
	if factor == 0.0 {
		// For an unweighted search, give all matches 100%.
		// 对于无权重的搜索，所有匹配都给出 100%。
		percent = 100
	} else if weight <= 0.0 {
		// Some weighting schemes can return zero relevance while matching,
		// so give such matches 0%.
		// 有些权重方案在匹配时可能返回零相关度，因此这类匹配给出 0%。
		percent = 0
	} else {
		percent = int(weight*factor + 100.0*2.220446049250313e-16)
		if percent <= 0 {
			// Make any non-zero weight give a non-zero percentage.
			// 让任何非零权重都得到非零百分比。
			percent = 1
		} else if percent > 100 {
			// Make sure we don't ever exceed 100%.
			// 确保永远不会超过 100%。
			percent = 100
		}
	}
	return percent
}

// Spy receives every matched document (SpyMaster / MatchSpy).
// Spy 会收到每个匹配到的文档（SpyMaster / MatchSpy）。
type Spy func(did uint32, weight float64)

// GetLocalMSet is Matcher::get_local_mset for a database of one or more
// local shards, without a match decider, key maker, collapser or time limit.
// GetLocalMSet 即 Matcher::get_local_mset，适用于一个或多个本地分片的数据库，
// 不带匹配决策器、键生成器、折叠器或时间限制。
func GetLocalMSet(first, maxItems uint32, wtscheme Weight, shards []ShardDB, queries []*Query, qlen uint32, rset []uint32, checkAtLeast uint32, collapseKey, collapseMax uint32, percentThreshold int, weightThreshold float64, order DocidOrder, sortKey *uint32, sortBy SortSetting, sortValReverse bool, spies []Spy, mdecider Decider, sorter func(did uint32) string, timeLimit float64) (*MSet, error) {
	if percentThreshold != 0 && (sortBy == SortVal || sortBy == SortValRel) {
		return nil, errors.New("xapian: UnimplementedError: Use of a percentage cutoff while sorting primary by value isn't currently supported")
	}
	vsrc := &shardValueSource{shards: shards}
	vsdoc := NewValueStreamDocument(vsrc)
	vsrc.vsdoc = vsdoc
	pltree := NewPostListTree(vsdoc, shards, wtscheme)
	pltree.vsrc = vsrc

	// Weight::Internal::accumulate_stats over the shards, the RSet and the
	// query's unique terms (Enquire::Internal::get_mset → prepare_match).
	// 对各分片、RSet 以及查询的唯一词项调用 Weight::Internal::accumulate_stats
	// （Enquire::Internal::get_mset → prepare_match）。
	stats := NewWeightStats()
	var unique []string
	seen := map[string]bool{}
	for _, q := range queries {
		if q != nil {
			q.collectTerms(seen, &unique)
		}
	}
	sort.Strings(unique)
	stats.QueryTerms = unique
	locals := make([]*LocalSubMatch, len(shards))
	for i, db := range shards {
		if queries[i] == nil {
			continue
		}
		l := NewLocalSubMatch(db, queries[i], qlen, wtscheme, uint32(i))
		if err := l.AccumulateStats(stats, rset); err != nil {
			return nil, err
		}
		locals[i] = l
	}
	for _, l := range locals {
		if l != nil {
			l.StartMatch(stats)
		}
	}

	postlists := make([]PostList, len(shards))
	estimates := make([]*EstimateOp, len(shards))
	totalSubqs := uint32(0)
	allNull := true
	for i, l := range locals {
		if l == nil {
			continue
		}
		plest, n, err := l.GetPostlist(pltree)
		if err != nil {
			return nil, err
		}
		if n > totalSubqs {
			totalSubqs = n
		}
		if plest.Pl != nil {
			allNull = false
		}
		if plest.Pl != nil && mdecider != nil {
			// Matcher::get_local_mset: a MatchDecider becomes a DECIDER
			// estimate node and, when the match will actually run, a
			// DeciderPostList over the shard's postlist.
			// Matcher::get_local_mset：MatchDecider 会变成一个 DECIDER 估计节点，
			// 并且在匹配真正执行时，变成覆盖该分片倒排表的 DeciderPostList。
			plest.Est = NewEstimateOp1(EstDecider, plest.Est)
			if checkAtLeast != 0 {
				plest.Pl = NewDeciderPostList(plest.Pl, plest.Est, mdecider, pltree)
			}
		}
		postlists[i] = plest.Pl
		estimates[i] = plest.Est
	}
	if allNull {
		return &MSet{First: first}, nil
	}
	sb := sortBy
	maxPossible := pltree.SetPostlists(postlists)
	percentFactor := float64(percentThreshold) / 100.0
	percentFactor -= 2.220446049250313e-16
	if maxPossible == 0.0 {
		// All the weights are zero.
		// 所有权重均为零。
		if sb == SortRel {
			sb = SortDocID
		} else if sb == SortRelVal || sb == SortValRel {
			sb = SortVal
		}
		percentThreshold = 0
		percentFactor = 0.0
	}
	if checkAtLeast == 0 {
		// Only the estimates are wanted.
		// 只需要估计值。
		pltree.DeletePostlists()
		var lb, est, ub uint32
		for i, e := range estimates {
			if e != nil {
				r := locals[i].Resolve(e)
				lb += r.Min
				est += r.Est
				ub += r.Max
			}
		}
		uncollapsedLB := lb
		if collapseMax != 0 && lb > collapseMax {
			lb = collapseMax
		}
		return &MSet{First: first, MatchesUpperBound: ub, MatchesLowerBound: lb, MatchesEstimated: est,
			UncollapsedUpperBound: ub, UncollapsedLowerBound: uncollapsedLB, UncollapsedEstimated: est, MaxPossible: maxPossible}, nil
	}
	spymaster := NewSpyMaster(spies)
	sortForward := order != Descending
	mcmp := GetMSetCmpFunction(sb, sortForward, sortValReverse)
	stopOnceFull := sortForward && len(shards) == 1 && sb == SortDocID
	proto := NewProtoMSet(first, maxItems, checkAtLeast, mcmp, sb, totalSubqs, pltree, collapseKey, collapseMax, percentThreshold, percentFactor, maxPossible, stopOnceFull, timeLimit)
	proto.SetNewMinWeight(weightThreshold)
	for {
		minWeight := proto.GetMinWeight()
		ok, err := pltree.Next(minWeight)
		if err != nil {
			return nil, err
		}
		if !ok {
			break
		}
		weight := 0.0
		calculatedWeight := sb == SortDocID
		if !calculatedWeight {
			if sb != SortVal || minWeight > 0.0 {
				weight = pltree.GetWeight()
				if weight < minWeight {
					continue
				}
				calculatedWeight = true
			}
		}
		shardDid := pltree.pl.GetDocID()
		vsdoc.SetDocument(shardDid)
		newItem := NewResult(weight, pltree.GetDocID())
		if sb != SortDocID && sb != SortRel {
			if sorter != nil {
				// new_item.set_sort_key((*sorter)(doc)): the key maker
				// sees the document at this docid.
				// new_item.set_sort_key((*sorter)(doc))：键生成器看到的是该 docid 处的文档。
				newItem.SetSortKey(sorter(pltree.GetDocID()))
			} else {
				newItem.SetSortKey(vsdoc.GetValue(*sortKey))
			}
			if proto.earlyReject(&newItem, calculatedWeight, &spymaster) {
				continue
			}
		}
		if !calculatedWeight {
			weight = pltree.GetWeight()
			newItem.SetWeight(weight)
		}
		if spymaster.Active() {
			spymaster.Call(newItem.GetDocID(), weight)
		}
		if !proto.process(newItem, vsdoc) {
			break
		}
	}
	// ~ValueStreamDocument: the value streams give their block buffers back.
	// ~ValueStreamDocument：值流归还其块缓冲区。
	vsdoc.Release()
	pltree.DeletePostlists()
	return proto.finalise(mdecider != nil, locals, estimates, maxItems), nil
}

// collectTerms gathers the query's non-empty leaf terms (gather_terms).
// collectTerms 收集查询中非空的叶词项（gather_terms）。
func (q *Query) collectTerms(seen map[string]bool, out *[]string) {
	if q.Op == QTerm && q.Term != "" && !seen[q.Term] {
		seen[q.Term] = true
		*out = append(*out, q.Term)
	}
	for _, s := range q.Sub {
		s.collectTerms(seen, out)
	}
}

// shardValueSource opens value streams on the current shard; the
// PostListTree switches it when the match moves to the next shard.
// shardValueSource 在当前分片上打开值流；当匹配移动到下一个分片时，
// PostListTree 会切换它。
type shardValueSource struct {
	shards  []ShardDB
	current int
	vsdoc   *ValueStreamDocument
}

func (s *shardValueSource) OpenValueList(slot uint32) ValueListIter {
	return s.shards[s.current].OpenValueList(slot)
}
