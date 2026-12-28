// Copyright (C) 2007,2008,2009,2010,2011,2013,2014,2015,2016,2017,2019 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/boolorpostlist.{h,cc} (BoolOrPostList:
// an OR of unweighted sublists kept as a min-heap by docid).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：matcher/boolorpostlist.{h,cc}（BoolOrPostList：
// 以 docid 为键用最小堆维护的无权重子列表 OR）。

package matcher

import (
	"strings"
)

// postListAndDocID is BoolOrPostList::PostListAndDocID.
// postListAndDocID 是 BoolOrPostList::PostListAndDocID。
type postListAndDocID struct {
	pl  PostList
	did uint32
}

// BoolOrPostList is class BoolOrPostList.
// BoolOrPostList 对应 class BoolOrPostList。
type BoolOrPostList struct {
	did      uint32
	plist    []postListAndDocID
	termfreq uint32
}

// NewBoolOrPostList is BoolOrPostList(pl_begin, pl_end, db_size).
// NewBoolOrPostList 对应 BoolOrPostList(pl_begin, pl_end, db_size)。
func NewBoolOrPostList(plist []PostList, dbSize uint32) *BoolOrPostList {
	b := &BoolOrPostList{plist: make([]postListAndDocID, len(plist))}
	scale := 1.0 / float64(dbSize)
	pEst := float64(plist[0].GetTermfreq()) * scale
	for i := 1; i < len(plist); i++ {
		pI := float64(plist[i].GetTermfreq()) * scale
		pEst += pI - pEst*pI
	}
	b.termfreq = uint32(pEst*float64(dbSize) + 0.5)
	for i, pl := range plist {
		b.plist[i] = postListAndDocID{pl: pl}
	}
	heapMakeDid(b.plist)
	return b
}

// forAllMatches is BoolOrPostList::for_all_matches: apply f to every heap
// entry positioned on the current docid (the heap is walked as a tree).
// forAllMatches 是 BoolOrPostList::for_all_matches：对堆中每个位于当前
// docid 的表项应用 f（堆按树的方式遍历）。
func (b *BoolOrPostList) forAllMatches(f func(PostList) (uint32, error)) (uint32, error) {
	i := 0
	var result uint32
	for {
		r, err := f(b.plist[i].pl)
		if err != nil {
			return 0, err
		}
		result += r
		j := 2*i + 2
		if j < len(b.plist) && b.plist[j].did == b.did {
			i = j
			continue
		}
		j--
		if j < len(b.plist) && b.plist[j].did == b.did {
			i = j
			continue
		}
	tryLeft:
		if i < 2 {
			break
		}
		if i&1 == 0 && b.plist[i-1].did == b.did {
			i--
			continue
		}
		i = (i - 1) / 2
		goto tryLeft
	}
	return result, nil
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 是 PostList::get_termfreq。
func (b *BoolOrPostList) GetTermfreq() uint32 { return b.termfreq }

// GetDocID is BoolOrPostList::get_docid.
// GetDocID 是 BoolOrPostList::get_docid。
func (b *BoolOrPostList) GetDocID() uint32 { return b.did }

// GetWeight is BoolOrPostList::get_weight: always 0.
// GetWeight 是 BoolOrPostList::get_weight：始终为 0。
func (b *BoolOrPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 { return 0 }

// RecalcMaxWeight is BoolOrPostList::recalc_maxweight.
// RecalcMaxWeight 是 BoolOrPostList::recalc_maxweight。
func (b *BoolOrPostList) RecalcMaxWeight() float64 { return 0 }

// Next is BoolOrPostList::next.
// Next 是 BoolOrPostList::next。
func (b *BoolOrPostList) Next(wMin float64) (PostList, error) {
	for b.plist[0].did == b.did {
		res, err := b.plist[0].pl.Next(0)
		if err != nil {
			return nil, err
		}
		if res != nil {
			b.plist[0].pl = res
		}
		if b.plist[0].pl.AtEnd() {
			if len(b.plist) == 1 {
				last := b.plist[0].pl
				b.plist = b.plist[:0]
				return last, nil
			}
			// Heap::pop moves the finished list to the end; it is dropped
			// below (delete plist[--n_kids].pl).
			// Heap::pop 把已完成的列表移到末尾；它在下面被丢弃
			// （delete plist[--n_kids].pl）。
			heapPopDid(b.plist)
			b.plist = b.plist[:len(b.plist)-1]
			continue
		}
		b.plist[0].did = b.plist[0].pl.GetDocID()
		heapReplaceDid(b.plist)
	}
	if len(b.plist) == 1 {
		last := b.plist[0].pl
		b.plist = b.plist[:0]
		return last, nil
	}
	b.did = b.plist[0].did
	return nil, nil
}

// SkipTo is BoolOrPostList::skip_to.
// SkipTo 是 BoolOrPostList::skip_to。
func (b *BoolOrPostList) SkipTo(didMin uint32, wMin float64) (PostList, error) {
	if didMin <= b.did {
		return nil, nil
	}
	b.did = ^uint32(0)
	j := 0
	for i := 0; i < len(b.plist); i++ {
		if b.plist[i].did < didMin {
			res, err := b.plist[i].pl.SkipTo(didMin, 0)
			if err != nil {
				return nil, err
			}
			if res != nil {
				b.plist[j].pl = res
			} else {
				b.plist[j].pl = b.plist[i].pl
			}
			if b.plist[j].pl.AtEnd() {
				if j == 0 && i == len(b.plist)-1 {
					last := b.plist[j].pl
					b.plist = b.plist[:0]
					return last, nil
				}
				continue
			}
			b.plist[j].did = b.plist[j].pl.GetDocID()
		} else if j != i {
			b.plist[j] = b.plist[i]
		}
		if b.plist[j].did < b.did {
			b.did = b.plist[j].did
		}
		j++
	}
	b.plist = b.plist[:j]
	if len(b.plist) == 1 {
		last := b.plist[0].pl
		b.plist = b.plist[:0]
		return last, nil
	}
	heapMakeDid(b.plist)
	return nil, nil
}

// AtEnd is BoolOrPostList::at_end.
// AtEnd 是 BoolOrPostList::at_end。
func (b *BoolOrPostList) AtEnd() bool { return false }

// GetDocIDRange is BoolOrPostList::get_docid_range: the union.
// GetDocIDRange 是 BoolOrPostList::get_docid_range：取并集。
func (b *BoolOrPostList) GetDocIDRange() (first, last uint32) {
	first, last = b.plist[0].pl.GetDocIDRange()
	for _, e := range b.plist[1:] {
		f, l := e.pl.GetDocIDRange()
		if f < first {
			first = f
		}
		if l > last {
			last = l
		}
	}
	return first, last
}

// Description is BoolOrPostList::get_description.
// Description 是 BoolOrPostList::get_description。
func (b *BoolOrPostList) Description() string {
	var sb strings.Builder
	sb.WriteString("BoolOrPostList(")
	sb.WriteString(b.plist[0].pl.Description())
	for _, e := range b.plist[1:] {
		sb.WriteString(", ")
		sb.WriteString(e.pl.Description())
	}
	sb.WriteString(")")
	return sb.String()
}

// GetWDF is BoolOrPostList::get_wdf.
// GetWDF 是 BoolOrPostList::get_wdf。
func (b *BoolOrPostList) GetWDF() uint32 {
	r, _ := b.forAllMatches(func(pl PostList) (uint32, error) { return pl.GetWDF(), nil })
	return r
}

// CountMatchingSubqs is BoolOrPostList::count_matching_subqs.
// CountMatchingSubqs 是 BoolOrPostList::count_matching_subqs。
func (b *BoolOrPostList) CountMatchingSubqs() uint32 {
	r, _ := b.forAllMatches(func(pl PostList) (uint32, error) { return pl.CountMatchingSubqs(), nil })
	return r
}

// GatherPositionLists is BoolOrPostList::gather_position_lists.
// GatherPositionLists 是 BoolOrPostList::gather_position_lists。
func (b *BoolOrPostList) GatherPositionLists(orpos *OrPositionList) error {
	_, err := b.forAllMatches(func(pl PostList) (uint32, error) { return 0, pl.GatherPositionLists(orpos) })
	return err
}

// ReadPositionList is PostList::read_position_list.
// ReadPositionList 是 PostList::read_position_list。
func (b *BoolOrPostList) ReadPositionList() (PositionList, error) { return nil, ErrPositionsNotLeaf }

// OpenPositionList is PostList::open_position_list.
// OpenPositionList 是 PostList::open_position_list。
func (b *BoolOrPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// Check is the PostList default.
// Check 是 PostList 的默认实现。
func (b *BoolOrPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return DefaultCheck(b, did, wMin)
}
