// Copyright (C) 2007,2008,2009,2010,2011,2013,2014,2015,2016,2017,2019 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/boolorpostlist.{h,cc} (BoolOrPostList:
// an OR of unweighted sublists kept as a min-heap by docid).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

import (
	"container/heap"
	"strings"
)

// postListAndDocID is BoolOrPostList::PostListAndDocID.
type postListAndDocID struct {
	pl  PostList
	did uint32
}

// didHeap is the plist array as a min-heap ordered by did
// (std::greater<PostListAndDocID>).
type didHeap []postListAndDocID

func (h didHeap) Len() int            { return len(h) }
func (h didHeap) Less(i, j int) bool  { return h[i].did < h[j].did }
func (h didHeap) Swap(i, j int)       { h[i], h[j] = h[j], h[i] }
func (h *didHeap) Push(x interface{}) { *h = append(*h, x.(postListAndDocID)) }
func (h *didHeap) Pop() interface{} {
	old := *h
	n := len(old)
	x := old[n-1]
	*h = old[:n-1]
	return x
}

// BoolOrPostList is class BoolOrPostList.
type BoolOrPostList struct {
	did      uint32
	plist    didHeap
	termfreq uint32
}

// NewBoolOrPostList is BoolOrPostList(pl_begin, pl_end, db_size).
func NewBoolOrPostList(plist []PostList, dbSize uint32) *BoolOrPostList {
	b := &BoolOrPostList{plist: make(didHeap, len(plist))}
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
	heap.Init(&b.plist)
	return b
}

// forAllMatches is BoolOrPostList::for_all_matches: apply f to every heap
// entry positioned on the current docid (the heap is walked as a tree).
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
func (b *BoolOrPostList) GetTermfreq() uint32 { return b.termfreq }

// GetDocID is BoolOrPostList::get_docid.
func (b *BoolOrPostList) GetDocID() uint32 { return b.did }

// GetWeight is BoolOrPostList::get_weight: always 0.
func (b *BoolOrPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 { return 0 }

// RecalcMaxWeight is BoolOrPostList::recalc_maxweight.
func (b *BoolOrPostList) RecalcMaxWeight() float64 { return 0 }

// Next is BoolOrPostList::next.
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
			heap.Pop(&b.plist)
			continue
		}
		b.plist[0].did = b.plist[0].pl.GetDocID()
		heap.Fix(&b.plist, 0)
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
	heap.Init(&b.plist)
	return nil, nil
}

// AtEnd is BoolOrPostList::at_end.
func (b *BoolOrPostList) AtEnd() bool { return false }

// GetDocIDRange is BoolOrPostList::get_docid_range: the union.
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
func (b *BoolOrPostList) GetWDF() uint32 {
	r, _ := b.forAllMatches(func(pl PostList) (uint32, error) { return pl.GetWDF(), nil })
	return r
}

// CountMatchingSubqs is BoolOrPostList::count_matching_subqs.
func (b *BoolOrPostList) CountMatchingSubqs() uint32 {
	r, _ := b.forAllMatches(func(pl PostList) (uint32, error) { return pl.CountMatchingSubqs(), nil })
	return r
}

// GatherPositionLists is BoolOrPostList::gather_position_lists.
func (b *BoolOrPostList) GatherPositionLists(orpos *OrPositionList) error {
	_, err := b.forAllMatches(func(pl PostList) (uint32, error) { return 0, pl.GatherPositionLists(orpos) })
	return err
}

// ReadPositionList is PostList::read_position_list.
func (b *BoolOrPostList) ReadPositionList() (PositionList, error) { return nil, ErrPositionsNotLeaf }

// OpenPositionList is PostList::open_position_list.
func (b *BoolOrPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// Check is the PostList default.
func (b *BoolOrPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return DefaultCheck(b, did, wMin)
}
