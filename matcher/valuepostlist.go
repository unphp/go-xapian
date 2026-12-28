// Copyright (C) 2007,2008,2009,2010,2011,2013,2014,2015,2017,2018,2021,2024 Olly Betts
// Copyright (C) 2007,2009 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/valuerangepostlist.{h,cc}
// (ValueRangePostList), matcher/valuegepostlist.{h,cc} (ValueGePostList) and
// matcher/valuestreamdocument.{h,cc} (ValueStreamDocument: a document view
// that answers value lookups from the slots' value streams).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：matcher/valuerangepostlist.{h,cc}
// （ValueRangePostList）、matcher/valuegepostlist.{h,cc}（ValueGePostList）
// 以及 matcher/valuestreamdocument.{h,cc}（ValueStreamDocument：从各槽位的
// 值流中回答值查询的文档视图）。

package matcher

import "strconv"

// ValueListIter is Xapian::ValueIterator::Internal over one slot's value
// stream (GlassValueList): documents having a value in the slot, in docid
// order.  glass.ValueList satisfies it.
// ValueListIter 是 Xapian::ValueIterator::Internal 在一个槽位值流上的实现
// （GlassValueList）：按 docid 顺序给出在该槽位有值的文档。
// glass.ValueList 满足该接口。
type ValueListIter interface {
	Next() error
	SkipTo(did uint32) error
	// Check reports whether a document >= did is certainly present.
	// Check 报告是否确定存在 document >= did。
	Check(did uint32) (bool, error)
	AtEnd() bool
	GetDocID() uint32
	GetValue() string
}

// ValueListSource is Xapian::Database::Internal::open_value_list.
// ValueListSource 对应 Xapian::Database::Internal::open_value_list。
type ValueListSource interface {
	OpenValueList(slot uint32) ValueListIter
}

// ValueRangePostList is class ValueRangePostList: the documents whose value
// in slot lies in [begin, end], read from the slot's value stream.
// ValueRangePostList 对应 class ValueRangePostList：槽位中的值落在
// [begin, end] 内的文档，从该槽位的值流读取。
type ValueRangePostList struct {
	db         ValueListSource
	slot       uint32
	begin, end string
	accepted   uint32
	rejected   uint32
	estimateOp *EstimateOp
	valuelist  ValueListIter
	termfreq   uint32
	// exhausted stands for db == nullptr (the list is at end).
	// exhausted 代表 db == nullptr（列表已到末尾）。
	exhausted bool
	// testFn is the virtual range test (ValueGePostList overrides it).
	// testFn 是虚区间测试（ValueGePostList 会覆盖它）。
	testFn func(value string) bool
}

// NewValueRangePostList is ValueRangePostList(db, estimate_op, termfreq,
// slot, begin, end).
// NewValueRangePostList 对应 ValueRangePostList(db, estimate_op, termfreq,
// slot, begin, end)。
func NewValueRangePostList(db ValueListSource, estimateOp *EstimateOp, termfreq, slot uint32, begin, end string) *ValueRangePostList {
	v := &ValueRangePostList{db: db, slot: slot, begin: begin, end: end, estimateOp: estimateOp, termfreq: termfreq}
	v.testFn = v.test
	return v
}

// finish is ValueRangePostList::~ValueRangePostList.
// finish 是 ValueRangePostList::~ValueRangePostList。
func (v *ValueRangePostList) finish() {
	if v.estimateOp != nil && (v.accepted != 0 || v.rejected != 0) {
		v.estimateOp.ReportRangeRatio(v.accepted, v.rejected)
	}
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 是 PostList::get_termfreq。
func (v *ValueRangePostList) GetTermfreq() uint32 { return v.termfreq }

// GetDocID is ValueRangePostList::get_docid.
// GetDocID 是 ValueRangePostList::get_docid。
func (v *ValueRangePostList) GetDocID() uint32 { return v.valuelist.GetDocID() }

// GetWeight is ValueRangePostList::get_weight: 0.
// GetWeight 是 ValueRangePostList::get_weight：0。
func (v *ValueRangePostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 { return 0 }

// GetWDF is 0 (get_wdfdocmax is 0).
// GetWDF 为 0（get_wdfdocmax 为 0）。
func (v *ValueRangePostList) GetWDF() uint32 { return 0 }

// RecalcMaxWeight is ValueRangePostList::recalc_maxweight.
// RecalcMaxWeight 是 ValueRangePostList::recalc_maxweight。
func (v *ValueRangePostList) RecalcMaxWeight() float64 { return 0 }

// ReadPositionList is ValueRangePostList::read_position_list.
// ReadPositionList 是 ValueRangePostList::read_position_list。
func (v *ValueRangePostList) ReadPositionList() (PositionList, error) { return nil, nil }

// OpenPositionList is PostList::open_position_list.
// OpenPositionList 是 PostList::open_position_list。
func (v *ValueRangePostList) OpenPositionList() (PositionList, error) {
	return nil, ErrOpenPositionList
}

// test is the range test v >= begin && v <= end, counting the outcome.
// test 是区间测试 v >= begin && v <= end，并统计结果。
func (v *ValueRangePostList) test(value string) bool {
	if value >= v.begin && value <= v.end {
		v.accepted++
		return true
	}
	v.rejected++
	return false
}

// Next is ValueRangePostList::next.
// Next 是 ValueRangePostList::next。
func (v *ValueRangePostList) Next(wMin float64) (PostList, error) {
	if v.valuelist == nil {
		v.valuelist = v.db.OpenValueList(v.slot)
		if err := v.valuelist.Next(); err != nil {
			return nil, err
		}
		if v.estimateOp != nil {
			v.estimateOp.ReportFirst(v.valuelist.GetDocID())
		}
	} else {
		if err := v.valuelist.Next(); err != nil {
			return nil, err
		}
	}
	for !v.valuelist.AtEnd() {
		if v.testFn(v.valuelist.GetValue()) {
			return nil, nil
		}
		if err := v.valuelist.Next(); err != nil {
			return nil, err
		}
	}
	v.exhausted = true
	v.finish()
	return nil, nil
}

// SkipTo is ValueRangePostList::skip_to.
// SkipTo 是 ValueRangePostList::skip_to。
func (v *ValueRangePostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	if v.valuelist == nil {
		v.valuelist = v.db.OpenValueList(v.slot)
	}
	if err := v.valuelist.SkipTo(did); err != nil {
		return nil, err
	}
	for !v.valuelist.AtEnd() {
		if v.testFn(v.valuelist.GetValue()) {
			return nil, nil
		}
		if err := v.valuelist.Next(); err != nil {
			return nil, err
		}
	}
	v.exhausted = true
	v.finish()
	return nil, nil
}

// Check is ValueRangePostList::check.
// Check 是 ValueRangePostList::check。
func (v *ValueRangePostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	if v.valuelist == nil {
		v.valuelist = v.db.OpenValueList(v.slot)
	}
	valid, err := v.valuelist.Check(did)
	if err != nil || !valid {
		return false, nil, err
	}
	if v.valuelist.AtEnd() {
		v.exhausted = true
		v.finish()
		return false, nil, nil
	}
	return v.testFn(v.valuelist.GetValue()), nil, nil
}

// AtEnd is ValueRangePostList::at_end.
// AtEnd 是 ValueRangePostList::at_end。
func (v *ValueRangePostList) AtEnd() bool { return v.exhausted }

// CountMatchingSubqs is ValueRangePostList::count_matching_subqs.
// CountMatchingSubqs 是 ValueRangePostList::count_matching_subqs。
func (v *ValueRangePostList) CountMatchingSubqs() uint32 { return 1 }

// GetDocIDRange is PostList::get_docid_range (default: 1..docid(-1)).
// GetDocIDRange 是 PostList::get_docid_range（默认：1..docid(-1)）。
func (v *ValueRangePostList) GetDocIDRange() (uint32, uint32) { return 1, ^uint32(0) }

// Description is ValueRangePostList::get_description.
// Description 是 ValueRangePostList::get_description。
func (v *ValueRangePostList) Description() string {
	return "ValueRangePostList(" + strconv.FormatUint(uint64(v.slot), 10) + ", " + v.begin + ", " + v.end + ")"
}

// GatherPositionLists is PostList::gather_position_lists (never reached).
// GatherPositionLists 是 PostList::gather_position_lists（不会到达）。
func (v *ValueRangePostList) GatherPositionLists(orpos *OrPositionList) error {
	return ErrPositionsNotLeaf
}

// ValueGePostList is class ValueGePostList: value >= begin (end is empty,
// so the range test is a lower bound only).
// ValueGePostList 对应 class ValueGePostList：value >= begin（end 为空，
// 所以区间测试只是下界）。
type ValueGePostList struct {
	ValueRangePostList
}

// NewValueGePostList is ValueGePostList(db, estimate_op, termfreq, slot,
// begin).
// NewValueGePostList 对应 ValueGePostList(db, estimate_op, termfreq, slot,
// begin)。
func NewValueGePostList(db ValueListSource, estimateOp *EstimateOp, termfreq, slot uint32, begin string) *ValueGePostList {
	// The native end is std::string(): compare with begin only.
	// 原生中 end 是 std::string()：只与 begin 比较。
	g := &ValueGePostList{ValueRangePostList: *NewValueRangePostList(db, estimateOp, termfreq, slot, begin, "")}
	g.testFn = g.testGE
	return g
}

// testGE is ValueGePostList's range test: v >= begin.
// testGE 是 ValueGePostList 的区间测试：v >= begin。
func (v *ValueGePostList) testGE(value string) bool {
	if value >= v.begin {
		v.accepted++
		return true
	}
	v.rejected++
	return false
}

// Description is ValueGePostList::get_description.
// Description 是 ValueGePostList::get_description。
func (v *ValueGePostList) Description() string {
	return "ValueGePostList(" + strconv.FormatUint(uint64(v.slot), 10) + ", " + v.begin + ")"
}

// ValueStreamDocument is class ValueStreamDocument.
// ValueStreamDocument 对应 class ValueStreamDocument。
type ValueStreamDocument struct {
	valuelists map[uint32]ValueListIter
	database   ValueListSource
	// did is the document currently viewed.
	// did 是当前查看的文档。
	did uint32
}

// NewValueStreamDocument is ValueStreamDocument(db).
// NewValueStreamDocument 对应 ValueStreamDocument(db)。
func NewValueStreamDocument(db ValueListSource) *ValueStreamDocument {
	return &ValueStreamDocument{valuelists: map[uint32]ValueListIter{}, database: db}
}

// NewShard is ValueStreamDocument::new_shard: drop the previous shard's
// value streams.
// NewShard 是 ValueStreamDocument::new_shard：丢弃上一个分片的值流。
func (d *ValueStreamDocument) NewShard() { d.valuelists = map[uint32]ValueListIter{} }

// Release is ~ValueStreamDocument: every value stream's cursor gives its
// block buffer back (~GlassValueList).
// Release 是 ~ValueStreamDocument：每个值流游标归还其块缓冲
// （~GlassValueList）。
func (d *ValueStreamDocument) Release() {
	for _, vl := range d.valuelists {
		if r, ok := vl.(interface{ Release() }); ok {
			r.Release()
		}
	}
	d.valuelists = map[uint32]ValueListIter{}
}

// SetDocument is ValueStreamDocument::set_document.
// SetDocument 是 ValueStreamDocument::set_document。
func (d *ValueStreamDocument) SetDocument(did uint32) { d.did = did }

// GetValue is ValueStreamDocument::fetch_value: the value of did in slot
// read through the slot's value stream, "" when did has none.
// GetValue 是 ValueStreamDocument::fetch_value：通过槽位的值流读取 did
// 在该槽位中的值，did 没有值时返回 ""。
func (d *ValueStreamDocument) GetValue(slot uint32) string {
	vl, ok := d.valuelists[slot]
	if !ok {
		vl = d.database.OpenValueList(slot)
		d.valuelists[slot] = vl
	} else if vl == nil {
		return ""
	}
	present, err := vl.Check(d.did)
	if err != nil || !present {
		return ""
	}
	if vl.AtEnd() {
		// No further document has a value in this slot.
		// 再没有文档在此槽位有值。
		d.valuelists[slot] = nil
		return ""
	}
	if vl.GetDocID() == d.did {
		return vl.GetValue()
	}
	return ""
}
