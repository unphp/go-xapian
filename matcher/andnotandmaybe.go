// Copyright (C) 1999,2000,2001 BrightStation PLC
// Copyright (C) 2002 Ananova Ltd
// Copyright (C) 2002-2024 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/andnotpostlist.{h,cc} (AndNotPostList:
// left AND NOT right, the right side only consulted through check()) and
// matcher/andmaybepostlist.{h,cc} (AndMaybePostList: left AND MAYBE right,
// decaying to AndPostList once the threshold forces it).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

// AndNotPostList is class AndNotPostList.
type AndNotPostList struct {
	WrapperPostList
	r    PostList
	rDid uint32
	// termfreq overrides the wrapper's (the left list's) value.
	freq uint32
}

// NewAndNotPostList is AndNotPostList(left, right, db_size).
func NewAndNotPostList(left, right PostList, dbSize uint32) *AndNotPostList {
	result := float64(left.GetTermfreq())
	result = result * (float64(dbSize) - float64(right.GetTermfreq())) / float64(dbSize)
	return &AndNotPostList{WrapperPostList: WrapperPostList{Pl: left}, r: right, freq: uint32(result + 0.5)}
}

// GetTermfreq is the estimated term frequency.
func (a *AndNotPostList) GetTermfreq() uint32 { return a.freq }

// Next is AndNotPostList::next.
func (a *AndNotPostList) Next(wMin float64) (PostList, error) {
	for {
		result, err := a.Pl.Next(wMin)
		if err != nil {
			return nil, err
		}
		if result != nil {
			a.Pl = result
		}
		if a.Pl.AtEnd() {
			result = a.Pl
			a.Pl = (*EmptyPostList)(nil)
			return result, nil
		}
		lDid := a.Pl.GetDocID()
		if lDid > a.rDid {
			rValid, res, err := a.r.Check(lDid, 0)
			if err != nil {
				return nil, err
			}
			if res != nil {
				a.r = res
			}
			if !rValid {
				return nil, nil
			}
			if a.r.AtEnd() {
				result = a.Pl
				a.Pl = (*EmptyPostList)(nil)
				return result, nil
			}
			a.rDid = a.r.GetDocID()
		}
		if lDid < a.rDid {
			break
		}
	}
	return nil, nil
}

// SkipTo is AndNotPostList::skip_to.
func (a *AndNotPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	result, err := a.Pl.SkipTo(did, wMin)
	if err != nil {
		return nil, err
	}
	if result != nil {
		a.Pl = result
	}
	if a.Pl.AtEnd() {
		result = a.Pl
		a.Pl = (*EmptyPostList)(nil)
		return result, nil
	}
	lDid := a.Pl.GetDocID()
	if lDid > a.rDid {
		rValid, res, err := a.r.Check(lDid, 0)
		if err != nil {
			return nil, err
		}
		if res != nil {
			a.r = res
		}
		if !rValid {
			return nil, nil
		}
		if a.r.AtEnd() {
			result = a.Pl
			a.Pl = (*EmptyPostList)(nil)
			return result, nil
		}
		a.rDid = a.r.GetDocID()
	}
	if lDid == a.rDid {
		return a.Next(wMin)
	}
	return nil, nil
}

// Check is AndNotPostList::check.
func (a *AndNotPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	valid, result, err := a.Pl.Check(did, wMin)
	if err != nil {
		return false, nil, err
	}
	if result != nil {
		a.Pl = result
	}
	if valid {
		if a.Pl.AtEnd() {
			result = a.Pl
			a.Pl = (*EmptyPostList)(nil)
			return true, result, nil
		}
		lDid := a.Pl.GetDocID()
		if lDid > a.rDid {
			rValid, res, err := a.r.Check(lDid, 0)
			if err != nil {
				return false, nil, err
			}
			if res != nil {
				a.r = res
			}
			if !rValid {
				return false, nil, nil
			}
			if a.r.AtEnd() {
				result = a.Pl
				a.Pl = (*EmptyPostList)(nil)
				return true, result, nil
			}
			a.rDid = a.r.GetDocID()
		}
		if lDid == a.rDid {
			valid = false
		}
	}
	return valid, nil, nil
}

// Description is AndNotPostList::get_description.
func (a *AndNotPostList) Description() string {
	return "AndNotPostList(" + a.Pl.Description() + " AndNot " + a.r.Description() + ")"
}

// AndMaybePostList is class AndMaybePostList.
type AndMaybePostList struct {
	WrapperPostList
	r      PostList
	plDid  uint32
	rDid   uint32
	plMax  float64
	rMax   float64
	pltree PostListTree
}

// NewAndMaybePostList is AndMaybePostList(left, right, pltree).
func NewAndMaybePostList(left, right PostList, pltree PostListTree) *AndMaybePostList {
	return &AndMaybePostList{WrapperPostList: WrapperPostList{Pl: left}, r: right, pltree: pltree}
}

// NewAndMaybePostList2 is AndMaybePostList(left, right, lmax, rmax, pltree).
func NewAndMaybePostList2(left, right PostList, lmax, rmax float64, pltree PostListTree) *AndMaybePostList {
	return &AndMaybePostList{WrapperPostList: WrapperPostList{Pl: left}, r: right, plMax: lmax, rMax: rmax, pltree: pltree}
}

// maybeMatches is AndMaybePostList::maybe_matches.
func (a *AndMaybePostList) maybeMatches() bool { return a.plDid == a.rDid }

// decayToAnd is AndMaybePostList::decay_to_and: once the threshold exceeds
// what the left side alone can reach, the right side becomes mandatory.
func (a *AndMaybePostList) decayToAnd(did uint32, wMin float64, useCheck bool) (bool, PostList, error) {
	and := NewAndPostList2(a.Pl, a.r, a.plMax, a.rMax, a.pltree, a.GetTermfreq())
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
	a.pltree.ForceRecalc()
	return valid, result, nil
}

// GetDocID is AndMaybePostList::get_docid.
func (a *AndMaybePostList) GetDocID() uint32 { return a.plDid }

// GetWeight is AndMaybePostList::get_weight.
func (a *AndMaybePostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	res := a.Pl.GetWeight(docLen, uniqueTerms, wdfDocMax)
	if a.maybeMatches() {
		res += a.r.GetWeight(docLen, uniqueTerms, wdfDocMax)
	}
	return res
}

// RecalcMaxWeight is AndMaybePostList::recalc_maxweight.
func (a *AndMaybePostList) RecalcMaxWeight() float64 {
	a.plMax = a.Pl.RecalcMaxWeight()
	a.rMax = a.r.RecalcMaxWeight()
	return a.plMax + a.rMax
}

// Next is AndMaybePostList::next.
func (a *AndMaybePostList) Next(wMin float64) (PostList, error) {
	if wMin > a.plMax {
		_, res, err := a.decayToAnd(maxU32(a.plDid, a.rDid)+1, wMin, false)
		return res, err
	}
	result, err := a.Pl.Next(wMin - a.rMax)
	if err != nil {
		return nil, err
	}
	if result != nil {
		a.Pl = result
	}
	if a.Pl.AtEnd() {
		result = a.Pl
		a.Pl = (*EmptyPostList)(nil)
		a.pltree.ForceRecalc()
		return result, nil
	}
	a.plDid = a.Pl.GetDocID()
	if a.plDid > a.rDid {
		rValid, res, err := a.r.Check(a.plDid, wMin-a.plMax)
		if err != nil {
			return nil, err
		}
		if res != nil {
			a.r = res
		}
		if !rValid {
			return nil, nil
		}
		if a.r.AtEnd() {
			result = a.Pl
			a.Pl = (*EmptyPostList)(nil)
			a.pltree.ForceRecalc()
			return result, nil
		}
		a.rDid = a.r.GetDocID()
	}
	return nil, nil
}

// SkipTo is AndMaybePostList::skip_to.
func (a *AndMaybePostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	if did < a.plDid {
		return nil, nil
	}
	if wMin > a.plMax {
		_, res, err := a.decayToAnd(maxU32(did, a.rDid), wMin, false)
		return res, err
	}
	result, err := a.Pl.SkipTo(did, wMin-a.rMax)
	if err != nil {
		return nil, err
	}
	if result != nil {
		a.Pl = result
	}
	if a.Pl.AtEnd() {
		result = a.Pl
		a.Pl = (*EmptyPostList)(nil)
		a.pltree.ForceRecalc()
		return result, nil
	}
	a.plDid = a.Pl.GetDocID()
	if a.plDid > a.rDid {
		rValid, res, err := a.r.Check(a.plDid, 0)
		if err != nil {
			return nil, err
		}
		if res != nil {
			a.r = res
		}
		if !rValid {
			return nil, nil
		}
		if a.r.AtEnd() {
			result = a.Pl
			a.Pl = (*EmptyPostList)(nil)
			a.pltree.ForceRecalc()
			return result, nil
		}
		a.rDid = a.r.GetDocID()
	}
	return nil, nil
}

// Check is AndMaybePostList::check.
func (a *AndMaybePostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	if wMin > a.plMax {
		return a.decayToAnd(maxU32(did, maxU32(a.plDid, a.rDid)), wMin, true)
	}
	valid, result, err := a.Pl.Check(did, wMin-a.rMax)
	if err != nil {
		return false, nil, err
	}
	if result != nil {
		a.Pl = result
	}
	if valid {
		if a.Pl.AtEnd() {
			result = a.Pl
			a.Pl = (*EmptyPostList)(nil)
			a.pltree.ForceRecalc()
			return true, result, nil
		}
		a.plDid = a.Pl.GetDocID()
		if a.plDid > a.rDid {
			rValid, res, err := a.r.Check(a.plDid, 0)
			if err != nil {
				return false, nil, err
			}
			if res != nil {
				a.r = res
			}
			if !rValid {
				return false, nil, nil
			}
			if a.r.AtEnd() {
				result = a.Pl
				a.Pl = (*EmptyPostList)(nil)
				a.pltree.ForceRecalc()
				return true, result, nil
			}
			a.rDid = a.r.GetDocID()
		}
	}
	return valid, nil, nil
}

// Description is AndMaybePostList::get_description.
func (a *AndMaybePostList) Description() string {
	return "AndMaybePostList(" + a.Pl.Description() + ", " + a.r.Description() + ")"
}

// GetWDF is AndMaybePostList::get_wdf.
func (a *AndMaybePostList) GetWDF() uint32 {
	res := a.Pl.GetWDF()
	if a.maybeMatches() {
		res += a.r.GetWDF()
	}
	return res
}

// CountMatchingSubqs is AndMaybePostList::count_matching_subqs.
func (a *AndMaybePostList) CountMatchingSubqs() uint32 {
	res := a.Pl.CountMatchingSubqs()
	if a.maybeMatches() {
		res += a.r.CountMatchingSubqs()
	}
	return res
}

// GatherPositionLists is AndMaybePostList::gather_position_lists.
func (a *AndMaybePostList) GatherPositionLists(orpos *OrPositionList) error {
	if err := a.Pl.GatherPositionLists(orpos); err != nil {
		return err
	}
	if a.maybeMatches() {
		return a.r.GatherPositionLists(orpos)
	}
	return nil
}
