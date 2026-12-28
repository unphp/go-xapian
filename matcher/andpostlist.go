// Copyright (C) 1999,2000,2001 BrightStation PLC
// Copyright (C) 2002 Ananova Ltd
// Copyright (C) 2002-2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/andpostlist.{h,cc} (AndPostList:
// the children are kept in ascending term frequency and child 0 drives the
// intersection; the others are advanced with check/skip_to).
// 移植自 xapian-core 2.2.1：matcher/andpostlist.{h,cc}
// （AndPostList：子节点按词频升序保存，由子节点 0 驱动求交；
// 其余子节点用 check/skip_to 推进）。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

import (
	"sort"
	"strings"
)

// AndPostList is class AndPostList: the intersection of its children.
// AndPostList 对应 class AndPostList：其子节点的交集。
type AndPostList struct {
	did      uint32
	plist    []PostList
	maxWt    []float64
	maxTotal float64
	pltree   PLTree
	termfreq uint32
}

// NewAndPostList is AndPostList(pl_begin, pl_end, matcher): children sorted
// by ascending term frequency, term frequency estimated from the docid
// ranges.
// NewAndPostList 是 AndPostList(pl_begin, pl_end, matcher)：
// 子节点按词频升序排序，词频由 docid 范围估计得出。
func NewAndPostList(plist []PostList, pltree PLTree) *AndPostList {
	a := &AndPostList{pltree: pltree}
	a.allocate(len(plist))
	sort.SliceStable(plist, func(i, j int) bool {
		return plist[i].GetTermfreq() < plist[j].GetTermfreq()
	})
	copy(a.plist, plist)
	first, last := a.GetDocIDRange()
	if last < first {
		a.termfreq = 0
		return a
	}
	r := float64(last - first + 1)
	for i := range a.plist {
		est := a.plist[i].GetTermfreq()
		f, l := a.plist[i].GetDocIDRange()
		if l >= f {
			r *= float64(est) / float64(l-f+1)
		}
	}
	a.termfreq = uint32(r + 0.5)
	return a
}

// NewAndPostList2 is AndPostList(l, r, lmax, rmax, matcher, termfreq): the
// two-child form used when the optimiser already knows the maxima.
// NewAndPostList2 是 AndPostList(l, r, lmax, rmax, matcher, termfreq)：
// 优化器已知最大值时使用的双子节点形式。
func NewAndPostList2(l, r PostList, lmax, rmax float64, pltree PLTree, termfreq uint32) *AndPostList {
	a := &AndPostList{maxTotal: lmax + rmax, pltree: pltree, termfreq: termfreq}
	a.allocate(2)
	if l.GetTermfreq() < r.GetTermfreq() {
		l, r = r, l
		lmax, rmax = rmax, lmax
	}
	a.plist[0] = r
	a.plist[1] = l
	a.maxWt[0] = rmax
	a.maxWt[1] = lmax
	return a
}

// allocate is AndPostList::allocate_plist_and_max_wt.
// allocate 是 AndPostList::allocate_plist_and_max_wt。
func (a *AndPostList) allocate(n int) {
	a.plist = make([]PostList, n)
	a.maxWt = make([]float64, n)
}

// newMin is AndPostList::new_min.
// newMin 是 AndPostList::new_min。
func (a *AndPostList) newMin(wMin float64, n int) float64 {
	return wMin - (a.maxTotal - a.maxWt[n])
}

// nextHelper is AndPostList::next_helper.
// nextHelper 是 AndPostList::next_helper。
func (a *AndPostList) nextHelper(n int, wMin float64) error {
	res, err := a.plist[n].Next(a.newMin(wMin, n))
	if err != nil {
		return err
	}
	if res != nil {
		a.plist[n] = res
		if a.maxWt[n] > 0 {
			a.pltree.ForceRecalc()
		}
	}
	return nil
}

// skipToHelper is AndPostList::skip_to_helper.
// skipToHelper 是 AndPostList::skip_to_helper。
func (a *AndPostList) skipToHelper(n int, didMin uint32, wMin float64) error {
	res, err := a.plist[n].SkipTo(didMin, a.newMin(wMin, n))
	if err != nil {
		return err
	}
	if res != nil {
		a.plist[n] = res
		if a.maxWt[n] > 0 {
			a.pltree.ForceRecalc()
		}
	}
	return nil
}

// checkHelper is AndPostList::check_helper.
// checkHelper 是 AndPostList::check_helper。
func (a *AndPostList) checkHelper(n int, didMin uint32, wMin float64) (valid bool, err error) {
	valid, res, err := a.plist[n].Check(didMin, a.newMin(wMin, n))
	if err != nil {
		return false, err
	}
	if res != nil {
		a.plist[n] = res
		if a.maxWt[n] > 0 {
			a.pltree.ForceRecalc()
		}
	}
	return valid, nil
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 是 PostList::get_termfreq。
func (a *AndPostList) GetTermfreq() uint32 { return a.termfreq }

// GetDocID is AndPostList::get_docid.
// GetDocID 是 AndPostList::get_docid。
func (a *AndPostList) GetDocID() uint32 { return a.did }

// GetWeight is AndPostList::get_weight: the sum over the children.
// GetWeight 是 AndPostList::get_weight：各子节点权重之和。
func (a *AndPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	var result float64
	for _, pl := range a.plist {
		result += pl.GetWeight(docLen, uniqueTerms, wdfDocMax)
	}
	return result
}

// AtEnd is AndPostList::at_end.
// AtEnd 是 AndPostList::at_end。
func (a *AndPostList) AtEnd() bool { return a.did == 0 }

// RecalcMaxWeight is AndPostList::recalc_maxweight.
// RecalcMaxWeight 是 AndPostList::recalc_maxweight。
func (a *AndPostList) RecalcMaxWeight() float64 {
	a.maxTotal = 0.0
	for i := range a.plist {
		newMax := a.plist[i].RecalcMaxWeight()
		a.maxWt[i] = newMax
		a.maxTotal += newMax
	}
	return a.maxTotal
}

// findNextMatch is AndPostList::find_next_match: start from child 0's
// current document and make every other child confirm it.
// findNextMatch 是 AndPostList::find_next_match：从子节点 0 的
// 当前文档开始，让其他每个子节点确认它。
func (a *AndPostList) findNextMatch(wMin float64) (PostList, error) {
advancedPlist0:
	if a.plist[0].AtEnd() {
		a.did = 0
		return nil, nil
	}
	a.did = a.plist[0].GetDocID()
	for i := 1; i < len(a.plist); i++ {
		valid, err := a.checkHelper(i, a.did, wMin)
		if err != nil {
			return nil, err
		}
		if !valid {
			if err := a.nextHelper(0, wMin); err != nil {
				return nil, err
			}
			goto advancedPlist0
		}
		if a.plist[i].AtEnd() {
			a.did = 0
			return nil, nil
		}
		newDid := a.plist[i].GetDocID()
		if newDid != a.did {
			if err := a.skipToHelper(0, newDid, wMin); err != nil {
				return nil, err
			}
			goto advancedPlist0
		}
	}
	return nil, nil
}

// Next is AndPostList::next.
// Next 是 AndPostList::next。
func (a *AndPostList) Next(wMin float64) (PostList, error) {
	if err := a.nextHelper(0, wMin); err != nil {
		return nil, err
	}
	return a.findNextMatch(wMin)
}

// SkipTo is AndPostList::skip_to.
// SkipTo 是 AndPostList::skip_to。
func (a *AndPostList) SkipTo(didMin uint32, wMin float64) (PostList, error) {
	if err := a.skipToHelper(0, didMin, wMin); err != nil {
		return nil, err
	}
	return a.findNextMatch(wMin)
}

// GetDocIDRange is AndPostList::get_docid_range: the intersection of the
// children's ranges (first = 1, last = docid(-1) where a child says nothing).
// GetDocIDRange 是 AndPostList::get_docid_range：各子节点范围
// 的交集（first = 1，last = docid(-1)，子节点未提供范围信息时即为此值）。
func (a *AndPostList) GetDocIDRange() (first, last uint32) {
	first, last = 1, ^uint32(0)
	if len(a.plist) == 0 {
		return 1, 0
	}
	first, last = a.plist[0].GetDocIDRange()
	for i := 1; i < len(a.plist); i++ {
		f, l := a.plist[i].GetDocIDRange()
		if f > first {
			first = f
		}
		if l < last {
			last = l
		}
		if last < first {
			break
		}
	}
	return first, last
}

// Description is AndPostList::get_description.
// Description 是 AndPostList::get_description。
func (a *AndPostList) Description() string {
	var sb strings.Builder
	sb.WriteString("(")
	sb.WriteString(a.plist[0].Description())
	for _, pl := range a.plist[1:] {
		sb.WriteString(" AND ")
		sb.WriteString(pl.Description())
	}
	sb.WriteString(")")
	return sb.String()
}

// GetWDF is AndPostList::get_wdf.
// GetWDF 是 AndPostList::get_wdf。
func (a *AndPostList) GetWDF() uint32 {
	var tot uint32
	for _, pl := range a.plist {
		tot += pl.GetWDF()
	}
	return tot
}

// CountMatchingSubqs is AndPostList::count_matching_subqs.
// CountMatchingSubqs 是 AndPostList::count_matching_subqs。
func (a *AndPostList) CountMatchingSubqs() uint32 {
	var total uint32
	for _, pl := range a.plist {
		total += pl.CountMatchingSubqs()
	}
	return total
}

// GatherPositionLists is AndPostList::gather_position_lists.
// GatherPositionLists 是 AndPostList::gather_position_lists。
func (a *AndPostList) GatherPositionLists(orpos *OrPositionList) error {
	for _, pl := range a.plist {
		if err := pl.GatherPositionLists(orpos); err != nil {
			return err
		}
	}
	return nil
}

// ReadPositionList is PostList::read_position_list.
// ReadPositionList 是 PostList::read_position_list。
func (a *AndPostList) ReadPositionList() (PositionList, error) { return nil, ErrPositionsNotLeaf }

// OpenPositionList is PostList::open_position_list.
// OpenPositionList 是 PostList::open_position_list。
func (a *AndPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// Check is the PostList default (PostList::check): assume the document is
// present and move to it.
// Check 是 PostList 的默认实现（PostList::check）：
// 假定文档存在并移动到它。
func (a *AndPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return DefaultCheck(a, did, wMin)
}
