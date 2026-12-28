// Copyright (C) 2007,2009,2011 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/deciderpostlist.{h,cc} (class
// DeciderPostList: a SelectPostList over a Xapian::MatchDecider).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：matcher/deciderpostlist.{h,cc}
// （DeciderPostList 类：建立在一个 Xapian::MatchDecider 之上的
// SelectPostList）。

package matcher

// Decider is Xapian::MatchDecider: operator()(const Xapian::Document&)
// at the document's docid (the document is the value stream's, as in
// DeciderPostList::test_doc).
// Decider 即 Xapian::MatchDecider：在文档的 docid 处调用
// operator()(const Xapian::Document&)（与 DeciderPostList::test_doc 一样，
// 文档来自 value 流）。
type Decider func(did uint32) bool

// DeciderPostList is class DeciderPostList.
// DeciderPostList 即 DeciderPostList 类。
type DeciderPostList struct {
	SelectPostList
	decider Decider
}

// NewDeciderPostList is DeciderPostList(pl, estimate_op, decider, vsdoc,
// pltree).
// NewDeciderPostList 即 DeciderPostList(pl, estimate_op, decider, vsdoc,
// pltree)。
func NewDeciderPostList(pl PostList, estimateOp *EstimateOp, decider Decider, pltree PLTree) *DeciderPostList {
	d := &DeciderPostList{decider: decider}
	d.SelectPostList = *NewSelectPostList(pl, estimateOp, pltree, d.testDoc)
	d.reportOnDelete = true
	return d
}

// testDoc is DeciderPostList::test_doc.
// testDoc 即 DeciderPostList::test_doc。
func (d *DeciderPostList) testDoc() bool {
	// SelectPostList::vet counts the accept/reject.
	// SelectPostList::vet 统计接受/拒绝次数。
	return d.decider(d.Pl.GetDocID())
}

// Description is DeciderPostList::get_description.
// Description 即 DeciderPostList::get_description。
func (d *DeciderPostList) Description() string { return "DeciderPostList(" + d.Pl.Description() + ")" }
