// Copyright (C) 2007,2008,2009,2010,2011,2013,2014,2015,2016,2017,2019 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/orpostlist.{h,cc} (OrPostList: a
// weighted OR of two lists which decays to AndMaybePostList or AndPostList
// as the weight threshold rises) and matcher/xorpostlist.{h,cc} (XorPostList:
// documents matched by an odd number of children).
// 移植自 xapian-core 2.2.1：matcher/orpostlist.{h,cc}（OrPostList：两个列表的
// 加权 OR，随着权重阈值升高会退化为 AndMaybePostList 或 AndPostList）以及
// matcher/xorpostlist.{h,cc}（XorPostList：被奇数个子节点匹配到的文档）。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

import "strings"

// estimateOrAssumingIndep is estimate_or_assuming_indep: the estimated size
// of a OR of two independent lists over their docid ranges.
// estimateOrAssumingIndep 即 estimate_or_assuming_indep：两个独立列表在其
// docid 范围上的 OR 的估计大小。
func estimateOrAssumingIndep(a, af, al, b, bf, bl float64) uint32 {
	if a > al-af+1.0 {
		a = al - af + 1.0
	}
	if b > bl-bf+1.0 {
		b = bl - bf + 1.0
	}
	if al < bf || bl < af {
		return uint32(a + b + 0.5)
	}
	if af > bf {
		a, b = b, a
		af, bf = bf, af
		al, bl = bl, al
	}
	if al > bl {
		bf += al - bl
		bl = al
	}
	arate := a / (al - af + 1)
	brate := b / (bl - bf + 1)
	r := arate*(bf-af) + brate*(bl-al) + (arate+brate-arate*brate)*(al-bf+1)
	return uint32(r + 0.5)
}

// OrPostList is class OrPostList.
// OrPostList 是 class OrPostList。
type OrPostList struct {
	l, r       PostList
	lDid, rDid uint32
	lMax, rMax float64
	pltree     PLTree
	termfreq   uint32
}

// NewOrPostList is OrPostList(left, right, pltree).
// NewOrPostList 即 OrPostList(left, right, pltree)。
func NewOrPostList(left, right PostList, pltree PLTree) *OrPostList {
	o := &OrPostList{l: left, r: right, pltree: pltree}
	lTfEst := left.GetTermfreq()
	rTfEst := right.GetTermfreq()
	lFirst, lLast := left.GetDocIDRange()
	rFirst, rLast := right.GetDocIDRange()
	if lLast < lFirst {
		lLast, lFirst = 0, 1
	}
	if rLast < rFirst {
		rLast, rFirst = 0, 1
	}
	o.termfreq = estimateOrAssumingIndep(float64(lTfEst), float64(lFirst), float64(lLast),
		float64(rTfEst), float64(rFirst), float64(rLast))
	return o
}

// decayToAnd is OrPostList::decay_to_and.
// decayToAnd 即 OrPostList::decay_to_and。
func (o *OrPostList) decayToAnd(did uint32, wMin float64, useCheck bool) (bool, PostList, error) {
	and := NewAndPostList2(o.l, o.r, o.lMax, o.rMax, o.pltree, o.termfreq)
	var result PostList
	var valid bool
	var err error
	if useCheck {
		valid, result, err = and.Check(did, wMin)
	} else {
		result, err = and.SkipTo(did, wMin)
	}
	if err != nil {
		return false, nil, err
	}
	if result == nil {
		result = and
	}
	o.pltree.ForceRecalc()
	return valid, result, nil
}

// decayToAndmaybe is OrPostList::decay_to_andmaybe.
// decayToAndmaybe 即 OrPostList::decay_to_andmaybe。
func (o *OrPostList) decayToAndmaybe(left, right PostList, did uint32, wMin float64, useCheck bool) (bool, PostList, error) {
	lMax, rMax := o.lMax, o.rMax
	if o.l != left {
		lMax, rMax = rMax, lMax
	}
	am := NewAndMaybePostList2(left, right, lMax, rMax, o.pltree)
	var result PostList
	var valid bool
	var err error
	if useCheck {
		valid, result, err = am.Check(did, wMin)
	} else {
		result, err = am.SkipTo(did, wMin)
	}
	if err != nil {
		return false, nil, err
	}
	if result == nil {
		result = am
	}
	o.pltree.ForceRecalc()
	return valid, result, nil
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 即 PostList::get_termfreq。
func (o *OrPostList) GetTermfreq() uint32 { return o.termfreq }

// GetDocID is OrPostList::get_docid.
// GetDocID 即 OrPostList::get_docid。
func (o *OrPostList) GetDocID() uint32 {
	if o.lDid == 0 {
		return o.rDid
	}
	if o.rDid == 0 || o.lDid < o.rDid {
		return o.lDid
	}
	return o.rDid
}

// GetWeight is OrPostList::get_weight.
// GetWeight 即 OrPostList::get_weight。
func (o *OrPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	if o.rDid == 0 || o.lDid < o.rDid {
		return o.l.GetWeight(docLen, uniqueTerms, wdfDocMax)
	}
	if o.lDid == 0 || o.lDid > o.rDid {
		return o.r.GetWeight(docLen, uniqueTerms, wdfDocMax)
	}
	return o.l.GetWeight(docLen, uniqueTerms, wdfDocMax) + o.r.GetWeight(docLen, uniqueTerms, wdfDocMax)
}

// AtEnd is OrPostList::at_end: never true (an exhausted child is pruned).
// AtEnd 即 OrPostList::at_end：永远不为真（耗尽的子列表会被剪除）。
func (o *OrPostList) AtEnd() bool { return false }

// RecalcMaxWeight is OrPostList::recalc_maxweight.
// RecalcMaxWeight 即 OrPostList::recalc_maxweight。
func (o *OrPostList) RecalcMaxWeight() float64 {
	o.lMax = o.l.RecalcMaxWeight()
	o.rMax = o.r.RecalcMaxWeight()
	return o.lMax + o.rMax
}

// Next is OrPostList::next.
// Next 即 OrPostList::next。
func (o *OrPostList) Next(wMin float64) (PostList, error) {
	if wMin > o.lMax {
		if wMin > o.rMax {
			var did uint32
			if o.lDid == o.rDid || o.rDid == 0 {
				did = o.lDid + 1
			} else if o.lDid == 0 {
				did = o.rDid + 1
			} else {
				did = maxU32(o.lDid, o.rDid)
			}
			_, res, err := o.decayToAnd(did, wMin, false)
			return res, err
		}
		var did uint32
		if o.rDid == 0 {
			did = o.lDid + 1
		} else if o.lDid-1 >= o.rDid-1 {
			did = o.rDid + 1
		} else {
			did = o.rDid
		}
		_, res, err := o.decayToAndmaybe(o.r, o.l, did, wMin, false)
		return res, err
	}
	if wMin > o.rMax {
		var did uint32
		if o.lDid == 0 {
			did = o.rDid + 1
		} else if o.rDid-1 >= o.lDid-1 {
			did = o.lDid + 1
		} else {
			did = o.lDid
		}
		_, res, err := o.decayToAndmaybe(o.l, o.r, did, wMin, false)
		return res, err
	}
	advanceL := o.lDid <= o.rDid
	advanceR := o.lDid >= o.rDid
	if advanceL {
		result, err := o.l.Next(wMin - o.rMax)
		if err != nil {
			return nil, err
		}
		if result != nil {
			o.l = result
		}
	}
	if advanceR {
		result, err := o.r.Next(wMin - o.lMax)
		if err != nil {
			return nil, err
		}
		if result != nil {
			o.r = result
		}
	}
	if advanceL && o.l.AtEnd() {
		result := o.r
		o.pltree.ForceRecalc()
		return result, nil
	}
	if advanceR && o.r.AtEnd() {
		result := o.l
		o.pltree.ForceRecalc()
		return result, nil
	}
	if advanceL {
		o.lDid = o.l.GetDocID()
	}
	if advanceR {
		o.rDid = o.r.GetDocID()
	}
	return nil, nil
}

// SkipTo is OrPostList::skip_to.
// SkipTo 即 OrPostList::skip_to。
func (o *OrPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	advanceL := did > o.lDid
	advanceR := did > o.rDid
	if !advanceL && !advanceR {
		return nil, nil
	}
	if wMin > o.lMax {
		if wMin > o.rMax {
			_, res, err := o.decayToAnd(did, wMin, false)
			return res, err
		}
		_, res, err := o.decayToAndmaybe(o.r, o.l, did, wMin, false)
		return res, err
	}
	if wMin > o.rMax {
		_, res, err := o.decayToAndmaybe(o.l, o.r, did, wMin, false)
		return res, err
	}
	if advanceL {
		result, err := o.l.SkipTo(did, wMin-o.rMax)
		if err != nil {
			return nil, err
		}
		if result != nil {
			o.l = result
		}
	}
	if advanceR {
		result, err := o.r.SkipTo(did, wMin-o.lMax)
		if err != nil {
			return nil, err
		}
		if result != nil {
			o.r = result
		}
	}
	if advanceL && o.l.AtEnd() {
		result := o.r
		o.pltree.ForceRecalc()
		return result, nil
	}
	if advanceR && o.r.AtEnd() {
		result := o.l
		o.pltree.ForceRecalc()
		return result, nil
	}
	if advanceL {
		o.lDid = o.l.GetDocID()
	}
	if advanceR {
		o.rDid = o.r.GetDocID()
	}
	return nil, nil
}

// Check is OrPostList::check.
// Check 即 OrPostList::check。
func (o *OrPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	advanceL := did > o.lDid
	advanceR := did > o.rDid
	if !advanceL && !advanceR {
		return true, nil, nil
	}
	if wMin > o.lMax {
		if wMin > o.rMax {
			return o.decayToAnd(did, wMin, true)
		}
		return o.decayToAndmaybe(o.r, o.l, did, wMin, true)
	}
	if wMin > o.rMax {
		return o.decayToAndmaybe(o.l, o.r, did, wMin, true)
	}
	lValid := true
	if advanceL {
		v, result, err := o.l.Check(did, wMin-o.rMax)
		if err != nil {
			return false, nil, err
		}
		lValid = v
		if result != nil {
			o.l = result
		} else if !lValid {
			o.lDid = 0
			advanceL = false
		}
	}
	rValid := true
	if advanceR {
		v, result, err := o.r.Check(did, wMin-o.lMax)
		if err != nil {
			return false, nil, err
		}
		rValid = v
		if result != nil {
			o.r = result
		} else if !rValid {
			o.rDid = 0
			advanceR = false
		}
	}
	if advanceL && o.l.AtEnd() {
		result := o.r
		o.pltree.ForceRecalc()
		return rValid, result, nil
	}
	if advanceR && o.r.AtEnd() {
		result := o.l
		o.pltree.ForceRecalc()
		return lValid, result, nil
	}
	if advanceL {
		o.lDid = o.l.GetDocID()
	}
	if advanceR {
		o.rDid = o.r.GetDocID()
	}
	valid := (o.lDid == did || o.rDid == did) || (o.lDid != 0 && o.rDid != 0)
	return valid, nil, nil
}

// GetDocIDRange is OrPostList::get_docid_range: the union.
// GetDocIDRange 即 OrPostList::get_docid_range：取并集。
func (o *OrPostList) GetDocIDRange() (first, last uint32) {
	first, last = o.l.GetDocIDRange()
	f, l := o.r.GetDocIDRange()
	if f < first {
		first = f
	}
	if l > last {
		last = l
	}
	return first, last
}

// Description is OrPostList::get_description.
// Description 即 OrPostList::get_description。
func (o *OrPostList) Description() string {
	return "(" + o.l.Description() + " OR " + o.r.Description() + ")"
}

// GetWDF is OrPostList::get_wdf.
// GetWDF 即 OrPostList::get_wdf。
func (o *OrPostList) GetWDF() uint32 {
	if o.rDid == 0 || o.lDid < o.rDid {
		return o.l.GetWDF()
	}
	if o.lDid == 0 || o.lDid > o.rDid {
		return o.r.GetWDF()
	}
	return o.l.GetWDF() + o.r.GetWDF()
}

// CountMatchingSubqs is OrPostList::count_matching_subqs.
// CountMatchingSubqs 即 OrPostList::count_matching_subqs。
func (o *OrPostList) CountMatchingSubqs() uint32 {
	if o.rDid == 0 || o.lDid < o.rDid {
		return o.l.CountMatchingSubqs()
	}
	if o.lDid == 0 || o.lDid > o.rDid {
		return o.r.CountMatchingSubqs()
	}
	return o.l.CountMatchingSubqs() + o.r.CountMatchingSubqs()
}

// GatherPositionLists is OrPostList::gather_position_lists.
// GatherPositionLists 即 OrPostList::gather_position_lists。
func (o *OrPostList) GatherPositionLists(orpos *OrPositionList) error {
	if o.rDid == 0 || o.lDid < o.rDid {
		return o.l.GatherPositionLists(orpos)
	}
	if o.lDid == 0 || o.lDid > o.rDid {
		return o.r.GatherPositionLists(orpos)
	}
	if err := o.l.GatherPositionLists(orpos); err != nil {
		return err
	}
	return o.r.GatherPositionLists(orpos)
}

// ReadPositionList is PostList::read_position_list.
// ReadPositionList 即 PostList::read_position_list。
func (o *OrPostList) ReadPositionList() (PositionList, error) { return nil, ErrPositionsNotLeaf }

// OpenPositionList is PostList::open_position_list.
// OpenPositionList 即 PostList::open_position_list。
func (o *OrPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// XorPostList is class XorPostList.
// XorPostList 是 class XorPostList。
type XorPostList struct {
	did      uint32
	plist    []PostList
	pltree   PLTree
	termfreq uint32
}

// NewXorPostList is XorPostList(pl_begin, pl_end, matcher, db_size).
// NewXorPostList 即 XorPostList(pl_begin, pl_end, matcher, db_size)。
func NewXorPostList(plist []PostList, pltree PLTree, dbSize uint32) *XorPostList {
	x := &XorPostList{plist: append([]PostList{}, plist...), pltree: pltree}
	scale := 1.0 / float64(dbSize)
	pEst := float64(plist[0].GetTermfreq()) * scale
	for i := 1; i < len(plist); i++ {
		pI := float64(plist[i].GetTermfreq()) * scale
		pEst += pI - 2.0*pEst*pI
	}
	x.termfreq = uint32(pEst*float64(dbSize) + 0.5)
	return x
}

// eraseSublist is XorPostList::erase_sublist.
// eraseSublist 即 XorPostList::erase_sublist。
func (x *XorPostList) eraseSublist(i int) {
	x.plist = append(x.plist[:i], x.plist[i+1:]...)
	x.pltree.ForceRecalc()
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 即 PostList::get_termfreq。
func (x *XorPostList) GetTermfreq() uint32 { return x.termfreq }

// GetDocID is XorPostList::get_docid.
// GetDocID 即 XorPostList::get_docid。
func (x *XorPostList) GetDocID() uint32 { return x.did }

// GetWeight is XorPostList::get_weight.
// GetWeight 即 XorPostList::get_weight。
func (x *XorPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	var result float64
	for _, pl := range x.plist {
		if pl.GetDocID() == x.did {
			result += pl.GetWeight(docLen, uniqueTerms, wdfDocMax)
		}
	}
	return result
}

// AtEnd is XorPostList::at_end.
// AtEnd 即 XorPostList::at_end。
func (x *XorPostList) AtEnd() bool { return x.did == 0 }

// RecalcMaxWeight is XorPostList::recalc_maxweight: with an even number of
// children at most all but the weakest can match together.
// RecalcMaxWeight 即 XorPostList::recalc_maxweight：子节点数为偶数时，至多
// 除最弱的一个之外的所有子节点可以同时匹配。
func (x *XorPostList) RecalcMaxWeight() float64 {
	maxTotal := x.plist[0].RecalcMaxWeight()
	minMax := maxTotal
	for _, pl := range x.plist[1:] {
		newMax := pl.RecalcMaxWeight()
		if newMax < minMax {
			minMax = newMax
		}
		maxTotal += newMax
	}
	if len(x.plist)&1 == 0 {
		maxTotal -= minMax
	}
	return maxTotal
}

// ReadPositionList is XorPostList::read_position_list.
// ReadPositionList 即 XorPostList::read_position_list。
func (x *XorPostList) ReadPositionList() (PositionList, error) { return nil, nil }

// OpenPositionList is PostList::open_position_list.
// OpenPositionList 即 PostList::open_position_list。
func (x *XorPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// Next is XorPostList::next.
// Next 即 XorPostList::next。
func (x *XorPostList) Next(wMin float64) (PostList, error) {
	oldDid := x.did
	x.did = 0
	matchingCount := 0
	for i := 0; i < len(x.plist); i++ {
		if oldDid == 0 || x.plist[i].GetDocID() <= oldDid {
			res, err := x.plist[i].Next(0)
			if err != nil {
				return nil, err
			}
			if res != nil {
				x.plist[i] = res
				x.pltree.ForceRecalc()
			}
			if x.plist[i].AtEnd() {
				x.eraseSublist(i)
				i--
				continue
			}
		}
		newDid := x.plist[i].GetDocID()
		if x.did == 0 || newDid < x.did {
			x.did = newDid
			matchingCount = 1
		} else if newDid == x.did {
			matchingCount++
		}
	}
	if len(x.plist) == 1 {
		last := x.plist[0]
		x.plist = nil
		return last, nil
	}
	if x.did == 0 {
		return nil, nil
	}
	if matchingCount&1 != 0 {
		return nil, nil
	}
	return x.Next(wMin)
}

// SkipTo is XorPostList::skip_to.
// SkipTo 即 XorPostList::skip_to。
func (x *XorPostList) SkipTo(didMin uint32, wMin float64) (PostList, error) {
	oldDid := x.did
	x.did = 0
	matchingCount := 0
	for i := 0; i < len(x.plist); i++ {
		if oldDid == 0 || x.plist[i].GetDocID() < didMin {
			res, err := x.plist[i].SkipTo(didMin, 0)
			if err != nil {
				return nil, err
			}
			if res != nil {
				x.plist[i] = res
				x.pltree.ForceRecalc()
			}
			if x.plist[i].AtEnd() {
				x.eraseSublist(i)
				i--
				continue
			}
		}
		newDid := x.plist[i].GetDocID()
		if x.did == 0 || newDid < x.did {
			x.did = newDid
			matchingCount = 1
		} else if newDid == x.did {
			matchingCount++
		}
	}
	if len(x.plist) == 1 {
		last := x.plist[0]
		x.plist = nil
		return last, nil
	}
	if x.did == 0 {
		return nil, nil
	}
	if matchingCount&1 != 0 {
		return nil, nil
	}
	return x.Next(wMin)
}

// GetDocIDRange is XorPostList::get_docid_range: the union.
// GetDocIDRange 即 XorPostList::get_docid_range：取并集。
func (x *XorPostList) GetDocIDRange() (first, last uint32) {
	first, last = x.plist[0].GetDocIDRange()
	for _, pl := range x.plist[1:] {
		f, l := pl.GetDocIDRange()
		if f < first {
			first = f
		}
		if l > last {
			last = l
		}
	}
	return first, last
}

// Description is XorPostList::get_description.
// Description 即 XorPostList::get_description。
func (x *XorPostList) Description() string {
	var sb strings.Builder
	sb.WriteString("(")
	sb.WriteString(x.plist[0].Description())
	for _, pl := range x.plist[1:] {
		sb.WriteString(" XOR ")
		sb.WriteString(pl.Description())
	}
	sb.WriteString(")")
	return sb.String()
}

// GetWDF is XorPostList::get_wdf.
// GetWDF 即 XorPostList::get_wdf。
func (x *XorPostList) GetWDF() uint32 {
	var tot uint32
	for _, pl := range x.plist {
		if pl.GetDocID() == x.did {
			tot += pl.GetWDF()
		}
	}
	return tot
}

// CountMatchingSubqs is XorPostList::count_matching_subqs.
// CountMatchingSubqs 即 XorPostList::count_matching_subqs。
func (x *XorPostList) CountMatchingSubqs() uint32 {
	var total uint32
	for _, pl := range x.plist {
		if pl.GetDocID() == x.did {
			total += pl.CountMatchingSubqs()
		}
	}
	return total
}

// GatherPositionLists is PostList::gather_position_lists (not reached).
// GatherPositionLists 即 PostList::gather_position_lists（不会走到）。
func (x *XorPostList) GatherPositionLists(orpos *OrPositionList) error { return ErrPositionsNotLeaf }

// Check is the PostList default.
// Check 是 PostList 的默认实现。
func (x *XorPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return DefaultCheck(x, did, wMin)
}
