// Copyright (C) 2007,2009,2011,2015,2017 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/postlist.h/.cc (the PostList
// interface and its defaults), backends/leafpostlist.{h,cc} (LeafPostList),
// matcher/wrapperpostlist.{h,cc}, matcher/extraweightpostlist.{h,cc},
// matcher/selectpostlist.{h,cc}, matcher/maxpostlist.{h,cc},
// backends/emptypostlist.h (EmptyPostList).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/postlist.h/.cc（PostList 接口及其默认实现）、
// backends/leafpostlist.{h,cc}（LeafPostList）、matcher/wrapperpostlist.{h,cc}、
// matcher/extraweightpostlist.{h,cc}、matcher/selectpostlist.{h,cc}、
// matcher/maxpostlist.{h,cc}、backends/emptypostlist.h（EmptyPostList）。

package matcher

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/unphp/go-xapian/glass"
)

// PositionList is Xapian::PositionIterator::Internal (backends/positionlist.h).
// PositionList 对应 Xapian::PositionIterator::Internal（backends/positionlist.h）。
type PositionList = glass.PositionList

// Errors raised by the PostList defaults.
// PostList 默认实现抛出的错误。
var (
	ErrWDFNotMeaningful = errors.New("xapian: InvalidOperationError: get_wdf() not meaningful for this PostingIterator")
	ErrPositionsNotLeaf = errors.New("xapian: UnimplementedError: OP_NEAR and OP_PHRASE only currently support leaf subqueries")
	ErrOpenPositionList = errors.New("xapian: InvalidOperationError: open_position_list() not meaningful for this PostingIterator")
	ErrNotImplemented   = errors.New("xapian: UnimplementedError")
)

// PLTree is the part of PostListTree (matcher/postlisttree.h) the postlists use.
// PLTree 是 PostListTree（matcher/postlisttree.h）中供各倒排表使用的部分。
type PLTree interface {
	// ForceRecalc is PostListTree::force_recalc.
	// ForceRecalc 对应 PostListTree::force_recalc。
	ForceRecalc()
	// GetDocStats is PostListTree::get_doc_stats.
	// GetDocStats 对应 PostListTree::get_doc_stats。
	GetDocStats(did uint32) (doclen, uniqueTerms, wdfDocMax uint32)
	// GetDoclength is PostListTree::get_doclength.
	// GetDoclength 对应 PostListTree::get_doclength。
	GetDoclength(did uint32) uint32
}

// PostList is Xapian::Internal::PostList (backends/postlist.h).  next and
// skipTo return the list their receiver is to be replaced with (a list that
// decayed to a child), or nil.  check reports whether did is certainly
// present without moving when it is not; when valid is false the caller
// must skipTo.
// PostList 对应 Xapian::Internal::PostList（backends/postlist.h）。next 和
// skipTo 返回接收者应被替换成的列表（已退化为子列表的列表），或 nil。
// check 报告 did 是否确定存在；当 did 不存在时不会移动；当 valid 为 false 时
// 调用方必须调用 skipTo。
type PostList interface {
	// GetTermfreq is PostList::get_termfreq (the termfreq member).
	// GetTermfreq 对应 PostList::get_termfreq（termfreq 成员）。
	GetTermfreq() uint32
	GetDocID() uint32
	// GetWDF is PostList::get_wdf (0 where not meaningful).
	// GetWDF 对应 PostList::get_wdf（无意义时返回 0）。
	GetWDF() uint32
	// GetWeight is PostList::get_weight(doclen, unique_terms, wdfdocmax).
	// GetWeight 对应 PostList::get_weight(doclen, unique_terms, wdfdocmax)。
	GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64
	AtEnd() bool
	RecalcMaxWeight() float64
	// ReadPositionList is PostList::read_position_list: the positions of
	// the current document in a reusable object.
	// ReadPositionList 对应 PostList::read_position_list：当前文档的位置信息，
	// 放在可复用对象中。
	ReadPositionList() (PositionList, error)
	// OpenPositionList is PostList::open_position_list: an independent one.
	// OpenPositionList 对应 PostList::open_position_list：返回独立的对象。
	OpenPositionList() (PositionList, error)
	Next(wMin float64) (PostList, error)
	SkipTo(did uint32, wMin float64) (PostList, error)
	Check(did uint32, wMin float64) (valid bool, pl PostList, err error)
	CountMatchingSubqs() uint32
	GatherPositionLists(orpos *OrPositionList) error
	// GetDocIDRange is PostList::get_docid_range: the first docid and the
	// last docid of the last chunk (0 when unknown).
	// GetDocIDRange 对应 PostList::get_docid_range：首个 docid 与最后一个块的最后
	// docid（未知时为 0）。
	GetDocIDRange() (first, last uint32)
	Description() string
}

// DefaultCheck is PostList::check: assume the document is there and move.
// DefaultCheck 对应 PostList::check：假定文档存在并移动。
func DefaultCheck(pl PostList, did uint32, wMin float64) (bool, PostList, error) {
	npl, err := pl.SkipTo(did, wMin)
	return true, npl, err
}

// ErrDocNotFound is Xapian::DocNotFoundError.
// ErrDocNotFound 对应 Xapian::DocNotFoundError。
var ErrDocNotFound = errors.New("xapian: DocNotFoundError")

// LeafPostList is backends/leafpostlist.h over a glass posting list
// (GlassPostList): it carries the term's weighting scheme.
// LeafPostList 是 backends/leafpostlist.h 在 glass 倒排表（GlassPostList）上的实现：
// 它携带该词项的权重方案。
type LeafPostList struct {
	// pl is a GlassPostList; cg a ContiguousAllDocsPostList (used instead
	// of pl when every docid is in use).
	// pl 是 GlassPostList；cg 是 ContiguousAllDocsPostList（当所有 docid 都在使用时
	// 用它代替 pl）。
	pl     *glass.PostList
	cg     *glass.ContiguousAllDocsPostList
	weight Weight
	term   string
}

// NewLeafPostListContiguous wraps a ContiguousAllDocsPostList.
// NewLeafPostListContiguous 包装一个 ContiguousAllDocsPostList。
func NewLeafPostListContiguous(cg *glass.ContiguousAllDocsPostList) *LeafPostList {
	return &LeafPostList{cg: cg}
}

// NewLeafPostList wraps an opened glass posting list.
// NewLeafPostList 包装一个已打开的 glass 倒排表。
func NewLeafPostList(pl *glass.PostList, term string) *LeafPostList {
	return &LeafPostList{pl: pl, term: term}
}

// SetTermweight is LeafPostList::set_termweight.
// SetTermweight 对应 LeafPostList::set_termweight。
func (l *LeafPostList) SetTermweight(w Weight) { l.weight = w }

// Term is LeafPostList::get_term.
// Term 对应 LeafPostList::get_term。
func (l *LeafPostList) Term() string { return l.term }

// SetTerm is LeafPostList::set_term.
// SetTerm 对应 LeafPostList::set_term。
func (l *LeafPostList) SetTerm(term string) { l.term = term }

// Weight returns the term's scheme.
// Weight 返回该词项的权重方案。
func (l *LeafPostList) Weight() Weight { return l.weight }

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 对应 PostList::get_termfreq。
func (l *LeafPostList) GetTermfreq() uint32 {
	if l.cg != nil {
		return l.cg.GetTermfreq()
	}
	return l.pl.GetTermfreq()
}

// GetCollfreq is LeafPostList::get_collfreq.
// GetCollfreq 对应 LeafPostList::get_collfreq。
func (l *LeafPostList) GetCollfreq() uint32 {
	if l.cg != nil {
		return 0
	}
	return l.pl.GetCollfreq()
}

// GetDocID is GlassPostList::get_docid.
// GetDocID 对应 GlassPostList::get_docid。
func (l *LeafPostList) GetDocID() uint32 {
	if l.cg != nil {
		return l.cg.GetDocID()
	}
	return l.pl.GetDocID()
}

// GetWDF is GlassPostList::get_wdf (1 for an all-documents list).
// GetWDF 对应 GlassPostList::get_wdf（全文档列表返回 1）。
func (l *LeafPostList) GetWDF() uint32 {
	if l.cg != nil {
		return l.cg.GetWDF()
	}
	if l.pl.AllDocs() {
		return 1
	}
	return l.pl.GetWDF()
}

// GetWDFUpperBound is GlassPostList::get_wdf_upper_bound.
// GetWDFUpperBound 对应 GlassPostList::get_wdf_upper_bound。
func (l *LeafPostList) GetWDFUpperBound() uint32 {
	if l.cg != nil {
		return l.cg.GetWDFUpperBound()
	}
	return l.pl.GetWDFUpperBound()
}

// GetWeight is LeafPostList::get_weight.
// GetWeight 对应 LeafPostList::get_weight。
func (l *LeafPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	if l.weight == nil {
		return 0
	}
	return l.weight.GetSumpart(l.GetWDF(), docLen, uniqueTerms, wdfDocMax)
}

// AtEnd is GlassPostList::at_end.
// AtEnd 对应 GlassPostList::at_end。
func (l *LeafPostList) AtEnd() bool {
	if l.cg != nil {
		return l.cg.AtEnd()
	}
	return l.pl.AtEnd()
}

// RecalcMaxWeight is LeafPostList::recalc_maxweight.
// RecalcMaxWeight 对应 LeafPostList::recalc_maxweight。
func (l *LeafPostList) RecalcMaxWeight() float64 {
	if l.weight == nil {
		return 0
	}
	return l.weight.GetMaxpart()
}

// CountMatchingSubqs is LeafPostList::count_matching_subqs.
// CountMatchingSubqs 对应 LeafPostList::count_matching_subqs。
func (l *LeafPostList) CountMatchingSubqs() uint32 {
	if l.weight != nil {
		return 1
	}
	return 0
}

// GatherPositionLists is LeafPostList::gather_position_lists.
// GatherPositionLists 对应 LeafPostList::gather_position_lists。
func (l *LeafPostList) GatherPositionLists(orpos *OrPositionList) error {
	pos, err := l.ReadPositionList()
	if err != nil {
		return err
	}
	return orpos.AddPoslist(pos)
}

// ReadPositionList is GlassPostList::read_position_list.
// ReadPositionList 对应 GlassPostList::read_position_list。
func (l *LeafPostList) ReadPositionList() (PositionList, error) {
	if l.cg != nil {
		return nil, glass.ErrAllDocsPositions
	}
	return l.pl.ReadPositionList()
}

// OpenPositionList is GlassPostList::open_position_list.
// OpenPositionList 对应 GlassPostList::open_position_list。
func (l *LeafPostList) OpenPositionList() (PositionList, error) {
	if l.cg != nil {
		return nil, glass.ErrAllDocsPositions
	}
	return l.pl.OpenPositionList()
}

// Next is GlassPostList::next.
// Next 对应 GlassPostList::next。
func (l *LeafPostList) Next(wMin float64) (PostList, error) {
	if l.cg != nil {
		return nil, l.cg.Next(wMin)
	}
	return nil, l.pl.Next(wMin)
}

// SkipTo is GlassPostList::skip_to.
// SkipTo 对应 GlassPostList::skip_to。
func (l *LeafPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	if l.cg != nil {
		return nil, l.cg.SkipTo(did, wMin)
	}
	return nil, l.pl.SkipTo(did, wMin)
}

// GetDocIDRange is GlassPostList::get_docid_range.
// GetDocIDRange 对应 GlassPostList::get_docid_range。
func (l *LeafPostList) GetDocIDRange() (uint32, uint32) {
	if l.cg != nil {
		return 1, l.cg.GetTermfreq()
	}
	return l.pl.GetDocIDRange()
}

// Description is GlassPostList::get_description.
// Description 对应 GlassPostList::get_description。
func (l *LeafPostList) Description() string {
	if l.cg != nil {
		return l.cg.Description()
	}
	return l.pl.Description()
}

// OpenNearbyPostlist is GlassPostList::open_nearby_postlist; ok is false
// when the term is the doclen list, nearby nil when the term is absent.
// OpenNearbyPostlist 对应 GlassPostList::open_nearby_postlist；当词项是 doclen
// 列表时 ok 为 false，当词项不存在时 nearby 为 nil。
func (l *LeafPostList) OpenNearbyPostlist(term string) (*LeafPostList, bool) {
	if l.cg != nil {
		return nil, false
	}
	nearby, ok := l.pl.OpenNearbyPostList(term)
	if !ok {
		return nil, false
	}
	if nearby == nil {
		return nil, true
	}
	return NewLeafPostList(nearby, term), true
}

// WrapperPostList is matcher/wrapperpostlist.h: a postlist which simply
// forwards everything to a child.
// WrapperPostList 对应 matcher/wrapperpostlist.h：一个将所有操作转发给子列表的
// 倒排表。
type WrapperPostList struct {
	Pl PostList
}

// NewWrapperPostList is WrapperPostList(pl): termfreq is the child's.
// NewWrapperPostList 对应 WrapperPostList(pl)：termfreq 取自子列表。
func NewWrapperPostList(pl PostList) *WrapperPostList { return &WrapperPostList{Pl: pl} }

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 对应 PostList::get_termfreq。
func (w *WrapperPostList) GetTermfreq() uint32 { return w.Pl.GetTermfreq() }

// GetDocID forwards.
// GetDocID 转发。
func (w *WrapperPostList) GetDocID() uint32 { return w.Pl.GetDocID() }

// GetWeight forwards.
// GetWeight 转发。
func (w *WrapperPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	return w.Pl.GetWeight(docLen, uniqueTerms, wdfDocMax)
}

// AtEnd forwards.
// AtEnd 转发。
func (w *WrapperPostList) AtEnd() bool { return w.Pl.AtEnd() }

// RecalcMaxWeight forwards.
// RecalcMaxWeight 转发。
func (w *WrapperPostList) RecalcMaxWeight() float64 { return w.Pl.RecalcMaxWeight() }

// ReadPositionList forwards.
// ReadPositionList 转发。
func (w *WrapperPostList) ReadPositionList() (PositionList, error) { return w.Pl.ReadPositionList() }

// OpenPositionList forwards.
// OpenPositionList 转发。
func (w *WrapperPostList) OpenPositionList() (PositionList, error) { return w.Pl.OpenPositionList() }

// Next forwards, replacing the child if it decayed
// (WrapperPostList::next).
// Next 转发；若子列表退化则替换子列表（WrapperPostList::next）。
func (w *WrapperPostList) Next(wMin float64) (PostList, error) {
	res, err := w.Pl.Next(wMin)
	if err != nil {
		return nil, err
	}
	if res != nil {
		w.Pl = res
	}
	return nil, nil
}

// SkipTo forwards, replacing the child if it decayed
// (WrapperPostList::skip_to).
// SkipTo 转发；若子列表退化则替换子列表（WrapperPostList::skip_to）。
func (w *WrapperPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	res, err := w.Pl.SkipTo(did, wMin)
	if err != nil {
		return nil, err
	}
	if res != nil {
		w.Pl = res
	}
	return nil, nil
}

// Check forwards, replacing the child if it decayed.
// Check 转发；若子列表退化则替换子列表。
func (w *WrapperPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	valid, res, err := w.Pl.Check(did, wMin)
	if err != nil {
		return false, nil, err
	}
	if res != nil {
		w.Pl = res
	}
	return valid, nil, nil
}

// GetWDF forwards.
// GetWDF 转发。
func (w *WrapperPostList) GetWDF() uint32 { return w.Pl.GetWDF() }

// CountMatchingSubqs forwards.
// CountMatchingSubqs 转发。
func (w *WrapperPostList) CountMatchingSubqs() uint32 { return w.Pl.CountMatchingSubqs() }

// GatherPositionLists forwards.
// GatherPositionLists 转发。
func (w *WrapperPostList) GatherPositionLists(orpos *OrPositionList) error {
	return w.Pl.GatherPositionLists(orpos)
}

// GetDocIDRange forwards.
// GetDocIDRange 转发。
func (w *WrapperPostList) GetDocIDRange() (uint32, uint32) { return w.Pl.GetDocIDRange() }

// Description forwards.
// Description 转发。
func (w *WrapperPostList) Description() string { return w.Pl.Description() }

// ExtraWeightPostList is matcher/extraweightpostlist.h: adds the document
// part of the weighting scheme (Weight::get_sumextra).
// ExtraWeightPostList 对应 matcher/extraweightpostlist.h：加上权重方案中与文档
// 相关的部分（Weight::get_sumextra）。
type ExtraWeightPostList struct {
	WrapperPostList
	weight   Weight
	pltree   PLTree
	maxExtra float64
}

// NewExtraWeightPostList is ExtraWeightPostList(pl, weight, pltree).
// NewExtraWeightPostList 对应 ExtraWeightPostList(pl, weight, pltree)。
func NewExtraWeightPostList(pl PostList, weight Weight, pltree PLTree) *ExtraWeightPostList {
	return &ExtraWeightPostList{WrapperPostList: WrapperPostList{Pl: pl}, weight: weight, pltree: pltree, maxExtra: weight.GetMaxextra()}
}

// GetWeight adds the extra weight
// (ExtraWeightPostList::get_weight).
// GetWeight 加上额外的权重（ExtraWeightPostList::get_weight）。
func (e *ExtraWeightPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	sumExtra := e.weight.GetSumextra(docLen, uniqueTerms, wdfDocMax)
	return e.Pl.GetWeight(docLen, uniqueTerms, wdfDocMax) + sumExtra
}

// RecalcMaxWeight is ExtraWeightPostList::recalc_maxweight.
// RecalcMaxWeight 对应 ExtraWeightPostList::recalc_maxweight。
func (e *ExtraWeightPostList) RecalcMaxWeight() float64 {
	return e.Pl.RecalcMaxWeight() + e.maxExtra
}

// Next is ExtraWeightPostList::next: the child is advanced with the
// threshold lowered by the maximum extra weight.
// Next 对应 ExtraWeightPostList::next：推进子列表时，阈值减去最大额外权重。
func (e *ExtraWeightPostList) Next(wMin float64) (PostList, error) {
	res, err := e.Pl.Next(wMin - e.maxExtra)
	if err != nil {
		return nil, err
	}
	if res != nil {
		e.Pl = res
		e.pltree.ForceRecalc()
	}
	return nil, nil
}

// SkipTo is ExtraWeightPostList::skip_to (never called).
// SkipTo 对应 ExtraWeightPostList::skip_to（从不调用）。
func (e *ExtraWeightPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	return nil, errors.New("xapian: ExtraWeightPostList::skip_to must not be called")
}

// Description is ExtraWeightPostList::get_description.
// Description 对应 ExtraWeightPostList::get_description。
func (e *ExtraWeightPostList) Description() string {
	return fmt.Sprintf("ExtraWeightPostList(%s, max_extra=%s)", e.Pl.Description(), fmtDual(e.maxExtra))
}

// SelectPostList is matcher/selectpostlist.h: the base of postlists which
// accept or reject each candidate (phrases, value ranges, decision
// functors).  TestDoc is the pure virtual test_doc().
// SelectPostList 对应 matcher/selectpostlist.h：接受或拒绝每个候选的倒排表基类
// （短语、value 范围、判定函子）。TestDoc 是纯虚函数 test_doc()。
type SelectPostList struct {
	WrapperPostList
	cachedWeight float64
	pltree       PLTree
	// Termfreq overrides the child's term frequency when non-zero (the
	// positional lists set termfreq = pl->get_termfreq() / N).
	// Termfreq 非零时覆盖子列表的词频（位置列表设置
	// termfreq = pl->get_termfreq() / N）。
	Termfreq uint32
	// Accepted / Rejected feed the estimate.
	// Accepted / Rejected 用于计算估计值。
	Accepted   uint32
	Rejected   uint32
	EstimateOp *EstimateOp
	TestDoc    func() bool
	// reportOnDelete: ~SelectPostList reports the accept/reject ratio.
	// reportOnDelete：~SelectPostList 会报告接受/拒绝比率。
	reportOnDelete bool
}

// NewSelectPostList is SelectPostList(pl, estimate_op, pltree).
// NewSelectPostList 对应 SelectPostList(pl, estimate_op, pltree)。
func NewSelectPostList(pl PostList, estimateOp *EstimateOp, pltree PLTree, testDoc func() bool) *SelectPostList {
	return &SelectPostList{WrapperPostList: WrapperPostList{Pl: pl}, cachedWeight: negHuge, pltree: pltree, EstimateOp: estimateOp, TestDoc: testDoc}
}

const negHuge = -1e308

// vet runs SelectPostList::vet after a move: it reports whether the list
// is exhausted or the current document passed the threshold and test_doc.
// vet 在移动后执行 SelectPostList::vet：报告列表是否已耗尽，或当前文档是否
// 通过阈值与 test_doc。
func (s *SelectPostList) vet(wMin float64) (bool, error) {
	if s.Pl.AtEnd() {
		s.Pl = nil
		return true, nil
	}
	if wMin <= 0.0 {
		s.cachedWeight = negHuge
	} else {
		doclen, uniqueTerms, wdfDocMax := s.pltree.GetDocStats(s.Pl.GetDocID())
		s.cachedWeight = s.Pl.GetWeight(doclen, uniqueTerms, wdfDocMax)
		if s.cachedWeight < wMin {
			return false, nil
		}
	}
	if s.TestDoc() {
		s.Accepted++
		return true, nil
	}
	s.Rejected++
	return false, nil
}

// GetWeight returns the cached weight when vet computed one
// (SelectPostList::get_weight).
// GetWeight 在 vet 已计算过时返回缓存的权重（SelectPostList::get_weight）。
func (s *SelectPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	if s.cachedWeight >= 0 {
		return s.cachedWeight
	}
	return s.Pl.GetWeight(docLen, uniqueTerms, wdfDocMax)
}

// Delete is ~SelectPostList for the lists that report their ratio when the
// tree is deleted (reportOnDelete; the positional lists are verified not to
// change the native estimates and leave it unset).
// Delete 为那些在删除树时报告比率的列表对应 ~SelectPostList
// （reportOnDelete；经确认位置列表不会改变原生估计值，故不设置该标志）。
func (s *SelectPostList) Delete() {
	if !s.reportOnDelete || s.EstimateOp == nil || (s.Accepted == 0 && s.Rejected == 0) {
		return
	}
	s.EstimateOp.ReportRatio(s.Accepted, s.Rejected)
}

func (s *SelectPostList) AtEnd() bool { return s.Pl == nil }

// Next is SelectPostList::next: advance until vet accepts or the list ends.
// Next 对应 SelectPostList::next：推进直到 vet 接受或列表结束。
func (s *SelectPostList) Next(wMin float64) (PostList, error) {
	for {
		res, err := s.Pl.Next(wMin)
		if err != nil {
			return nil, err
		}
		if res != nil {
			s.Pl = res
		}
		stop, err := s.vet(wMin)
		if err != nil {
			return nil, err
		}
		if stop {
			return nil, nil
		}
	}
}

// SkipTo is SelectPostList::skip_to.
// SkipTo 对应 SelectPostList::skip_to。
func (s *SelectPostList) SkipTo(did uint32, wMin float64) (PostList, error) {
	res, err := s.Pl.SkipTo(did, wMin)
	if err != nil {
		return nil, err
	}
	if res != nil {
		s.Pl = res
	}
	stop, err := s.vet(wMin)
	if err != nil || stop {
		return nil, err
	}
	return s.Next(wMin)
}

// Check is SelectPostList::check.
// Check 对应 SelectPostList::check。
func (s *SelectPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	valid, res, err := s.Pl.Check(did, wMin)
	if err != nil {
		return false, nil, err
	}
	if res != nil {
		s.Pl = res
	}
	if valid {
		valid, err = s.vet(wMin)
	}
	return valid, nil, err
}

// MaxPostList is matcher/maxpostlist.h: the maximum weight of several
// sublists at each document (OP_SYNONYM, OP_ELITE_SET and OP_MAX).
// MaxPostList 对应 matcher/maxpostlist.h：每个文档取若干子列表的最大权重
// （OP_SYNONYM、OP_ELITE_SET 和 OP_MAX）。
type MaxPostList struct {
	pltree   PLTree
	did      uint32
	plist    []PostList
	termfreq uint32
}

// NewMaxPostList is MaxPostList(pl_begin, pl_end, matcher, db_size).
// NewMaxPostList 对应 MaxPostList(pl_begin, pl_end, matcher, db_size)。
func NewMaxPostList(plist []PostList, pltree PLTree, dbSize uint32) *MaxPostList {
	m := &MaxPostList{pltree: pltree, plist: append([]PostList{}, plist...)}
	scale := 1.0 / float64(dbSize)
	pEst := float64(plist[0].GetTermfreq()) * scale
	for i := 1; i < len(plist); i++ {
		pI := float64(plist[i].GetTermfreq()) * scale
		pEst += pI - pEst*pI
	}
	m.termfreq = uint32(pEst*float64(dbSize) + 0.5)
	return m
}

// eraseSublist is MaxPostList::erase_sublist.
// eraseSublist 对应 MaxPostList::erase_sublist。
func (m *MaxPostList) eraseSublist(i int) {
	m.plist = append(m.plist[:i], m.plist[i+1:]...)
	m.pltree.ForceRecalc()
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 对应 PostList::get_termfreq。
func (m *MaxPostList) GetTermfreq() uint32 { return m.termfreq }

// GetDocID is MaxPostList::get_docid.
// GetDocID 对应 MaxPostList::get_docid。
func (m *MaxPostList) GetDocID() uint32 { return m.did }

// GetWDF is MaxPostList::get_wdf: the largest wdf of the sublists at did.
// GetWDF 对应 MaxPostList::get_wdf：did 处各子列表的最大 wdf。
func (m *MaxPostList) GetWDF() uint32 {
	var res uint32
	for _, pl := range m.plist {
		if pl.GetDocID() == m.did {
			if w := pl.GetWDF(); w > res {
				res = w
			}
		}
	}
	return res
}

// GetWeight is MaxPostList::get_weight.
// GetWeight 对应 MaxPostList::get_weight。
func (m *MaxPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	var res float64
	for _, pl := range m.plist {
		if pl.GetDocID() == m.did {
			if w := pl.GetWeight(docLen, uniqueTerms, wdfDocMax); w > res {
				res = w
			}
		}
	}
	return res
}

// AtEnd is MaxPostList::at_end.
// AtEnd 对应 MaxPostList::at_end。
func (m *MaxPostList) AtEnd() bool { return m.did == 0 }

// RecalcMaxWeight is MaxPostList::recalc_maxweight.
// RecalcMaxWeight 对应 MaxPostList::recalc_maxweight。
func (m *MaxPostList) RecalcMaxWeight() float64 {
	result := m.plist[0].RecalcMaxWeight()
	for _, pl := range m.plist[1:] {
		if w := pl.RecalcMaxWeight(); w > result {
			result = w
		}
	}
	return result
}

// ReadPositionList is MaxPostList::read_position_list.
// ReadPositionList 对应 MaxPostList::read_position_list。
func (m *MaxPostList) ReadPositionList() (PositionList, error) { return nil, nil }

// OpenPositionList is PostList::open_position_list.
// OpenPositionList 对应 PostList::open_position_list。
func (m *MaxPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// Next is MaxPostList::next.
// Next 对应 MaxPostList::next。
func (m *MaxPostList) Next(wMin float64) (PostList, error) {
	oldDid := m.did
	m.did = 0
	for i := 0; i < len(m.plist); i++ {
		curDid := uint32(0)
		if oldDid != 0 {
			curDid = m.plist[i].GetDocID()
		}
		if curDid <= oldDid {
			var res PostList
			var err error
			if oldDid == 0 || curDid == oldDid {
				res, err = m.plist[i].Next(wMin)
			} else {
				res, err = m.plist[i].SkipTo(oldDid+1, wMin)
			}
			if err != nil {
				return nil, err
			}
			if res != nil {
				m.plist[i] = res
			}
			if m.plist[i].AtEnd() {
				m.eraseSublist(i)
				i--
				continue
			}
			if res != nil {
				m.pltree.ForceRecalc()
			}
			curDid = m.plist[i].GetDocID()
		}
		if m.did == 0 || curDid < m.did {
			m.did = curDid
		}
	}
	if len(m.plist) == 1 {
		last := m.plist[0]
		m.plist = nil
		return last, nil
	}
	return nil, nil
}

// SkipTo is MaxPostList::skip_to.
// SkipTo 对应 MaxPostList::skip_to。
func (m *MaxPostList) SkipTo(didMin uint32, wMin float64) (PostList, error) {
	oldDid := m.did
	m.did = 0
	for i := 0; i < len(m.plist); i++ {
		curDid := uint32(0)
		if oldDid != 0 {
			curDid = m.plist[i].GetDocID()
		}
		if curDid < didMin {
			res, err := m.plist[i].SkipTo(didMin, wMin)
			if err != nil {
				return nil, err
			}
			if res != nil {
				m.plist[i] = res
			}
			if m.plist[i].AtEnd() {
				m.eraseSublist(i)
				i--
				continue
			}
			if res != nil {
				m.pltree.ForceRecalc()
			}
			curDid = m.plist[i].GetDocID()
		}
		if m.did == 0 || curDid < m.did {
			m.did = curDid
		}
	}
	if len(m.plist) == 1 {
		last := m.plist[0]
		m.plist = nil
		return last, nil
	}
	return nil, nil
}

// CountMatchingSubqs is MaxPostList::count_matching_subqs.
// CountMatchingSubqs 对应 MaxPostList::count_matching_subqs。
func (m *MaxPostList) CountMatchingSubqs() uint32 {
	var n uint32
	for _, pl := range m.plist {
		n += pl.CountMatchingSubqs()
	}
	return n
}

// GatherPositionLists is MaxPostList::gather_position_lists.
// GatherPositionLists 对应 MaxPostList::gather_position_lists。
func (m *MaxPostList) GatherPositionLists(orpos *OrPositionList) error {
	for _, pl := range m.plist {
		if err := pl.GatherPositionLists(orpos); err != nil {
			return err
		}
	}
	return nil
}

// GetDocIDRange is MaxPostList::get_docid_range: the union of the
// children's ranges.
// GetDocIDRange 对应 MaxPostList::get_docid_range：子列表范围的并集。
func (m *MaxPostList) GetDocIDRange() (uint32, uint32) {
	first, last := uint32(^uint32(0)), uint32(0)
	for _, pl := range m.plist {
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

// Description is MaxPostList::get_description.
// Description 对应 MaxPostList::get_description。
func (m *MaxPostList) Description() string { return "MaxPostList" }

// EmptyPostList is backends/emptypostlist.h.
// EmptyPostList 对应 backends/emptypostlist.h。
type EmptyPostList struct{}

// GetTermfreq is 0.
// GetTermfreq 为 0。
func (e *EmptyPostList) GetTermfreq() uint32 { return 0 }

// GetDocID is 0.
// GetDocID 为 0。
func (e *EmptyPostList) GetDocID() uint32 { return 0 }

// GetWDF is 0.
// GetWDF 为 0。
func (e *EmptyPostList) GetWDF() uint32 { return 0 }

// GetWeight is 0.
// GetWeight 为 0。
func (e *EmptyPostList) GetWeight(docLen, uniqueTerms, wdfDocMax uint32) float64 { return 0 }

// AtEnd is always true.
// AtEnd 始终为 true。
func (e *EmptyPostList) AtEnd() bool { return true }

// RecalcMaxWeight is 0.
// RecalcMaxWeight 为 0。
func (e *EmptyPostList) RecalcMaxWeight() float64 { return 0 }

// ReadPositionList is nil.
// ReadPositionList 返回 nil。
func (e *EmptyPostList) ReadPositionList() (PositionList, error) { return nil, nil }

// OpenPositionList is not meaningful.
// OpenPositionList 无意义。
func (e *EmptyPostList) OpenPositionList() (PositionList, error) { return nil, ErrOpenPositionList }

// Next stays at end.
// Next 保持在末尾。
func (e *EmptyPostList) Next(wMin float64) (PostList, error) { return nil, nil }

// SkipTo stays at end.
// SkipTo 保持在末尾。
func (e *EmptyPostList) SkipTo(did uint32, wMin float64) (PostList, error) { return nil, nil }

// Check stays at end.
// Check 保持在末尾。
func (e *EmptyPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return true, nil, nil
}

// CountMatchingSubqs is 0.
// CountMatchingSubqs 为 0。
func (e *EmptyPostList) CountMatchingSubqs() uint32 { return 0 }

// GatherPositionLists does nothing.
// GatherPositionLists 不做任何事。
func (e *EmptyPostList) GatherPositionLists(orpos *OrPositionList) error { return nil }

// GetDocIDRange is an empty range (1, 0).
// GetDocIDRange 为空范围 (1, 0)。
func (e *EmptyPostList) GetDocIDRange() (uint32, uint32) { return 1, 0 }

// Description is "EmptyPostList".
// Description 为 "EmptyPostList"。
func (e *EmptyPostList) Description() string { return "EmptyPostList" }

func fmtDual(v float64) string { return fmt.Sprintf("%g", v) }

func uitoa(n uint32) string { return strconv.FormatUint(uint64(n), 10) }

// Check is the PostList default for a leaf list (PostList::check: assume
// the document is present and skip_to it).
// Check 是叶列表使用的 PostList 默认实现（PostList::check：假定文档存在并对
// 其 skip_to）。
func (l *LeafPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return DefaultCheck(l, did, wMin)
}

// Check is the PostList default (MaxPostList has no override).
// Check 是 PostList 的默认实现（MaxPostList 没有重写）。
func (m *MaxPostList) Check(did uint32, wMin float64) (bool, PostList, error) {
	return DefaultCheck(m, did, wMin)
}
