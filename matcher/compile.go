// Copyright (C) 2006,2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2019,2021,2022,2024 Olly Betts
// Copyright (C) 2006,2007,2008,2009 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/queryoptimiser.h (QueryOptimiser),
// matcher/localsubmatch.{h,cc} (LocalSubMatch, LazyWeight) and the query
// compilation half of api/queryinternal.cc (Context / OrContext / XorContext
// / AndContext / PosFilter, expand_wildcard, expand_edit_distance,
// estimate_termfreqs, and every Query::*::postlist / postlist_sub_*).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：matcher/queryoptimiser.h（QueryOptimiser）、
// matcher/localsubmatch.{h,cc}（LocalSubMatch、LazyWeight），以及
// api/queryinternal.cc 中负责查询编译的那一半（Context / OrContext /
// XorContext / AndContext / PosFilter、expand_wildcard、
// expand_edit_distance、estimate_termfreqs，以及每个
// Query::*::postlist / postlist_sub_*）。

package matcher

import (
	"errors"
	"sort"
)

// QueryOpK mirrors the Xapian::Query::op values the compiler distinguishes.
// QueryOpK 对应编译器所区分的 Xapian::Query::op 取值。
type QueryOpK int

// Query operator kinds (Xapian::Query::op).
// 查询运算符种类（Xapian::Query::op）。
const (
	QTerm QueryOpK = iota
	QScaleWeight
	QValueRange
	QValueGE
	QValueLE
	QWildcard
	QEditDistance
	QAnd
	QOr
	QAndNot
	QXor
	QAndMaybe
	QFilter
	QSynonym
	QMax
	QEliteSet
	QNear
	QPhrase
)

// Wildcard pattern flags (Xapian::Query::WILDCARD_PATTERN_*).
// 通配符模式标志（Xapian::Query::WILDCARD_PATTERN_*）。
const (
	WildPatternMulti  uint32 = 1 << 0
	WildPatternSingle uint32 = 1 << 1
)

// Wildcard limit kinds (Xapian::Query::WILDCARD_LIMIT_*).
// 通配符限制种类（Xapian::Query::WILDCARD_LIMIT_*）。
const (
	WildLimitError = iota
	WildLimitFirst
	WildLimitMostFrequent
)

// Query is the compiled query tree handed to the matcher (the parts of
// Xapian::Query::Internal the compiler reads).
// Query 是交给匹配器的已编译查询树（即编译器所读取的
// Xapian::Query::Internal 部分）。
type Query struct {
	Op   QueryOpK
	Term string
	Wqf  uint32
	Pos  uint32
	Sub  []*Query
	// Scale is OP_SCALE_WEIGHT's factor.
	// Scale 是 OP_SCALE_WEIGHT 的系数。
	Scale float64
	// Slot / Begin / End are the value operators' parameters (ValueLE uses
	// Begin as the limit, ValueGE too).
	// Slot / Begin / End 是值运算符的参数（ValueLE 用 Begin 作为上界，
	// ValueGE 同样如此）。
	Slot       uint32
	Begin, End string
	// Wildcard / edit-distance parameters.
	// 通配符 / 编辑距离参数。
	Pattern        string
	Prefix         string
	WildFlags      uint32
	MaxExpansion   uint32
	MaxType        int
	Combiner       QueryOpK
	Threshold      float64
	FixedPrefixLen int
	// wild is the analysed wildcard pattern (Prepare).
	// wild 是分析后的通配符模式（Prepare）。
	wild wildcardInfo
	// Window is OP_NEAR / OP_PHRASE's window; SetSize OP_ELITE_SET's.
	// Window 是 OP_NEAR / OP_PHRASE 的窗口；SetSize 是 OP_ELITE_SET 的集合大小。
	Window  uint32
	SetSize uint32
}

// Length is Query::Internal::get_length.
// Length 即 Query::Internal::get_length。
func (q *Query) Length() uint32 {
	switch q.Op {
	case QTerm, QWildcard, QEditDistance:
		return q.Wqf
	case QScaleWeight:
		return q.Sub[0].Length()
	}
	var n uint32
	for _, s := range q.Sub {
		n += s.Length()
	}
	return n
}

// ErrWildcardExpansion is Xapian::WildcardError.
// ErrWildcardExpansion 即 Xapian::WildcardError。
var ErrWildcardExpansion = errors.New("xapian: WildcardError")

// TermListIter is Xapian::TermIterator::Internal over the term dictionary
// (GlassAllTermsList); glass.AllTermsList satisfies it.
// TermListIter 是作用于词词典的 Xapian::TermIterator::Internal
// （GlassAllTermsList）；glass.AllTermsList 实现了它。
type TermListIter interface {
	// Next advances, reporting at_end.
	// Next 前进，并报告是否到达末尾（at_end）。
	Next() (bool, error)
	SkipTo(term string) (bool, error)
	CurrentTerm() string
}

// releaseTerms is ~GlassAllTermsList: the term list's cursor gives its block
// buffer back to the pool once the expansion is done.
// releaseTerms 即 ~GlassAllTermsList：扩展完成后，词表的游标把块缓冲归还
// 缓冲池。
func releaseTerms(t TermListIter) {
	if r, ok := t.(interface{ Release() }); ok {
		r.Release()
	}
}

// DocTermListIter is the term list of one document, used for RSet statistics.
// DocTermListIter 是单个文档的词表，用于 RSet 统计。
type DocTermListIter interface {
	Next() (bool, error)
	SkipTo(term string) (bool, error)
	CurrentTerm() string
}

// ShardDB is Xapian::Database::Internal as seen by the matcher.
// ShardDB 即匹配器眼中的 Xapian::Database::Internal。
type ShardDB interface {
	DocCount() uint32
	GetUsedDocIDRange() (first, last uint32)
	TotalLength() uint64
	DocLengthLowerBound() uint32
	DocLengthUpperBound() uint32
	UniqueTermsLowerBound() uint32
	UniqueTermsUpperBound() uint32
	GetDoclength(did uint32) uint32
	GetUniqueTerms(did uint32) uint32
	GetWdfdocmax(did uint32) uint32
	GetFreqs(term string) (tf, cf uint32)
	HasPositions() bool
	// OpenLeafPostList is open_leaf_postlist(term, need_read_pos); nil when
	// the term does not exist.
	// OpenLeafPostList 即 open_leaf_postlist(term, need_read_pos)；词不存在时
	// 返回 nil。
	OpenLeafPostList(term string, needReadPos bool) *LeafPostList
	OpenAllTerms(prefix string) TermListIter
	OpenValueList(slot uint32) ValueListIter
	GetValueLowerBound(slot uint32) string
	GetValueUpperBound(slot uint32) string
	GetValueFreq(slot uint32) uint32
	OpenTermList(did uint32) DocTermListIter
}

// LocalSubMatch is class LocalSubMatch.
// LocalSubMatch 即 class LocalSubMatch。
type LocalSubMatch struct {
	totalStats *WeightStats
	query      *Query
	qlen       uint32
	db         ShardDB
	wtFactory  Weight
	shardIndex uint32
}

// NewLocalSubMatch is LocalSubMatch(db, query, qlen, wt_factory, shard_index).
// NewLocalSubMatch 即 LocalSubMatch(db, query, qlen, wt_factory, shard_index)。
func NewLocalSubMatch(db ShardDB, query *Query, qlen uint32, wtFactory Weight, shardIndex uint32) *LocalSubMatch {
	return &LocalSubMatch{query: query, qlen: qlen, db: db, wtFactory: wtFactory, shardIndex: shardIndex}
}

// Resolve is LocalSubMatch::resolve.
// Resolve 即 LocalSubMatch::resolve。
func (l *LocalSubMatch) Resolve(estimateOp *EstimateOp) Estimates {
	dbSize := l.db.DocCount()
	dbFirst, dbLast := l.db.GetUsedDocIDRange()
	return estimateOp.Resolve(dbSize, dbFirst, dbLast)
}

// AccumulateStats is Weight::Internal::accumulate_stats for this shard
// (LocalSubMatch::prepare_match).
// AccumulateStats 即本分片的 Weight::Internal::accumulate_stats
// （LocalSubMatch::prepare_match）。
func (l *LocalSubMatch) AccumulateStats(stats *WeightStats, rset []uint32) error {
	stats.TotalLength += l.db.TotalLength()
	stats.CollectionSize += l.db.DocCount()
	stats.RSetSize += uint32(len(rset))
	stats.DBDocLengthLowerBound = minNonZero(stats.DBDocLengthLowerBound, l.db.DocLengthLowerBound())
	if ub := l.db.DocLengthUpperBound(); ub > stats.DBDocLengthUpperBound {
		stats.DBDocLengthUpperBound = ub
	}
	stats.DBUniqueTermsLower = minNonZero(stats.DBUniqueTermsLower, l.db.UniqueTermsLowerBound())
	if ub := l.db.UniqueTermsUpperBound(); ub > stats.DBUniqueTermsUpper {
		stats.DBUniqueTermsUpper = ub
	}
	for _, term := range stats.QueryTerms {
		tf, cf := l.db.GetFreqs(term)
		f := stats.TermFreqs[term]
		f.TermFreq += tf
		f.CollFreq += cf
		stats.TermFreqs[term] = f
	}
	for _, did := range rset {
		tl := l.db.OpenTermList(did)
		if tl == nil {
			continue
		}
		// termfreqs is iterated in term order; the term list is scanned once.
		// termfreqs 按词顺序遍历；词表只扫描一次。
		terms := append([]string{}, stats.QueryTerms...)
		sort.Strings(terms)
		for _, term := range terms {
			atEnd, err := tl.SkipTo(term)
			if err != nil {
				return err
			}
			if atEnd {
				break
			}
			if term == tl.CurrentTerm() {
				f := stats.TermFreqs[term]
				f.RelTermFreq++
				stats.TermFreqs[term] = f
			}
		}
	}
	return nil
}

// StartMatch is LocalSubMatch::start_match.
// StartMatch 即 LocalSubMatch::start_match。
func (l *LocalSubMatch) StartMatch(totalStats *WeightStats) { l.totalStats = totalStats }

// GetStats is LocalSubMatch::get_stats.
// GetStats 即 LocalSubMatch::get_stats。
func (l *LocalSubMatch) GetStats() *WeightStats { return l.totalStats }

// weightNeedsWdf is LocalSubMatch::weight_needs_wdf (BM25 needs the wdf).
// weightNeedsWdf 即 LocalSubMatch::weight_needs_wdf（BM25 需要 wdf）。
func (l *LocalSubMatch) weightNeedsWdf() bool { return true }

// ShardStats is the shard's document statistics for Weight::init_.
// ShardStats 是 Weight::init_ 使用的分片文档统计信息。
func (l *LocalSubMatch) ShardStats() ShardStats {
	return ShardStats{
		DocLengthLowerBound:   l.db.DocLengthLowerBound(),
		DocLengthUpperBound:   l.db.DocLengthUpperBound(),
		UniqueTermsLowerBound: l.db.UniqueTermsLowerBound(),
		UniqueTermsUpperBound: l.db.UniqueTermsUpperBound(),
	}
}

// GetPostlist is LocalSubMatch::get_postlist.
// GetPostlist 即 LocalSubMatch::get_postlist。
func (l *LocalSubMatch) GetPostlist(matcher PLTree) (PostListAndEstimate, uint32, error) {
	if l.query == nil || l.db.DocCount() == 0 {
		return PostListAndEstimate{}, 0, nil // MatchNothing（中文：匹配为空）
	}
	opt := newQueryOptimiser(l.db, l, matcher, l.shardIndex)
	factor := 1.0
	if _, isBool := l.wtFactory.(BoolWeight); isBool {
		factor = 0.0
	}
	plest, err := l.query.postlist(opt, factor, nil)
	if err != nil {
		return PostListAndEstimate{}, 0, err
	}
	totalSubqs := opt.totalSubqs
	if plest.Pl != nil {
		extraWt := InitWeightExtra(l.wtFactory, l.totalStats, l.qlen, l.ShardStats())
		if extraWt.GetMaxextra() != 0.0 {
			plest.Pl = NewExtraWeightPostList(plest.Pl, extraWt, matcher)
		}
	}
	return plest, totalSubqs, nil
}

// makeSynonymPostlist is LocalSubMatch::make_synonym_postlist.
// makeSynonymPostlist 即 LocalSubMatch::make_synonym_postlist。
func (l *LocalSubMatch) makeSynonymPostlist(pltree PLTree, orPl PostListAndEstimate, factor float64, termfreqs TermFreqs) PostListAndEstimate {
	needsDoclen := true // BM25Weight::get_sumpart_needs_doclength_()（中文：与 BM25Weight::get_sumpart_needs_doclength_() 对应）
	res := NewSynonymPostList(orPl.Pl, pltree, needsDoclen)
	// wt->init_(*total_stats, qlen, factor, termfreqs.termfreq,
	//           termfreqs.reltermfreq, termfreqs.collfreq, db); init(factor)
	// C++ 中对应的调用为 wt->init_(*total_stats, qlen, factor,
	// termfreqs.termfreq, termfreqs.reltermfreq, termfreqs.collfreq, db);
	// init(factor)。
	w := l.wtFactory.Clone()
	w.(weightIniter).initFreqs(l.totalStats, l.qlen, factor, termfreqs.TermFreq, termfreqs.RelTermFreq, termfreqs.CollFreq, l.ShardStats())
	w.Init(factor)
	res.SetWeight(w)
	return PostListAndEstimate{Pl: res, Est: orPl.Est}
}

// weightIniter is the Weight::init_ overload with explicit frequencies
// (used for synonym groups, which have no single term).
// weightIniter 是带显式词频的 Weight::init_ 重载
// （用于没有单个词的同义词组）。
type weightIniter interface {
	initFreqs(stats *WeightStats, queryLength uint32, factor float64, termfreq, reltermfreq, collfreq uint32, shard ShardStats)
}

func (w *weightBase) initFreqs(stats *WeightStats, queryLength uint32, factor float64, termfreq, reltermfreq, collfreq uint32, shard ShardStats) {
	// Synonym case: the doclength is an upper bound on the wdf
	// (SynonymPostList clamps the wdf to the doclength).
	// 同义词情形：文档长度是 wdf 的上界
	// （SynonymPostList 会把 wdf 限制在文档长度以内）。
	w.stats, w.shard = stats, shard
	w.collectionSize = stats.CollectionSize
	w.rsetSize = stats.RSetSize
	w.averageLength = stats.AverageLength()
	w.docLenUB = shard.DocLengthUpperBound
	w.wdfUpperBound = shard.DocLengthUpperBound
	w.docLenLB = shard.DocLengthLowerBound
	w.uniqUB = shard.UniqueTermsUpperBound
	w.uniqLB = shard.UniqueTermsLowerBound
	w.totalLength = stats.TotalLength
	w.dbDocLenUB = stats.DBDocLengthUpperBound
	w.dbUniqLB = stats.DBUniqueTermsLower
	w.dbUniqUB = stats.DBUniqueTermsUpper
	w.queryLength = queryLength
	w.wqf = 1
	w.termFreq, w.relTermFreq, w.collectionFreq = termfreq, reltermfreq, collfreq
}

// openPostList is LocalSubMatch::open_post_list.
// openPostList 即 LocalSubMatch::open_post_list。
func (l *LocalSubMatch) openPostList(term string, wqf uint32, factor float64, needPositions, compoundWeight bool, qopt *QueryOptimiser, lazy bool, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	weighted := false
	var pl *LeafPostList
	if term == "" {
		pl = l.db.OpenLeafPostList(term, false)
	} else {
		weighted = factor != 0.0
		hint := qopt.hint
		var ok bool
		if hint != nil {
			pl, ok = hint.OpenNearbyPostlist(term)
		}
		if hint == nil || !ok {
			pl = l.db.OpenLeafPostList(term, needPositions)
		}
		if pl != nil {
			qopt.setHint(pl)
		}
		if pl != nil && !needPositions {
			needWdf := (weighted || compoundWeight) && l.weightNeedsWdf()
			if !needWdf && pl.GetTermfreq() == qopt.dbSize {
				qopt.ownHint()
				pl = l.db.OpenLeafPostList("", false)
				pl.SetTerm(term)
			}
		}
	}
	if pl != nil && weighted {
		w := l.wtFactory.Clone()
		if !lazy {
			wi := w.(interface {
				prepareTerm(stats *WeightStats, queryLength uint32, term string, wqf, wdfUB uint32)
			})
			wi.prepareTerm(l.totalStats, l.qlen, term, wqf, pl.GetWDFUpperBound())
			w.Init(factor)
			if pl.GetTermfreq() > 0 {
				l.totalStats.SetMaxPart(term, w.GetMaxpart())
			}
		} else {
			w = &lazyWeight{pl: pl, realWt: w, stats: l.totalStats, qlen: l.qlen, wqf: wqf, factor: factor, shard: l}
		}
		pl.SetTermweight(w)
	}
	if termfreqs != nil {
		if term == "" {
			*termfreqs = TermFreqs{TermFreq: l.totalStats.CollectionSize, RelTermFreq: l.totalStats.RSetSize, CollFreq: uint32(l.totalStats.TotalLength)}
		} else if !lazy {
			*termfreqs = l.totalStats.TermFreqs[term]
		}
	}
	if pl == nil {
		return PostListAndEstimate{}, nil
	}
	first, last := pl.GetDocIDRange()
	var est *EstimateOp
	if !qopt.noEstimates {
		est = NewEstimateOpRange(pl.GetTermfreq(), first, last)
	}
	return PostListAndEstimate{Pl: pl, Est: est}, nil
}

// registerLazyPostlistForStats is LocalSubMatch::register_lazy_postlist_for_stats.
// registerLazyPostlistForStats 即
// LocalSubMatch::register_lazy_postlist_for_stats。
func (l *LocalSubMatch) registerLazyPostlistForStats(pl *LeafPostList, termfreqs *TermFreqs) {
	term := pl.Term()
	f, seen := l.totalStats.TermFreqs[term]
	if !seen {
		f.TermFreq = pl.GetTermfreq()
		f.CollFreq = pl.GetCollfreq()
	}
	l.totalStats.TermFreqs[term] = f
	if termfreqs != nil {
		*termfreqs = f
	}
}

// SetMaxPart is Weight::Internal::set_max_part.
// SetMaxPart 即 Weight::Internal::set_max_part。
func (s *WeightStats) SetMaxPart(term string, maxPart float64) {
	f, ok := s.TermFreqs[term]
	if ok {
		s.HaveMaxPart = true
		if maxPart > f.MaxPart {
			f.MaxPart = maxPart
		}
		s.TermFreqs[term] = f
	}
}

// lazyWeight is LocalSubMatch's LazyWeight: resolves the real term weight
// the first time get_maxpart is needed.
// lazyWeight 是 LocalSubMatch 的 LazyWeight：在首次需要 get_maxpart 时
// 才解析真正的词权重。
type lazyWeight struct {
	pl     *LeafPostList
	realWt Weight
	stats  *WeightStats
	qlen   uint32
	wqf    uint32
	factor float64
	shard  *LocalSubMatch
}

func (l *lazyWeight) Clone() Weight { panic("LazyWeight::clone") }
func (l *lazyWeight) Init(float64)  { panic("LazyWeight::init") }
func (l *lazyWeight) Name() string  { return "LazyWeight(" + l.realWt.Name() + ")" }
func (l *lazyWeight) GetSumpart(wdf, docLen, uniqueTerms, wdfDocMax uint32) float64 {
	panic("LazyWeight::get_sumpart")
}
func (l *lazyWeight) GetSumextra(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	panic("LazyWeight::get_sumextra")
}
func (l *lazyWeight) GetMaxextra() float64 { panic("LazyWeight::get_maxextra") }

// GetMaxpart is LeafPostList::resolve_lazy_termweight.
// GetMaxpart 即 LeafPostList::resolve_lazy_termweight。
func (l *lazyWeight) GetMaxpart() float64 {
	w := InitWeightTerm(l.realWt, l.stats, l.qlen, l.pl.Term(), l.wqf, l.pl.GetWDFUpperBound(), l.factor)
	l.pl.SetTermweight(w)
	if l.pl.GetTermfreq() > 0 {
		l.stats.SetMaxPart(l.pl.Term(), w.GetMaxpart())
	}
	return w.GetMaxpart()
}

// QueryOptimiser is class QueryOptimiser.
// QueryOptimiser 即 class QueryOptimiser。
type QueryOptimiser struct {
	localsubmatch  *LocalSubMatch
	totalSubqs     uint32
	hint           *LeafPostList
	hintOwned      bool
	noEstimates    bool
	NeedPositions  bool
	CompoundWeight bool
	ShardIndex     uint32
	db             ShardDB
	dbSize         uint32
	Matcher        PLTree
}

func newQueryOptimiser(db ShardDB, lsm *LocalSubMatch, matcher PLTree, shardIndex uint32) *QueryOptimiser {
	return &QueryOptimiser{localsubmatch: lsm, ShardIndex: shardIndex, db: db, dbSize: db.DocCount(), Matcher: matcher}
}

func (o *QueryOptimiser) incTotalSubqs()         { o.totalSubqs++ }
func (o *QueryOptimiser) setTotalSubqs(n uint32) { o.totalSubqs = n }
func (o *QueryOptimiser) setHint(pl *LeafPostList) {
	if o.hintOwned {
		o.hintOwned = false
	}
	o.hint = pl
}
func (o *QueryOptimiser) ownHint() { o.hintOwned = true }

// destroyPostlist is QueryOptimiser::destroy_postlist (ownership only; Go
// collects the list).
// destroyPostlist 即 QueryOptimiser::destroy_postlist（只涉及所有权；Go 会
// 垃圾回收该列表）。
func (o *QueryOptimiser) destroyPostlist(pl PostList) {
	if pl == nil {
		return
	}
	if leaf, ok := pl.(*LeafPostList); ok && leaf == o.hint {
		o.hintOwned = true
	} else if !o.hintOwned {
		o.hint = nil
	}
}

// needWdfForCompoundWeight is QueryOptimiser::need_wdf_for_compound_weight.
// needWdfForCompoundWeight 即 QueryOptimiser::need_wdf_for_compound_weight。
func (o *QueryOptimiser) needWdfForCompoundWeight() bool {
	return o.CompoundWeight && !o.localsubmatch.weightNeedsWdf()
}

// openPostList is QueryOptimiser::open_post_list.
// openPostList 即 QueryOptimiser::open_post_list。
func (o *QueryOptimiser) openPostList(term string, wqf uint32, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	return o.localsubmatch.openPostList(term, wqf, factor, o.NeedPositions, o.CompoundWeight, o, false, termfreqs)
}

// openLazyPostList is QueryOptimiser::open_lazy_post_list.
// openLazyPostList 即 QueryOptimiser::open_lazy_post_list。
func (o *QueryOptimiser) openLazyPostList(term string, wqf uint32, factor float64) (PostListAndEstimate, error) {
	return o.localsubmatch.openPostList(term, wqf, factor, o.NeedPositions, o.CompoundWeight, o, true, nil)
}

// ── Contexts ──────────────────────────────────────────────────────────────
// ── 上下文 ──────────────────────────────────────────────────────────────

// ctxPostlist is one entry of a Context: a postlist with its estimate.
// ctxPostlist 是 Context 中的一项：一个倒排表及其估计。
type ctxPostlist struct {
	pl  PostList
	est *EstimateOp
}

// Context is class Context: a flat list of postlists being combined.
// Context 即 class Context：一个正在被合并的倒排表扁平列表。
type Context struct {
	qopt          *QueryOptimiser
	pls           []ctxPostlist
	termfreqsList []TermFreqs
	first, last   uint32
}

func newContext(qopt *QueryOptimiser) Context {
	return Context{qopt: qopt, first: ^uint32(0), last: 0}
}

func (c *Context) addTermfreqs(termfreqs *TermFreqs) {
	if termfreqs != nil {
		c.termfreqsList = append(c.termfreqsList, *termfreqs)
	}
}

// addPostlist is Context::add_postlist(pl, estimate, termfreqs).
// addPostlist 即 Context::add_postlist(pl, estimate, termfreqs)。
func (c *Context) addPostlist(pl PostList, est *EstimateOp, termfreqs *TermFreqs) {
	c.addTermfreqs(termfreqs)
	if pl != nil {
		c.pls = append(c.pls, ctxPostlist{pl, est})
		f, l := pl.GetDocIDRange()
		if f < c.first {
			c.first = f
		}
		if l > c.last {
			c.last = l
		}
	}
}

func (c *Context) addPLE(p PostListAndEstimate, termfreqs *TermFreqs) {
	c.addPostlist(p.Pl, p.Est, termfreqs)
}

func (c *Context) empty() bool { return len(c.pls) == 0 }
func (c *Context) size() int   { return len(c.pls) }

// shrink is Context::shrink.
// shrink 即 Context::shrink。
func (c *Context) shrink(newSize int) {
	if newSize >= len(c.pls) {
		return
	}
	for _, e := range c.pls[newSize:] {
		c.qopt.destroyPostlist(e.pl)
	}
	c.pls = c.pls[:newSize]
}

// expandWildcard is Context::expand_wildcard.
// expandWildcard 即 Context::expand_wildcard。
func (c *Context) expandWildcard(q *Query, factor float64, termfreqs *TermFreqs) error {
	t := c.qopt.db.OpenAllTerms(q.Pattern[:fixedPrefixLen(q)])
	defer releaseTerms(t)
	skipUcase := fixedPrefixLen(q) == 0
	maxType := q.MaxType
	expansionsLeft := q.MaxExpansion
	if expansionsLeft == 0 {
		expansionsLeft = ^uint32(0)
	}
	for {
		atEnd, err := t.Next()
		if err != nil {
			return err
		}
		if atEnd {
			break
		}
		term := t.CurrentTerm()
		if skipUcase && term[0] >= 'A' {
			skipUcase = false
			if term[0] <= 'Z' {
				atEnd, err = t.SkipTo("[")
				if err != nil {
					return err
				}
				if atEnd {
					break
				}
				term = t.CurrentTerm()
			}
		}
		if !q.wildcardTestPrefixKnown(term) {
			continue
		}
		if maxType < WildLimitMostFrequent {
			if expansionsLeft == 0 {
				if maxType == WildLimitFirst {
					break
				}
				return ErrWildcardExpansion
			}
			expansionsLeft--
		}
		p, err := c.qopt.openLazyPostList(term, 1, factor)
		if err != nil {
			return err
		}
		c.addPLE(p, nil)
	}
	if maxType == WildLimitMostFrequent {
		setSize := int(q.MaxExpansion)
		if c.size() > setSize {
			nthElementByTermfreq(c.pls, setSize)
			c.shrink(setSize)
		}
	}
	pls := append([]ctxPostlist{}, c.pls...)
	for _, e := range pls {
		if leaf, ok := e.pl.(*LeafPostList); ok {
			c.qopt.localsubmatch.registerLazyPostlistForStats(leaf, termfreqs)
		}
		c.addTermfreqs(termfreqs)
	}
	return nil
}

// expandEditDistance is Context::expand_edit_distance.
// expandEditDistance 即 Context::expand_edit_distance。
func (c *Context) expandEditDistance(q *Query, factor float64, termfreqs *TermFreqs) error {
	pfx := q.Pattern[:q.FixedPrefixLen]
	t := c.qopt.db.OpenAllTerms(pfx)
	defer releaseTerms(t)
	skipUcase := pfx == ""
	maxType := q.MaxType
	expansionsLeft := q.MaxExpansion
	if expansionsLeft == 0 {
		expansionsLeft = ^uint32(0)
	}
	for {
		atEnd, err := t.Next()
		if err != nil {
			return err
		}
		if atEnd {
			break
		}
		term := t.CurrentTerm()
		if len(term) < len(pfx) || term[:len(pfx)] != pfx {
			break
		}
		if skipUcase && term[0] >= 'A' {
			skipUcase = false
			if term[0] <= 'Z' {
				atEnd, err = t.SkipTo("[")
				if err != nil {
					return err
				}
				if atEnd {
					break
				}
				term = t.CurrentTerm()
			}
		}
		if q.editDistanceTest(term) <= 0 {
			continue
		}
		if maxType < WildLimitMostFrequent {
			if expansionsLeft == 0 {
				if maxType == WildLimitFirst {
					break
				}
				return ErrWildcardExpansion
			}
			expansionsLeft--
		}
		p, err := c.qopt.openLazyPostList(term, 1, factor)
		if err != nil {
			return err
		}
		c.addPLE(p, nil)
	}
	if maxType == WildLimitMostFrequent {
		setSize := int(q.MaxExpansion)
		if c.size() > setSize {
			nthElementByTermfreq(c.pls, setSize)
			c.shrink(setSize)
		}
	}
	pls := append([]ctxPostlist{}, c.pls...)
	for _, e := range pls {
		if leaf, ok := e.pl.(*LeafPostList); ok {
			c.qopt.localsubmatch.registerLazyPostlistForStats(leaf, termfreqs)
		}
		c.addTermfreqs(termfreqs)
	}
	return nil
}

// nthElementByTermfreq partially orders pls so that the first n entries are
// the n with the largest term frequency (nth_element with
// ComparePostListTermFreqAscending).
// nthElementByTermfreq 对 pls 部分排序，使前 n 项是词频最大的 n 项
// （相当于带 ComparePostListTermFreqAscending 的 nth_element）。
func nthElementByTermfreq(pls []ctxPostlist, n int) {
	if n <= 0 || n >= len(pls) {
		return
	}
	sort.Slice(pls, func(i, j int) bool {
		return pls[i].pl.GetTermfreq() > pls[j].pl.GetTermfreq()
	})
}

// orEstimateTermfreqs is OrContext::estimate_termfreqs.
// orEstimateTermfreqs 即 OrContext::estimate_termfreqs。
func (c *OrContext) estimateTermfreqs(termfreqs *TermFreqs) {
	freqs := c.termfreqsList[0]
	stats := c.qopt.localsubmatch.GetStats()
	scale := 1.0 / float64(stats.CollectionSize)
	pEst := float64(freqs.TermFreq) * scale
	rtfScale := 0.0
	if stats.RSetSize != 0 {
		rtfScale = 1.0 / float64(stats.RSetSize)
	}
	prEst := float64(freqs.RelTermFreq) * rtfScale
	cfScale := 0.0
	if stats.TotalLength != 0 {
		cfScale = 1.0 / float64(stats.TotalLength)
	}
	pcEst := float64(freqs.CollFreq) * cfScale
	for _, f := range c.termfreqsList[1:] {
		pI := float64(f.TermFreq) * scale
		pEst += pI - pEst*pI
		pcI := float64(f.CollFreq) * cfScale
		pcEst += pcI - pcEst*pcI
		if stats.RSetSize != 0 {
			prI := float64(f.RelTermFreq) * rtfScale
			prEst += prI - prEst*prI
		}
	}
	*termfreqs = TermFreqs{
		TermFreq:    uint32(pEst*float64(stats.CollectionSize) + 0.5),
		RelTermFreq: uint32(prEst*float64(stats.RSetSize) + 0.5),
		CollFreq:    uint32(pcEst*float64(stats.TotalLength) + 0.5),
	}
}

// OrContext is class OrContext.
// OrContext 即 class OrContext。
type OrContext struct {
	Context
}

func newOrContext(qopt *QueryOptimiser) *OrContext {
	return &OrContext{Context: newContext(qopt)}
}

// selectEliteSet is OrContext::select_elite_set.
// selectEliteSet 即 OrContext::select_elite_set。
func (c *OrContext) selectEliteSet(setSize, outOf int) {
	begin := len(c.pls) - outOf
	sub := c.pls[begin:]
	nthElementByMaxWeight(sub, setSize)
	c.shrink(len(c.pls) - outOf + setSize)
}

// postlist is OrContext::postlist(termfreqs, bool_or).
// postlist 即 OrContext::postlist(termfreqs, bool_or)。
func (c *OrContext) postlist(termfreqs *TermFreqs, boolOr bool) PostListAndEstimate {
	if len(c.termfreqsList) != 0 && termfreqs != nil {
		c.estimateTermfreqs(termfreqs)
	}
	switch len(c.pls) {
	case 0:
		return PostListAndEstimate{}
	case 1:
		pl := c.pls[0]
		c.pls = nil
		return PostListAndEstimate{Pl: pl.pl, Est: pl.est}
	}
	var est *EstimateOp
	if !c.qopt.noEstimates {
		est = NewEstimateOpN(EstOr, c.first, c.last, estimatesOf(c.pls))
	}
	if boolOr {
		pl := NewBoolOrPostList(postlistsOf(c.pls), c.qopt.dbSize)
		c.pls = nil
		return PostListAndEstimate{Pl: pl, Est: est}
	}
	pls := postlistsOf(c.pls)
	// Heap::make with ComparePostListTermFreqAscending: the heap keeps the
	// smallest term frequency at the front, so the two rarest lists are
	// merged first and the tree stays balanced.
	// 使用 ComparePostListTermFreqAscending 的 Heap::make：堆的最前面保持
	// 最小词频，因此两个最稀有的列表先合并，树保持平衡。
	heapMakeTermfreq(pls)
	for {
		r := pls[0]
		heapPopTermfreq(pls)
		pls = pls[:len(pls)-1]
		pl := NewOrPostList(pls[0], r, c.qopt.Matcher)
		if len(pls) == 1 {
			return PostListAndEstimate{Pl: pl, Est: est}
		}
		pls[0] = pl
		heapReplaceTermfreq(pls)
	}
}

// postlistMax is OrContext::postlist_max.
// postlistMax 即 OrContext::postlist_max。
func (c *OrContext) postlistMax() PostListAndEstimate {
	switch len(c.pls) {
	case 0:
		return PostListAndEstimate{}
	case 1:
		pl := c.pls[0]
		c.pls = nil
		return PostListAndEstimate{Pl: pl.pl, Est: pl.est}
	}
	pls := postlistsOf(c.pls)
	sort.Slice(pls, func(i, j int) bool { return pls[i].GetTermfreq() > pls[j].GetTermfreq() })
	pl := NewMaxPostList(pls, c.qopt.Matcher, c.qopt.dbSize)
	var est *EstimateOp
	if !c.qopt.noEstimates {
		est = NewEstimateOpN(EstOr, c.first, c.last, estimatesOf(c.pls))
	}
	c.pls = nil
	return PostListAndEstimate{Pl: pl, Est: est}
}

func postlistsOf(pls []ctxPostlist) []PostList {
	out := make([]PostList, len(pls))
	for i, e := range pls {
		out[i] = e.pl
	}
	return out
}

func estimatesOf(pls []ctxPostlist) []*EstimateOp {
	out := make([]*EstimateOp, len(pls))
	for i, e := range pls {
		out[i] = e.est
	}
	return out
}

// nthElementByMaxWeight orders sub so its first n entries are the n of
// greatest max weight (nth_element with CmpMaxOrTerms).
// nthElementByMaxWeight 对 sub 排序，使其前 n 项是最大权重最大的 n 项
// （相当于带 CmpMaxOrTerms 的 nth_element）。
func nthElementByMaxWeight(sub []ctxPostlist, n int) {
	if n <= 0 || n >= len(sub) {
		return
	}
	sort.SliceStable(sub, func(i, j int) bool {
		return sub[i].pl.RecalcMaxWeight() > sub[j].pl.RecalcMaxWeight()
	})
}

// ── term-frequency heap used by OrContext::postlist ──────────────────────
// ── OrContext::postlist 使用的词频堆 ─────────────────────────────────────

func heapLessTermfreq(pls []PostList, i, j int) bool {
	return pls[i].GetTermfreq() < pls[j].GetTermfreq()
}

func heapSiftDownTermfreq(pls []PostList, i int) {
	n := len(pls)
	for {
		l := 2*i + 1
		if l >= n {
			return
		}
		best := l
		if r := l + 1; r < n && heapLessTermfreq(pls, r, l) {
			best = r
		}
		if !heapLessTermfreq(pls, best, i) {
			return
		}
		pls[i], pls[best] = pls[best], pls[i]
		i = best
	}
}

func heapMakeTermfreq(pls []PostList) {
	for i := len(pls)/2 - 1; i >= 0; i-- {
		heapSiftDownTermfreq(pls, i)
	}
}

func heapPopTermfreq(pls []PostList) {
	n := len(pls)
	pls[0], pls[n-1] = pls[n-1], pls[0]
	heapSiftDownTermfreq(pls[:n-1], 0)
}

func heapReplaceTermfreq(pls []PostList) { heapSiftDownTermfreq(pls, 0) }

// XorContext is class XorContext.
// XorContext 即 class XorContext。
type XorContext struct {
	Context
}

func newXorContext(qopt *QueryOptimiser) *XorContext {
	return &XorContext{Context: newContext(qopt)}
}

// postlist is XorContext::postlist.
// postlist 即 XorContext::postlist。
func (c *XorContext) postlist(termfreqs *TermFreqs) PostListAndEstimate {
	if len(c.pls) == 0 {
		return PostListAndEstimate{}
	}
	if termfreqs != nil {
		stats := c.qopt.localsubmatch.GetStats()
		freqs := c.termfreqsList[0]
		scale := 1.0 / float64(stats.CollectionSize)
		pEst := float64(freqs.TermFreq) * scale
		rtfScale := 0.0
		if stats.RSetSize != 0 {
			rtfScale = 1.0 / float64(stats.RSetSize)
		}
		prEst := float64(freqs.RelTermFreq) * rtfScale
		cfScale := 0.0
		if stats.TotalLength != 0 {
			cfScale = 1.0 / float64(stats.TotalLength)
		}
		pcEst := float64(freqs.CollFreq) * cfScale
		for _, f := range c.termfreqsList[1:] {
			pI := float64(f.TermFreq) * scale
			pEst += pI - 2.0*pEst*pI
			pcI := float64(f.CollFreq) * cfScale
			pcEst += pcI - 2.0*pcEst*pcI
			if stats.RSetSize != 0 {
				prI := float64(f.RelTermFreq) * rtfScale
				prEst += prI - 2.0*prEst*prI
			}
		}
		*termfreqs = TermFreqs{
			TermFreq:    uint32(pEst*float64(stats.CollectionSize) + 0.5),
			RelTermFreq: uint32(prEst*float64(stats.RSetSize) + 0.5),
			CollFreq:    uint32(pcEst*float64(stats.TotalLength) + 0.5),
		}
	}
	var est *EstimateOp
	if !c.qopt.noEstimates {
		est = NewEstimateOpN(EstXor, c.first, c.last, estimatesOf(c.pls))
	}
	pl := NewXorPostList(postlistsOf(c.pls), c.qopt.Matcher, c.qopt.dbSize)
	c.pls = nil
	return PostListAndEstimate{Pl: pl, Est: est}
}

// posFilter is class PosFilter.
// posFilter 即 class PosFilter。
type posFilter struct {
	op         QueryOpK
	begin, end int
	window     uint32
}

// postlist is PosFilter::postlist.
// postlist 即 PosFilter::postlist。
func (f *posFilter) postlist(pl PostList, est *EstimateOp, pls []PostList, pltree PLTree, termfreqs *TermFreqs) PostListAndEstimate {
	terms := pls[f.begin:f.end]
	if f.op == QNear {
		if termfreqs != nil {
			termfreqs.Div(2)
		}
		if est != nil {
			est = NewEstimateOp1(EstNear, est)
		}
		pl = NewNearPostList(pl, est, f.window, terms, pltree)
	} else if int(f.window) != f.end-f.begin {
		if termfreqs != nil {
			termfreqs.Div(3)
		}
		if est != nil {
			est = NewEstimateOp1(EstPhrase, est)
		}
		pl = NewPhrasePostList(pl, est, f.window, terms, pltree)
	} else {
		if termfreqs != nil {
			termfreqs.Div(4)
		}
		if est != nil {
			est = NewEstimateOp1(EstExactPhrase, est)
		}
		pl = NewExactPhrasePostList(pl, est, terms, pltree)
	}
	return PostListAndEstimate{Pl: pl, Est: est}
}

// AndContext is class AndContext.
// AndContext 即 class AndContext。
type AndContext struct {
	Context
	posFilters []posFilter
	notCtx     *OrContext
	maybeCtx   *OrContext
	matchAll   bool
}

func newAndContext(qopt *QueryOptimiser) *AndContext {
	c := &AndContext{Context: newContext(qopt)}
	c.first, c.last = 1, ^uint32(0)
	return c
}

// addPostlist is AndContext::add_postlist; it reports whether to continue
// adding subqueries.
// addPostlist 即 AndContext::add_postlist；它报告是否应继续添加子查询。
func (c *AndContext) addPostlist(pl PostList, est *EstimateOp, termfreqs *TermFreqs) bool {
	c.addTermfreqs(termfreqs)
	if pl != nil {
		if len(c.pls) == 0 && len(c.termfreqsList) > 1 {
			c.qopt.destroyPostlist(pl)
			return true
		}
		c.pls = append(c.pls, ctxPostlist{pl, est})
		plFirst, plLast := c.first, c.last
		f, l := pl.GetDocIDRange()
		if f > plFirst {
			plFirst = f
		}
		if l < plLast {
			plLast = l
		}
		c.first, c.last = plFirst, plLast
		if c.first <= c.last {
			return true
		}
	}
	c.shrink(0)
	c.matchAll = false
	return termfreqs != nil
}

// addPosFilter is AndContext::add_pos_filter.
// addPosFilter 即 AndContext::add_pos_filter。
func (c *AndContext) addPosFilter(op QueryOpK, nSubqs int, window uint32) {
	end := len(c.pls)
	c.posFilters = append(c.posFilters, posFilter{op, end - nSubqs, end, window})
}

func (c *AndContext) getNotCtx() *OrContext {
	if c.notCtx == nil {
		c.notCtx = newOrContext(c.qopt)
	}
	return c.notCtx
}

func (c *AndContext) getMaybeCtx() *OrContext {
	if c.maybeCtx == nil {
		c.maybeCtx = newOrContext(c.qopt)
	}
	return c.maybeCtx
}

// estimateAndNot is estimate_and_not.
// estimateAndNot 即 estimate_and_not。
func estimateAndNot(l, r float64, n uint64) uint32 {
	return uint32(l*float64(n-uint64(r))/float64(n) + 0.5)
}

// postlist is AndContext::postlist.
// postlist 即 AndContext::postlist。
func (c *AndContext) postlist(termfreqs *TermFreqs) PostListAndEstimate {
	matcher := c.qopt.Matcher
	dbSize := c.qopt.dbSize
	if termfreqs != nil {
		freqs := c.termfreqsList[0]
		freqest := float64(freqs.TermFreq)
		relfreqest := float64(freqs.RelTermFreq)
		collfreqest := float64(freqs.CollFreq)
		stats := c.qopt.localsubmatch.GetStats()
		for _, f := range c.termfreqsList[1:] {
			freqest *= float64(f.TermFreq) / float64(stats.CollectionSize)
			if stats.TotalLength != 0 {
				collfreqest *= float64(f.CollFreq) / float64(stats.TotalLength)
			}
			if stats.RSetSize != 0 {
				relfreqest *= float64(f.RelTermFreq) / float64(stats.RSetSize)
			}
		}
		*termfreqs = TermFreqs{
			TermFreq:    uint32(freqest + 0.5),
			RelTermFreq: uint32(relfreqest + 0.5),
			CollFreq:    uint32(collfreqest + 0.5),
		}
	}
	var pl PostList
	var est *EstimateOp
	switch len(c.pls) {
	case 0:
		if !c.matchAll {
			return PostListAndEstimate{}
		}
		p, err := c.qopt.openPostList("", 0, 0.0, nil)
		if err != nil {
			return PostListAndEstimate{}
		}
		pl, est = p.Pl, p.Est
	case 1:
		pl, est = c.pls[0].pl, c.pls[0].est
	default:
		pl = NewAndPostList(postlistsOf(c.pls), matcher)
		if !c.qopt.noEstimates {
			est = NewEstimateOpN(EstAnd, c.first, c.last, estimatesOf(c.pls))
		}
	}
	if c.notCtx != nil && !c.notCtx.empty() {
		if !(c.notCtx.last < c.first || c.notCtx.first > c.last) {
			var rFreqs TermFreqs
			var rhs PostListAndEstimate
			if termfreqs != nil {
				rhs = c.notCtx.postlist(&rFreqs, true)
			} else {
				rhs = c.notCtx.postlist(nil, true)
			}
			if termfreqs != nil && rhs.Pl != nil {
				stats := c.qopt.localsubmatch.GetStats()
				termfreqs.TermFreq = estimateAndNot(float64(termfreqs.TermFreq), float64(rFreqs.TermFreq), uint64(stats.CollectionSize))
				if stats.TotalLength != 0 {
					termfreqs.CollFreq = estimateAndNot(float64(termfreqs.CollFreq), float64(rFreqs.CollFreq), stats.TotalLength)
				}
				if stats.RSetSize != 0 {
					termfreqs.RelTermFreq = estimateAndNot(float64(termfreqs.RelTermFreq), float64(rFreqs.RelTermFreq), uint64(stats.RSetSize))
				}
			}
			if rhs.Pl != nil {
				pl = NewAndNotPostList(pl, rhs.Pl, dbSize)
				if !c.qopt.noEstimates {
					est = NewEstimateOp2(EstAndNot, c.first, c.last, est, rhs.Est)
				}
			}
		}
		c.notCtx = nil
	}
	pls := postlistsOf(c.pls)
	for i := range c.posFilters {
		f := &c.posFilters[i]
		p := f.postlist(pl, est, pls, matcher, termfreqs)
		pl, est = p.Pl, p.Est
	}
	c.pls = nil
	if c.maybeCtx != nil && !c.maybeCtx.empty() {
		if !(c.maybeCtx.last < c.first || c.maybeCtx.first > c.last) {
			save := c.qopt.noEstimates
			c.qopt.noEstimates = true
			rhs := c.maybeCtx.postlist(termfreqs, false)
			c.qopt.noEstimates = save
			if rhs.Pl != nil {
				pl = NewAndMaybePostList(pl, rhs.Pl, matcher)
			}
		}
		c.maybeCtx = nil
	}
	return PostListAndEstimate{Pl: pl, Est: est}
}
