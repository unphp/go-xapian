// Copyright (C) 2007,2009,2011 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/deciderpostlist.{h,cc} (class
// DeciderPostList: a SelectPostList over a Xapian::MatchDecider).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

// Decider is Xapian::MatchDecider: operator()(const Xapian::Document&)
// at the document's docid (the document is the value stream's, as in
// DeciderPostList::test_doc).
type Decider func(did uint32) bool

// DeciderPostList is class DeciderPostList.
type DeciderPostList struct {
	SelectPostList
	decider Decider
}

// NewDeciderPostList is DeciderPostList(pl, estimate_op, decider, vsdoc,
// pltree).
func NewDeciderPostList(pl PostList, estimateOp *EstimateOp, decider Decider, pltree PLTree) *DeciderPostList {
	d := &DeciderPostList{decider: decider}
	d.SelectPostList = *NewSelectPostList(pl, estimateOp, pltree, d.testDoc)
	d.reportOnDelete = true
	return d
}

// testDoc is DeciderPostList::test_doc.
func (d *DeciderPostList) testDoc() bool {
	// SelectPostList::vet counts the accept/reject.
	return d.decider(d.Pl.GetDocID())
}

// Description is DeciderPostList::get_description.
func (d *DeciderPostList) Description() string { return "DeciderPostList(" + d.Pl.Description() + ")" }
