// Copyright (C) 2006,2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2019,2021,2022,2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/queryinternal.cc — QueryWildcard's
// pattern analysis (head/prefix/tail/suffix/min_len/max_len/min_check_len) and
// test_prefix_known / test_wildcard_, QueryEditDistance::test, and the
// per-operator postlist() / postlist_sub_and_like / postlist_sub_or_like /
// postlist_sub_bool_or_like / postlist_sub_xor builders (QueryTerm,
// QueryScaleWeight, QueryValueRange/LE/GE, QueryWildcard, QueryEditDistance,
// QueryBranch::do_bool_or_like / do_or_like / do_synonym / do_max,
// QueryAndLike, QueryOr, QueryAndNot, QueryXor, QueryAndMaybe, QueryFilter,
// QueryWindowed::postlist_windowed, QueryPhrase, QueryNear, QueryEliteSet,
// QuerySynonym, QueryMax) and estimate_range_freq / string_frac.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：api/queryinternal.cc —— QueryWildcard 的模式分析
// （head/prefix/tail/suffix/min_len/max_len/min_check_len）以及
// test_prefix_known / test_wildcard_、QueryEditDistance::test，还有各运算符的
// postlist() / postlist_sub_and_like / postlist_sub_or_like /
// postlist_sub_bool_or_like / postlist_sub_xor 构建函数（QueryTerm、
// QueryScaleWeight、QueryValueRange/LE/GE、QueryWildcard、QueryEditDistance、
// QueryBranch::do_bool_or_like / do_or_like / do_synonym / do_max、
// QueryAndLike、QueryOr、QueryAndNot、QueryXor、QueryAndMaybe、QueryFilter、
// QueryWindowed::postlist_windowed、QueryPhrase、QueryNear、QueryEliteSet、
// QuerySynonym、QueryMax），以及 estimate_range_freq / string_frac。

package matcher

import (
	"math"
	"strings"
	"unicode/utf8"
)

const maxUTF8Len = 4

// wildcard analysis (QueryWildcard::QueryWildcard).
// 通配符分析（QueryWildcard::QueryWildcard）。
type wildcardInfo struct {
	prefix, suffix              string
	head, tail                  int
	minLen, maxLen, minCheckLen int
	fixedPrefixLen              int
}

// prepareWildcard computes the pattern analysis of a QueryWildcard: pattern
// is the full term pattern (field prefix already prepended), flags the
// WILDCARD_PATTERN_* bits.
// prepareWildcard 计算 QueryWildcard 的模式分析：pattern 是完整的词项模式
// （已前置字段前缀），flags 是 WILDCARD_PATTERN_* 位。
func prepareWildcard(pattern string, flags uint32) wildcardInfo {
	w := wildcardInfo{}
	if flags == 0 {
		w.head = len(pattern)
		w.minLen = len(pattern)
		w.maxLen = math.MaxInt32
		w.prefix = pattern
		w.fixedPrefixLen = len(pattern)
		return w
	}
	var sb strings.Builder
	i := 0
foundSpecial:
	for i != len(pattern) {
		switch pattern[i] {
		case '*':
			if flags&WildPatternMulti != 0 {
				break foundSpecial
			}
		case '?':
			if flags&WildPatternSingle != 0 {
				break foundSpecial
			}
		}
		sb.WriteByte(pattern[i])
		i++
		w.head = i
	}
	w.prefix = sb.String()
	w.minLen, w.maxLen = len(w.prefix), len(w.prefix)
	w.tail = i
	w.fixedPrefixLen = i
	qmCount := 0
	hadStar := false
	var suffix []byte
	for ; i != len(pattern); i++ {
		defaultCase := false
		switch pattern[i] {
		case '*':
			if flags&WildPatternMulti == 0 {
				defaultCase = true
				break
			}
			hadStar = true
			w.tail = i + 1
			if len(suffix) != 0 {
				w.minCheckLen = 0
				suffix = suffix[:0]
			}
		case '?':
			if flags&WildPatternSingle == 0 {
				defaultCase = true
				break
			}
			w.tail = i + 1
			if len(suffix) != 0 {
				w.minCheckLen = 0
				suffix = suffix[:0]
			}
			qmCount++
			w.minLen++
			w.maxLen += maxUTF8Len
		default:
			defaultCase = true
		}
		if defaultCase {
			suffix = append(suffix, pattern[i])
			w.minLen++
			w.maxLen++
		}
	}
	w.suffix = string(suffix)
	if hadStar {
		w.maxLen = math.MaxInt32
	} else if qmCount > 1 {
		w.minCheckLen = 0
	} else if qmCount == 1 {
		w.minCheckLen = w.minLen + 1
	}
	return w
}

// fixedPrefixLen is QueryWildcard::get_fixed_prefix(): the length of the
// literal head of the pattern.
// fixedPrefixLen 对应 QueryWildcard::get_fixed_prefix()：模式中字面前缀头部的长度。
func fixedPrefixLen(q *Query) int {
	if q.wild.prefix != "" || q.wild.head != 0 || q.wild.maxLen != 0 {
		return q.wild.fixedPrefixLen
	}
	return len(q.Pattern)
}

// testWildcard is QueryWildcard::test_wildcard_.
// testWildcard 对应 QueryWildcard::test_wildcard_。
func (q *Query) testWildcard(candidate string, o, p, i int) bool {
	pattern := q.Pattern
	for ; i != q.wild.tail; i++ {
		if q.WildFlags&WildPatternMulti != 0 && pattern[i] == '*' {
			i++
			if i == q.wild.tail {
				return true
			}
			for testO := o; testO <= p; testO++ {
				if q.testWildcard(candidate, testO, p, i) {
					return true
				}
			}
			return false
		}
		if o == p {
			return false
		}
		if q.WildFlags&WildPatternSingle != 0 && pattern[i] == '?' {
			b := candidate[o]
			if b < 0xc0 {
				o++
				continue
			}
			var seqlen int
			switch {
			case b < 0xe0:
				seqlen = 2
			case b < 0xf0:
				seqlen = 3
			default:
				seqlen = 4
			}
			if p-o < seqlen {
				return false
			}
			o += seqlen
			continue
		}
		if pattern[i] != candidate[o] {
			return false
		}
		o++
	}
	return o == p
}

// wildcardTestPrefixKnown is QueryWildcard::test_prefix_known.
// wildcardTestPrefixKnown 对应 QueryWildcard::test_prefix_known。
func (q *Query) wildcardTestPrefixKnown(candidate string) bool {
	if len(candidate) < q.wild.minLen || len(candidate) > q.wild.maxLen {
		return false
	}
	if !strings.HasSuffix(candidate, q.wild.suffix) {
		return false
	}
	if len(candidate) < q.wild.minCheckLen {
		return true
	}
	return q.testWildcard(candidate, len(q.wild.prefix), len(candidate)-len(q.wild.suffix), q.wild.head)
}

// editDistanceTest is QueryEditDistance::test: edist + 1 when within the
// threshold, else 0.
// editDistanceTest 对应 QueryEditDistance::test：在阈值内返回 edist + 1，
// 否则返回 0。
func (q *Query) editDistanceTest(candidate string) int {
	threshold := int(q.Threshold)
	edist := editDistanceLimit(q.Pattern, candidate, threshold)
	if edist <= threshold {
		return edist + 1
	}
	return 0
}

// editDistanceLimit is a bounded Levenshtein distance (edcalc).
// editDistanceLimit 是有上界的 Levenshtein 距离计算（edcalc）。
func editDistanceLimit(a, b string, limit int) int {
	ar, br := []rune(a), []rune(b)
	if absInt(len(ar)-len(br)) > limit {
		return limit + 1
	}
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		rowMin := cur[0]
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			v := prev[j-1] + cost
			if prev[j]+1 < v {
				v = prev[j] + 1
			}
			if cur[j-1]+1 < v {
				v = cur[j-1] + 1
			}
			cur[j] = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > limit {
			return limit + 1
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// Prepare analyses wildcard / edit-distance nodes (done once per query).
// Prepare 分析通配符/编辑距离节点（每个查询执行一次）。
func (q *Query) Prepare() {
	if q.Op == QWildcard {
		q.wild = prepareWildcard(q.Pattern, q.WildFlags)
	}
	for _, s := range q.Sub {
		s.Prepare()
	}
}

// string_frac is string_frac.
// stringFrac 对应 string_frac。
func stringFrac(s string, prefix int) float64 {
	var r, f float64 = 0, 1.0
	for i := prefix; i != len(s); i++ {
		f /= 256.0
		r += float64(s[i]) * f
	}
	return r
}

// estimateRangeFreq is estimate_range_freq.
// estimateRangeFreq 对应 estimate_range_freq。
func estimateRangeFreq(lo, hi, begin string, end *string, valueFreq uint32) uint32 {
	commonPrefixLen := -1
	for {
		commonPrefixLen++
		if commonPrefixLen == len(lo) {
			if commonPrefixLen != len(hi) {
				break
			}
			return valueFreq
		}
		if lo[commonPrefixLen] != hi[commonPrefixLen] {
			break
		}
	}
	l := stringFrac(lo, commonPrefixLen)
	h := stringFrac(hi, commonPrefixLen)
	denom := h - l
	if denom == 0.0 {
		return valueFreq / 2
	}
	b := l
	if begin > lo {
		b = stringFrac(begin, commonPrefixLen)
	}
	e := h
	if end != nil && *end < hi {
		e = stringFrac(*end, commonPrefixLen)
	}
	est := (e - b) / denom * float64(valueFreq)
	return uint32(est + 0.5)
}

// ── per-operator builders ─────────────────────────────────────────────────
// ── 各运算符构建函数 ─────────────────────────────────────────────────────

// postlist is Query::Internal::postlist.
// postlist 对应 Query::Internal::postlist。
func (q *Query) postlist(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	switch q.Op {
	case QTerm:
		if factor != 0.0 {
			qopt.incTotalSubqs()
		}
		return qopt.openPostList(q.Term, q.Wqf, factor, termfreqs)
	case QScaleWeight:
		return q.Sub[0].postlist(qopt, factor*q.Scale, termfreqs)
	case QValueRange:
		return q.valueRangePostlist(qopt, factor, termfreqs)
	case QValueLE:
		return q.valueLEPostlist(qopt, factor, termfreqs)
	case QValueGE:
		return q.valueGEPostlist(qopt, factor, termfreqs)
	case QWildcard:
		return q.wildcardPostlist(qopt, factor, termfreqs, false)
	case QEditDistance:
		return q.wildcardPostlist(qopt, factor, termfreqs, true)
	case QAnd, QFilter, QPhrase, QNear, QAndNot, QAndMaybe:
		ctx := newAndContext(qopt)
		if !q.subAndLike(ctx, qopt, factor, termfreqs) {
			return PostListAndEstimate{}, nil
		}
		return ctx.postlist(termfreqs), nil
	case QOr:
		ctx := newOrContext(qopt)
		if factor == 0.0 {
			q.doBoolOrLike(ctx, qopt, termfreqs, 0)
			return ctx.postlist(termfreqs, true), nil
		}
		q.doOrLike(ctx, qopt, factor, termfreqs, 0, 0, false)
		return ctx.postlist(termfreqs, false), nil
	case QXor:
		ctx := newXorContext(qopt)
		for _, s := range q.Sub {
			p, err := s.postlist(qopt, factor, termfreqs)
			if err != nil {
				return PostListAndEstimate{}, err
			}
			ctx.addPLE(p, termfreqs)
		}
		return ctx.postlist(termfreqs), nil
	case QEliteSet:
		ctx := newOrContext(qopt)
		q.doOrLike(ctx, qopt, factor, termfreqs, q.SetSize, 0, false)
		return ctx.postlist(termfreqs, false), nil
	case QSynonym:
		save := qopt.totalSubqs
		if factor != 0.0 {
			save++
		}
		p, err := q.doSynonym(qopt, factor, termfreqs)
		if err != nil {
			return PostListAndEstimate{}, err
		}
		qopt.setTotalSubqs(save)
		return p, nil
	case QMax:
		save := qopt.totalSubqs
		if factor != 0.0 {
			save++
		}
		p, err := q.doMax(qopt, factor, termfreqs)
		if err != nil {
			return PostListAndEstimate{}, err
		}
		qopt.setTotalSubqs(save)
		return p, nil
	}
	return PostListAndEstimate{}, nil
}

// subAndLike is Query::Internal::postlist_sub_and_like and its overrides.
// subAndLike 对应 Query::Internal::postlist_sub_and_like 及其重写。
func (q *Query) subAndLike(ctx *AndContext, qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) bool {
	if isBranch(q.Op) && len(q.Sub) == 0 {
		// A branch with no subqueries is MatchNothing (QueryAndLike::done
		// returns nullptr, which makes the enclosing AND MatchNothing too).
		// 没有子查询的分支是 MatchNothing（QueryAndLike::done 返回 nullptr，
		// 这也会使外层 AND 成为 MatchNothing）。
		return false
	}
	switch q.Op {
	case QTerm:
		if q.Term == "" && termfreqs == nil {
			ctx.matchAll = true
			return true
		}
	case QScaleWeight:
		return q.Sub[0].subAndLike(ctx, qopt, factor*q.Scale, termfreqs)
	case QAnd, QFilter:
		f := factor
		for _, s := range q.Sub {
			if !s.subAndLike(ctx, qopt, f, termfreqs) {
				return false
			}
			if q.Op == QFilter {
				f = 0.0
			}
		}
		return true
	case QAndNot:
		if !q.Sub[0].subAndLike(ctx, qopt, factor, termfreqs) {
			return false
		}
		q.doBoolOrLike(ctx.getNotCtx(), qopt, termfreqs, 1)
		return true
	case QAndMaybe:
		if !q.Sub[0].subAndLike(ctx, qopt, factor, termfreqs) {
			return false
		}
		if factor != 0.0 {
			needWdf := qopt.needWdfForCompoundWeight()
			save := qopt.noEstimates
			qopt.noEstimates = true
			q.doOrLike(ctx.getMaybeCtx(), qopt, factor, termfreqs, 0, 1, needWdf)
			qopt.noEstimates = save
		}
		return true
	case QPhrase, QNear:
		return q.postlistWindowed(ctx, qopt, factor, termfreqs)
	}
	p, err := q.postlist(qopt, factor, termfreqs)
	if err != nil {
		return false
	}
	return ctx.addPostlist(p.Pl, p.Est, termfreqs)
}

// isBranch reports whether op is a branch operator (QueryBranch).
// isBranch 报告 op 是否为分支运算符（QueryBranch）。
func isBranch(op QueryOpK) bool {
	switch op {
	case QAnd, QOr, QAndNot, QXor, QAndMaybe, QFilter, QSynonym, QMax, QEliteSet, QNear, QPhrase:
		return true
	}
	return false
}

// subOrLike is Query::Internal::postlist_sub_or_like and its overrides.
// subOrLike 对应 Query::Internal::postlist_sub_or_like 及其重写。
func (q *Query) subOrLike(ctx *OrContext, qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs, keepZeroWeight bool) error {
	switch q.Op {
	case QOr:
		q.doOrLike(ctx, qopt, factor, termfreqs, 0, 0, keepZeroWeight)
		return nil
	case QEliteSet:
		q.doOrLike(ctx, qopt, factor, termfreqs, q.SetSize, 0, keepZeroWeight)
		return nil
	}
	save := qopt.totalSubqs
	p, err := q.postlist(qopt, factor, termfreqs)
	if err != nil {
		return err
	}
	if !keepZeroWeight && p.Pl != nil && p.Pl.RecalcMaxWeight() == 0.0 {
		qopt.setTotalSubqs(save)
		qopt.destroyPostlist(p.Pl)
		return nil
	}
	ctx.addPLE(p, termfreqs)
	return nil
}

// subBoolOrLike is Query::Internal::postlist_sub_bool_or_like and QueryOr's.
// subBoolOrLike 对应 Query::Internal::postlist_sub_bool_or_like 以及 QueryOr 的实现。
func (q *Query) subBoolOrLike(ctx *OrContext, qopt *QueryOptimiser, termfreqs *TermFreqs) error {
	switch q.Op {
	case QOr:
		q.doBoolOrLike(ctx, qopt, termfreqs, 0)
		return nil
	}
	p, err := q.postlist(qopt, 0.0, termfreqs)
	if err != nil {
		return err
	}
	ctx.addPLE(p, termfreqs)
	return nil
}

// doBoolOrLike is QueryBranch::do_bool_or_like.
// doBoolOrLike 对应 QueryBranch::do_bool_or_like。
func (q *Query) doBoolOrLike(ctx *OrContext, qopt *QueryOptimiser, termfreqs *TermFreqs, first int) error {
	for _, s := range q.Sub[first:] {
		if err := s.subBoolOrLike(ctx, qopt, termfreqs); err != nil {
			return err
		}
	}
	return nil
}

// doOrLike is QueryBranch::do_or_like.
// doOrLike 对应 QueryBranch::do_or_like。
func (q *Query) doOrLike(ctx *OrContext, qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs, eliteSetSize uint32, first int, keepZeroWeight bool) error {
	sizeBefore := ctx.size()
	for _, s := range q.Sub[first:] {
		if err := s.subOrLike(ctx, qopt, factor, termfreqs, keepZeroWeight); err != nil {
			return err
		}
	}
	outOf := ctx.size() - sizeBefore
	if eliteSetSize != 0 && int(eliteSetSize) < outOf {
		ctx.selectEliteSet(int(eliteSetSize), outOf)
	}
	return nil
}

// doSynonym is QueryBranch::do_synonym.
// doSynonym 对应 QueryBranch::do_synonym。
func (q *Query) doSynonym(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	ctx := newOrContext(qopt)
	if factor == 0.0 {
		if err := q.doBoolOrLike(ctx, qopt, termfreqs, 0); err != nil {
			return PostListAndEstimate{}, err
		}
		return ctx.postlist(termfreqs, true), nil
	}
	oldCompoundWeight := qopt.CompoundWeight
	qopt.CompoundWeight = true
	var synonymFreqs TermFreqs
	if err := q.doBoolOrLike(ctx, qopt, &synonymFreqs, 0); err != nil {
		return PostListAndEstimate{}, err
	}
	plest := ctx.postlist(&synonymFreqs, true)
	qopt.CompoundWeight = oldCompoundWeight
	if plest.Pl == nil {
		return PostListAndEstimate{}, nil
	}
	return qopt.localsubmatch.makeSynonymPostlist(qopt.Matcher, plest, factor, synonymFreqs), nil
}

// doMax is QueryBranch::do_max.
// doMax 对应 QueryBranch::do_max。
func (q *Query) doMax(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	ctx := newOrContext(qopt)
	if factor == 0.0 {
		if err := q.doBoolOrLike(ctx, qopt, termfreqs, 0); err != nil {
			return PostListAndEstimate{}, err
		}
		return ctx.postlist(termfreqs, true), nil
	}
	if err := q.doOrLike(ctx, qopt, factor, termfreqs, 0, 0, false); err != nil {
		return PostListAndEstimate{}, err
	}
	return ctx.postlistMax(), nil
}

// postlistWindowed is QueryWindowed::postlist_windowed.
// postlistWindowed 对应 QueryWindowed::postlist_windowed。
func (q *Query) postlistWindowed(ctx *AndContext, qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) bool {
	if !qopt.db.HasPositions() {
		ctx.shrink(0)
		return false
	}
	oldNeedPositions := qopt.NeedPositions
	qopt.NeedPositions = true
	result := true
	for i, s := range q.Sub {
		plest, err := s.postlist(qopt, factor, nil)
		if err != nil {
			result = false
			break
		}
		if plest.Pl != nil && s.Op != QTerm {
			plest.Pl = NewOrPosPostList(plest.Pl)
		}
		result = ctx.addPostlist(plest.Pl, plest.Est, termfreqs)
		if !result {
			if factor == 0.0 {
				break
			}
			// The remaining subqueries still count towards total_subqs.
			// 剩余的子查询仍计入 total_subqs。
			for _, rest := range q.Sub[i+1:] {
				p, _ := rest.postlist(qopt, factor, nil)
				qopt.destroyPostlist(p.Pl)
			}
			break
		}
	}
	if result {
		ctx.addPosFilter(q.Op, len(q.Sub), q.Window)
	}
	qopt.NeedPositions = oldNeedPositions
	return result
}

// valueStatsTermfreqs is the `if (termfreqs) {...}` block shared by the
// three value operators.
// valueStatsTermfreqs 是三个 value 运算符共用的 `if (termfreqs) {...}` 代码块。
func valueStatsTermfreqs(qopt *QueryOptimiser, termfreqs *TermFreqs) {
	if termfreqs != nil {
		stats := qopt.localsubmatch.GetStats()
		*termfreqs = TermFreqs{TermFreq: stats.CollectionSize, RelTermFreq: stats.RSetSize, CollFreq: uint32(stats.TotalLength)}
	}
}

// valueRangePostlist is QueryValueRange::postlist.
// valueRangePostlist 对应 QueryValueRange::postlist。
func (q *Query) valueRangePostlist(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	if factor != 0.0 {
		qopt.incTotalSubqs()
	}
	db := qopt.db
	dbSize := qopt.dbSize
	begin, endv := q.Begin, q.End
	lb := db.GetValueLowerBound(q.Slot)
	if lb == "" {
		if termfreqs != nil {
			*termfreqs = TermFreqs{}
		}
		return PostListAndEstimate{}, nil
	}
	if endv < lb {
		if termfreqs != nil {
			*termfreqs = TermFreqs{}
		}
		return PostListAndEstimate{}, nil
	}
	ub := db.GetValueUpperBound(q.Slot)
	if begin > ub {
		if termfreqs != nil {
			*termfreqs = TermFreqs{}
		}
		return PostListAndEstimate{}, nil
	}
	valueStatsTermfreqs(qopt, termfreqs)
	valueFreq := db.GetValueFreq(q.Slot)
	newEst := func(v uint32) *EstimateOp {
		if qopt.noEstimates {
			return nil
		}
		return NewEstimateOpRange(v, 1, ^uint32(0))
	}
	scale := func(by uint32) {
		if termfreqs != nil {
			termfreqs.MulFactor(float64(by) / float64(dbSize))
		}
	}
	if endv >= ub {
		if begin <= lb {
			est := newEst(valueFreq)
			if valueFreq == dbSize {
				p, _ := qopt.openPostList("", 0, 0.0, nil)
				return PostListAndEstimate{Pl: p.Pl, Est: est}, nil
			}
			scale(valueFreq)
			return PostListAndEstimate{Pl: NewValueGePostList(db, est, valueFreq, q.Slot, ""), Est: est}, nil
		}
		tfEst := estimateRangeFreq(lb, ub, begin, nil, valueFreq)
		est := newEstRange(qopt, tfEst, valueFreq)
		scale(tfEst)
		return PostListAndEstimate{Pl: NewValueGePostList(db, est, tfEst, q.Slot, begin), Est: est}, nil
	}
	tfEst := estimateRangeFreq(lb, ub, begin, &endv, valueFreq)
	est := newEstRange(qopt, tfEst, valueFreq)
	scale(tfEst)
	return PostListAndEstimate{Pl: NewValueRangePostList(db, est, tfEst, q.Slot, begin, endv), Est: est}, nil
}

// valueLEPostlist is QueryValueLE::postlist (limit in Begin).
// valueLEPostlist 对应 QueryValueLE::postlist（上限存放在 Begin）。
func (q *Query) valueLEPostlist(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	if factor != 0.0 {
		qopt.incTotalSubqs()
	}
	db := qopt.db
	dbSize := qopt.dbSize
	limit := q.Begin
	lb := db.GetValueLowerBound(q.Slot)
	if lb == "" || limit < lb {
		if termfreqs != nil {
			*termfreqs = TermFreqs{}
		}
		return PostListAndEstimate{}, nil
	}
	valueStatsTermfreqs(qopt, termfreqs)
	valueFreq := db.GetValueFreq(q.Slot)
	ub := db.GetValueUpperBound(q.Slot)
	newEst := func(v uint32) *EstimateOp {
		if qopt.noEstimates {
			return nil
		}
		return NewEstimateOpRange(v, 1, ^uint32(0))
	}
	if limit >= ub {
		est := newEst(valueFreq)
		if valueFreq == dbSize {
			p, _ := qopt.openPostList("", 0, 0.0, nil)
			return PostListAndEstimate{Pl: p.Pl, Est: est}, nil
		}
		if termfreqs != nil {
			termfreqs.MulFactor(float64(valueFreq) / float64(dbSize))
		}
		return PostListAndEstimate{Pl: NewValueGePostList(db, est, valueFreq, q.Slot, ""), Est: est}, nil
	}
	tfEst := estimateRangeFreq(lb, ub, "", &limit, valueFreq)
	est := newEstRange(qopt, tfEst, valueFreq)
	if termfreqs != nil {
		termfreqs.MulFactor(float64(tfEst) / float64(dbSize))
	}
	return PostListAndEstimate{Pl: NewValueRangePostList(db, est, tfEst, q.Slot, "", limit), Est: est}, nil
}

// valueGEPostlist is QueryValueGE::postlist.
// valueGEPostlist 对应 QueryValueGE::postlist。
func (q *Query) valueGEPostlist(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs) (PostListAndEstimate, error) {
	if factor != 0.0 {
		qopt.incTotalSubqs()
	}
	db := qopt.db
	dbSize := qopt.dbSize
	limit := q.Begin
	lb := db.GetValueLowerBound(q.Slot)
	if lb == "" {
		if termfreqs != nil {
			*termfreqs = TermFreqs{}
		}
		return PostListAndEstimate{}, nil
	}
	ub := db.GetValueUpperBound(q.Slot)
	if limit > ub {
		if termfreqs != nil {
			*termfreqs = TermFreqs{}
		}
		return PostListAndEstimate{}, nil
	}
	valueStatsTermfreqs(qopt, termfreqs)
	valueFreq := db.GetValueFreq(q.Slot)
	newEst := func(v uint32) *EstimateOp {
		if qopt.noEstimates {
			return nil
		}
		return NewEstimateOpRange(v, 1, ^uint32(0))
	}
	if limit <= lb {
		est := newEst(valueFreq)
		if valueFreq == dbSize {
			p, _ := qopt.openPostList("", 0, 0.0, nil)
			return PostListAndEstimate{Pl: p.Pl, Est: est}, nil
		}
		return PostListAndEstimate{Pl: NewValueGePostList(db, est, valueFreq, q.Slot, ""), Est: est}, nil
	}
	tfEst := estimateRangeFreq(lb, ub, limit, nil, valueFreq)
	est := newEstRange(qopt, tfEst, valueFreq)
	if termfreqs != nil {
		termfreqs.MulFactor(float64(tfEst) / float64(dbSize))
	}
	return PostListAndEstimate{Pl: NewValueGePostList(db, est, tfEst, q.Slot, limit), Est: est}, nil
}

func newEstRange(qopt *QueryOptimiser, tfEst, valueFreq uint32) *EstimateOp {
	if qopt.noEstimates {
		return nil
	}
	return NewEstimateOp(Estimates{Min: 0, Est: tfEst, Max: valueFreq})
}

// wildcardPostlist is QueryWildcard::postlist / QueryEditDistance::postlist.
// wildcardPostlist 对应 QueryWildcard::postlist / QueryEditDistance::postlist。
func (q *Query) wildcardPostlist(qopt *QueryOptimiser, factor float64, termfreqs *TermFreqs, editDistance bool) (PostListAndEstimate, error) {
	ctx := newOrContext(qopt)
	op := q.Combiner
	expand := ctx.expandWildcard
	if editDistance {
		expand = ctx.expandEditDistance
	}
	if factor == 0.0 || op == QSynonym {
		if factor == 0.0 {
			op = QOr
		}
		oldCompoundWeight := qopt.CompoundWeight
		if !oldCompoundWeight {
			qopt.CompoundWeight = op == QSynonym
		}
		var synonymFreqs TermFreqs
		if op == QSynonym {
			qopt.incTotalSubqs()
			if err := expand(q, 0.0, &synonymFreqs); err != nil {
				return PostListAndEstimate{}, err
			}
		} else if err := expand(q, 0.0, termfreqs); err != nil {
			return PostListAndEstimate{}, err
		}
		qopt.CompoundWeight = oldCompoundWeight
		if ctx.empty() {
			return PostListAndEstimate{}, nil
		}
		if op != QSynonym {
			return ctx.postlist(termfreqs, true), nil
		}
		return qopt.localsubmatch.makeSynonymPostlist(qopt.Matcher, ctx.postlist(&synonymFreqs, true), factor, synonymFreqs), nil
	}
	if err := expand(q, factor, termfreqs); err != nil {
		return PostListAndEstimate{}, err
	}
	qopt.setTotalSubqs(qopt.totalSubqs + uint32(ctx.size()))
	if ctx.empty() {
		return PostListAndEstimate{}, nil
	}
	if op == QMax {
		return ctx.postlistMax(), nil
	}
	return ctx.postlist(termfreqs, false), nil
}

// runeLen is the UTF-8 length limit used by the wildcard analysis.
// runeLen 是通配符分析使用的 UTF-8 长度上限。
var _ = utf8.RuneLen
