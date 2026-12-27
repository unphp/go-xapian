// Copyright (C) 2007,2008,2009,2010,2011,2013,2014,2015,2017,2019 Olly Betts
// Copyright (C) 2008 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/synonympostlist.{h,cc} (SynonymPostList:
// weights the combined wdf of an OP_SYNONYM / OP_ELITE_SET subtree with the
// term's own scheme).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

// SynonymPostList is class SynonymPostList.
type SynonymPostList struct {
	WrapperPostList
	wt            Weight
	wantWdf       bool
	wantWdfDocMax bool
	needsDoclen   bool
	pltree        PostListTree
}

// NewSynonymPostList is SynonymPostList(subtree, pltree, needs_doclen).
func NewSynonymPostList(subtree PostList, pltree PostListTree, needsDoclen bool) *SynonymPostList {
	return &SynonymPostList{WrapperPostList: WrapperPostList{Pl: subtree}, needsDoclen: needsDoclen, pltree: pltree}
}

// SetWeight is SynonymPostList::set_weight.
func (s *SynonymPostList) SetWeight(wt Weight) {
	s.wt = wt
	// BM25Weight::get_sumpart_needs_wdf_() is true, _needs_wdfdocmax_()
	// false; schemes are fixed to BM25/Bool in this port.
	s.wantWdf = true
	s.wantWdfDocMax = false
}

// Next is SynonymPostList::next: the threshold is handled by the parent.
func (s *SynonymPostList) Next(wMin float64) (PostList, error) { return s.WrapperPostList.Next(0.0) }

// SkipTo is SynonymPostList::skip_to.
func (s *SynonymPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	return s.WrapperPostList.SkipTo(did, 0.0)
}

// GetWeight is SynonymPostList::get_weight.
func (s *SynonymPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	var wdf uint32
	if s.wantWdf {
		wdf = s.WrapperPostList.GetWDF()
		if s.needsDoclen && wdf > docLen {
			wdf = docLen
		}
	}
	if s.wantWdfDocMax {
		if docLen == 0 {
			docLen = s.pltree.GetDoclength(s.Pl.GetDocID())
		}
		wdfDocMax = docLen
	}
	return s.wt.GetSumpart(wdf, docLen, uniqueTerms, wdfDocMax)
}

// RecalcMaxWeight is SynonymPostList::recalc_maxweight.
func (s *SynonymPostList) RecalcMaxWeight() float64 { return s.wt.GetMaxpart() }

// CountMatchingSubqs is SynonymPostList::count_matching_subqs.
func (s *SynonymPostList) CountMatchingSubqs() uint32 { return 1 }

// Description is SynonymPostList::get_description.
func (s *SynonymPostList) Description() string {
	return "SynonymPostList(" + s.Pl.Description() + ")"
}
