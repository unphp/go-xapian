// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: queryparser/queryparser.lemony, queryparser lexer.cc.
// query parser lexer and State
// 移植自 xapian-core 2.2.1：queryparser/queryparser.lemony、queryparser lexer.cc。
// 查询解析器词法分析器与 State。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// QueryParser implementation: a faithful port of libxapian 2.2.1's query
// parser (queryparser/queryparser.lemony).  It has three parts:
//
//   - Query construction helpers with Xapian::Query's exact simplification
//     rules (MatchNothing/MatchAll handling, flattening of AND/OR/XOR chains,
//     window defaults for NEAR/PHRASE).
//   - A lexer that is a line-by-line port of the lemony main_lex_loop and
//     parse_term: field prefixes, love/hate signs, brackets, quoted phrases,
//     implicit phrases (a-b, a.b), term groups, NEAR/ADJ, right truncation,
//     fuzzy suffixes, FLAG_PARTIAL, stemming rules and spelling corrections.
//   - The lemon-generated LALR parser in qpparse.go, driven by the lexer.
//
// Like libxapian, a query that hits a syntax error is parsed again with all
// boolean features disabled, which is how e.g. "a NEAR b c" degrades to a
// plain word list.
// QueryParser 的实现：忠实移植 libxapian 2.2.1 的查询解析器
// （queryparser/queryparser.lemony）。它分为三部分：
//
//   - 查询构造辅助函数，遵循 Xapian::Query 的精确化简规则
//     （MatchNothing/MatchAll 处理、AND/OR/XOR 链的展平、
//     NEAR/PHRASE 的窗口默认值）。
//   - 词法分析器，逐行移植自 lemony 的 main_lex_loop 与
//     parse_term：字段前缀、love/hate 符号、括号、引号短语、
//     隐式短语（a-b、a.b）、词项组、NEAR/ADJ、右侧截断、
//     模糊后缀、FLAG_PARTIAL、词干规则与拼写纠正。
//   - qpparse.go 中由 lemon 生成的 LALR 解析器，由词法分析器驱动。
//
// 与 libxapian 一样，遇到语法错误的查询会在禁用所有布尔特性后
// 重新解析，因此例如 "a NEAR b c" 会退化为普通词列表。

// ---------- Query construction (Xapian::Query semantics) ----------
// ---------- 查询构造（Xapian::Query 语义） ----------

// pq is a Query value: n == nil is the empty Query() (MatchNothing), a nil
// *pq is a missing argument (bool_arg ::= .).
// pq 是一个 Query 值：n == nil 表示空 Query()（MatchNothing），
// 值为 nil 的 *pq 表示缺失参数（bool_arg ::= .）。
type pq struct{ n *queryNode }

func qMatchAll() *pq { return &pq{&queryNode{op: opTerm}} }

func qTermNode(term string, pos uint32) *pq {
	return &pq{&queryNode{op: opTerm, term: term, pos: pos}}
}

func (q *pq) empty() bool { return q == nil || q.n == nil }

// qBranch builds Query(op, subs..., window) with Xapian::Query's
// add_subquery()/done() rules.
// qBranch 按 Xapian::Query 的 add_subquery()/done() 规则
// 构造 Query(op, subs..., window)。
func qBranch(op QueryOp, subs []*pq, window uint32) *pq {
	var out []*queryNode
	push := func(s *pq) {
		if s == nil || s.n == nil {
			out = append(out, nil)
		} else {
			out = append(out, s.n)
		}
	}
	switch op {
	case OpAnd, OpFilter, OpNear, OpPhrase:
		positional := op == OpNear || op == OpPhrase
		dead := false
		for _, s := range subs {
			if dead {
				continue
			}
			if s == nil || s.n == nil {
				out, dead = nil, true
				continue
			}
			if positional {
				switch s.n.op {
				case opTerm:
					if s.n.term == "" {
						// MatchAll has no positions.
						// MatchAll 没有位置。
						out, dead = nil, true
						continue
					}
				case OpOr:
					// Supported below NEAR/PHRASE.
					// 在 NEAR/PHRASE 之下受支持。
				default:
					out, dead = nil, true
					continue
				}
			}
			out = append(out, s.n)
		}
		if positional && window == 0 {
			window = uint32(len(out))
		}
		if len(out) == 0 {
			return &pq{}
		}
		if len(out) == 1 {
			return &pq{out[0]}
		}
		n := &queryNode{op: op, sub: out}
		if positional {
			if window >= uint32(len(out)) {
				n.distance = window - uint32(len(out))
			} else {
				n.distance = 0
			}
		}
		return &pq{n}
	case OpOr, OpXor, OpSynonym:
		for _, s := range subs {
			if !s.empty() {
				push(s)
			}
		}
		if len(out) == 0 {
			return &pq{}
		}
		if len(out) == 1 {
			if op == OpSynonym {
				switch out[0].op {
				case opTerm, OpSynonym, OpWildcard, OpEditDistance:
					return &pq{out[0]}
				}
			} else {
				return &pq{out[0]}
			}
		}
		return &pq{&queryNode{op: op, sub: out}}
	case OpAndNot:
		for i, s := range subs {
			if i > 0 {
				if len(out) == 1 && out[0] == nil {
					return &pq{} // MatchNothing AND_NOT x（中文：MatchNothing 与 x 做 AND_NOT）
				}
				if s == nil || s.n == nil {
					continue // x AND_NOT MatchNothing（中文：x 与 MatchNothing 做 AND_NOT）
				}
				if s.n.op == OpScaleWeight {
					out = append(out, s.n.sub[0])
					continue
				}
			}
			push(s)
		}
		if len(out) == 1 {
			return &pq{out[0]}
		}
		return &pq{&queryNode{op: op, sub: out}}
	case OpAndMaybe:
		for i, s := range subs {
			if i > 0 && len(out) == 1 && out[0] == nil {
				continue
			}
			if s.empty() && i > 0 {
				continue
			}
			push(s)
		}
		if len(out) == 1 {
			return &pq{out[0]}
		}
		return &pq{&queryNode{op: op, sub: out}}
	}
	panic("queryparser: unsupported operator")
}

func qScale(factor float64, sub *pq) *pq {
	if sub.empty() {
		return &pq{}
	}
	switch sub.n.op {
	case OpValueRange, OpValueGe, OpValueLe:
		// These always weigh 0, so OP_SCALE_WEIGHT has no effect.
		// 这些操作符的权重恒为 0，因此 OP_SCALE_WEIGHT 不起作用。
		return sub
	}
	return &pq{&queryNode{op: OpScaleWeight, scale: factor, sub: []*queryNode{sub.n}}}
}

// qOrEq is operator|=(o).
// qOrEq 是 operator|=(o)。
func qOrEq(a, b *pq) *pq {
	if b.empty() {
		return a
	}
	if a.empty() {
		return b
	}
	if a.n.op == OpOr {
		a.n.sub = append(a.n.sub, b.n)
		return a
	}
	return qBranch(OpOr, []*pq{a, b}, 0)
}

// qAndEq is operator&=(o).
// qAndEq 是 operator&=(o)。
func qAndEq(a, b *pq) *pq {
	if b.empty() {
		return &pq{}
	}
	if a.empty() {
		return &pq{}
	}
	if a.n.op == OpAnd {
		a.n.sub = append(a.n.sub, b.n)
		return a
	}
	return qBranch(OpAnd, []*pq{a, b}, 0)
}

// qXorEq is operator^=(o).
// qXorEq 是 operator^=(o)。
func qXorEq(a, b *pq) *pq {
	if b.empty() {
		return a
	}
	if a.empty() {
		return b
	}
	if a.n == b.n {
		return &pq{} // q ^= q（中文：q 与自身异或结果为空查询）
	}
	if a.n.op == OpXor {
		a.n.sub = append(a.n.sub, b.n)
		return a
	}
	return qBranch(OpXor, []*pq{a, b}, 0)
}

// qAndNotEq is a &= ~b.
// qAndNotEq 是 a &= ~b。
func qAndNotEq(a, b *pq) *pq {
	if a.empty() {
		return &pq{}
	}
	if b.empty() {
		return a
	}
	return qBranch(OpAndNot, []*pq{a, b}, 0)
}

// qAddToQuery is the lemony add_to_query() helper.
// qAddToQuery 是 lemony 的 add_to_query() 辅助函数。
func qAddToQuery(q *pq, op QueryOp, term *pq) *pq {
	if q == nil {
		return term
	}
	switch op {
	case OpOr:
		return qOrEq(q, term)
	case OpAnd:
		return qAndEq(q, term)
	}
	return qBranch(op, []*pq{q, term}, 0)
}

func isPositionalOp(op QueryOp) bool { return op == OpNear || op == OpPhrase }

// ---------- Parser state ----------
// ---------- 解析器状态 ----------

type qpProb struct {
	query, love, hate *pq
	// filters are VALUE_RANGE filters by grouping (the value slot).
	// filters 是按分组（值槽位）索引的 VALUE_RANGE 过滤器。
	filterKeys []string
	filters    map[string]*pq
}

func (p *qpProb) addFilter(grouping string, q *pq) {
	p.filterKeys = []string{grouping}
	p.filters = map[string]*pq{grouping: q}
}

// appendFilterRange ORs ranges with the same grouping.
// appendFilterRange 将同一分组的范围做 OR 合并。
func (p *qpProb) appendFilterRange(grouping string, q *pq) {
	if p.filters == nil {
		p.filterKeys = nil
		p.filters = map[string]*pq{}
	}
	if _, ok := p.filters[grouping]; !ok {
		p.filterKeys = append(p.filterKeys, grouping)
		p.filters[grouping] = q
		return
	}
	p.filters[grouping] = qOrEq(p.filters[grouping], q)
}

// appendFilter combines boolean filters: filters of an exclusive field
// (grouping = field name) are OR'd together, non-exclusive ones (empty
// grouping) are AND'd (ProbQuery::append_filter).
// appendFilter 组合布尔过滤器：独占字段的过滤器（grouping 为字段名）
// 彼此做 OR 合并，非独占字段的过滤器（grouping 为空）彼此做 AND 合并
// （ProbQuery::append_filter）。
func (p *qpProb) appendFilter(grouping string, q *pq) {
	if p.filters == nil {
		p.filters = map[string]*pq{}
	}
	if old, ok := p.filters[grouping]; !ok {
		p.filterKeys = append(p.filterKeys, grouping)
		p.filters[grouping] = q
	} else if grouping != "" {
		p.filters[grouping] = qOrEq(old, q)
	} else {
		p.filters[grouping] = qAndEq(old, q)
	}
}

// mergeFilters ANDs the per-grouping filters (ProbQuery::merge_filters; the
// std::map iterates groupings in sorted order).
// mergeFilters 将各分组的过滤器做 AND 合并（ProbQuery::merge_filters；
// std::map 按分组名的排序顺序迭代）。
func (p *qpProb) mergeFilters() *pq {
	keys := append([]string(nil), p.filterKeys...)
	sort.Strings(keys)
	var q *pq
	for _, k := range keys {
		q = qAddToQuery(q, OpAnd, p.filters[k])
	}
	return q
}

type qpGroup struct {
	terms   []*qpTerm
	emptyOK bool
}

type qpTerms struct {
	terms    []*qpTerm
	window   uint32 // 0 = set from len(terms)（中文：0 表示由 len(terms) 设定）
	uniform  bool
	prefixes []string
}

type qpField struct {
	prefixes []string
	// fType: 0 non-boolean, 1 boolean (exclusive grouping = field name),
	// 2 boolean inclusive (empty grouping: AND'd with other inclusive ones).
	// fType：0 非布尔，1 布尔（独占分组为字段名），
	// 2 布尔包含式（分组为空：与其他包含式过滤器做 AND）。
	fType    int
	grouping string
	proc     FieldProcessor
}

type qpTerm struct {
	q         *pq    // RANGE tokens: the value-range query（中文：RANGE 词元：值范围查询）
	name      string // lower-cased term text, without prefix（中文：小写后的词项文本，不含前缀）
	field     *qpField
	unstemmed string
	stem      StemmingStrategy
	pos       uint32
	width     uint32 // NEAR/ADJ window carried by operator tokens（中文：由操作符词元携带的 NEAR/ADJ 窗口）
	editDist  uint32
	hasEdit   bool
}

type qpState struct {
	qp        *QueryParser
	flags     QueryParserFlag
	err       string
	result    *pq
	termPos   uint32
	corrected string
	corrOff   int
	parser    *qpParser
	// shouldStemUpper reports whether upper-case initial words are stemmed.
	// shouldStemUpper 报告首字母大写的词是否进行词干处理。
	shouldStemUpper bool
	defaultOp       QueryOp // effective default op (FLAG_NO_POSITIONS applied)（中文：生效的默认操作符，已应用 FLAG_NO_POSITIONS）
	stopper         map[string]bool
	stopStrategy    StopStrategy
	ranges          []ValueRangeProcessor
	prefixStack     []*qpField
	defaultField    *qpField
	fields          map[string]*qpField
}

func (st *qpState) parseFailed() {
	if st.err == "" {
		st.err = "parse error"
	}
}

// vetBoolArgs reports missing operands of boolean operators.
// vetBoolArgs 报告布尔操作符缺少操作数。
func (st *qpState) vetBoolArgs(a, b *pq, op string) bool {
	if a == nil || b == nil {
		st.err = "Syntax: <expression> " + op + " <expression>"
		return false
	}
	return true
}

func (st *qpState) op() QueryOp { return st.defaultOp }

// qValueRange builds Query(op, slot, lo[, hi]) with Xapian's normalisation:
// an empty GE limit is MatchAll, an empty range begin is VALUE_LE, and an
// inverted range (begin > end) is MatchNothing.
// qValueRange 按 Xapian 的规范化规则构造 Query(op, slot, lo[, hi])：
// GE 的上限为空表示 MatchAll，范围起点为空则变为 VALUE_LE，
// 反向范围（begin > end）表示 MatchNothing。
func qValueRange(op QueryOp, slot ValueSlot, lo, hi string) *pq {
	switch op {
	case OpValueGe:
		if lo == "" {
			return qMatchAll()
		}
	case OpValueLe:
		if hi == "" {
			return qMatchAll()
		}
	case OpValueRange:
		if lo == "" {
			op, lo = OpValueLe, hi
		} else if lo > hi {
			return &pq{}
		}
	}
	return &pq{&queryNode{op: op, slot: slot, value: lo, value2: hi}}
}

// isStopword is State::is_stopword (StopNone disables the stopper).
// isStopword 是 State::is_stopword（StopNone 禁用停用词处理）。
func (st *qpState) isStopword(name string) bool {
	return st.stopStrategy != StopNone && st.stopper != nil && st.stopper[name]
}

// range is State::range: the first processor that accepts the bounds wins.
// range 是 State::range：第一个接受边界的处理器胜出。
func (st *qpState) rangeQuery(a, b string) (*pq, string, bool) {
	for _, rp := range st.ranges {
		op, slot, lo, hi, ok := rp.CheckRange(a, b)
		if !ok {
			continue
		}
		switch op {
		case OpValueRange, OpValueGe, OpValueLe:
			return qValueRange(op, slot, lo, hi), strconv.Itoa(int(slot)), true
		default:
			return &pq{&queryNode{op: opTerm, term: lo}}, "", true
		}
	}
	return nil, "", false
}

func (st *qpState) db() *Database {
	if st.qp.db != nil && !st.qp.db.closed {
		return st.qp.db
	}
	return nil
}

func (t *qpTerm) needPositions() {
	if t.stem == StemSome {
		t.stem = StemNone
	}
}

func prefixNeedsColon(prefix string, name string) bool {
	if len(name) == 0 || !(name[0] >= 'A' && name[0] <= 'Z') && name[0] != ':' {
		return false
	}
	return len(prefix) > 1 && prefix[len(prefix)-1] != ':'
}

// makeTerm is Term::make_term.
// makeTerm 是 Term::make_term。
func (t *qpTerm) makeTerm(st *qpState, prefix string) string {
	if st.stopStrategy == StopAll && st.isStopword(t.name) {
		return ""
	}
	var b strings.Builder
	if t.stem != StemNone && t.stem != StemAll {
		b.WriteByte('Z')
	}
	if prefix != "" {
		b.WriteString(prefix)
		if prefixNeedsColon(prefix, t.name) {
			b.WriteByte(':')
		}
	}
	if t.stem != StemNone {
		b.WriteString(st.qp.stem.stem(t.name))
	} else {
		b.WriteString(t.name)
	}
	return b.String()
}

// query is Term::get_query().
// query 是 Term::get_query()。
func (t *qpTerm) query(st *qpState) *pq {
	if t.field.proc != nil && len(t.field.prefixes) == 0 {
		if q, err := t.field.proc.ProcessField(t.name); err != nil {
			st.err = err.Error()
			return &pq{}
		} else if q == nil || q.closed {
			st.err = "FieldProcessor returned no query"
			return &pq{}
		} else {
			return &pq{q.node}
		}
	}
	prefixes := t.field.prefixes
	var q *pq
	for _, p := range prefixes {
		tq := qTermNode(t.makeTerm(st, p), t.pos)
		q = qOrEq(q, tq)
	}
	return q
}

// queryWithSynonyms is Term::get_query_with_synonyms().
// queryWithSynonyms 是 Term::get_query_with_synonyms()。
func (t *qpTerm) queryWithSynonyms(st *qpState) *pq {
	q := t.query(st)
	db := st.db()
	if db == nil {
		return q
	}
	for _, prefix := range t.field.prefixes {
		term := prefix + t.name
		if prefixNeedsColon(prefix, t.name) {
			term = prefix + ":" + t.name
		}
		syns, _ := db.Synonyms(term)
		if len(syns) == 0 && t.stem != StemNone {
			syns, _ = db.Synonyms("Z" + t.makeTerm(st, prefix)[len(prefix):])
		}
		subs := []*pq{q}
		for _, s := range syns {
			subs = append(subs, qTermNode(s, t.pos))
		}
		q = qBranch(OpSynonym, subs, 0)
	}
	return q
}

// queryWithAutoSynonyms is Term::get_query_with_auto_synonyms().
// queryWithAutoSynonyms 是 Term::get_query_with_auto_synonyms()。
func (t *qpTerm) queryWithAutoSynonyms(st *qpState) *pq {
	if st.flags&(FlagAutoSynonyms|FlagAutoMultiwordSynonyms) != 0 {
		return t.queryWithSynonyms(st)
	}
	return t.query(st)
}

// asFuzzyQuery is Term::as_fuzzy_query().
// asFuzzyQuery 是 Term::as_fuzzy_query()。
func (t *qpTerm) asFuzzyQuery(st *qpState) *pq {
	var subs []*pq
	for _, prefix := range t.field.prefixes {
		dist := t.editDist
		subs = append(subs, &pq{&queryNode{op: OpEditDistance, term: t.name, prefix: prefix, distance: dist}})
	}
	return qBranch(OpSynonym, subs, 0)
}

// asWildcardQuery is Term::as_wildcarded_query().  The pattern keeps any
// embedded wildcards; a pure-'*' pattern is MatchAll (Query::Query(OP_WILDCARD)).
// asWildcardQuery 是 Term::as_wildcarded_query()。模式会保留其中嵌入的
// 通配符；纯 '*' 模式表示 MatchAll（Query::Query(OP_WILDCARD)）。
func (t *qpTerm) asWildcardQuery(st *qpState) *pq {
	var subs []*pq
	for _, prefix := range t.field.prefixes {
		subs = append(subs, mkWildcardLimit(prefix, t.name, 0, wildcardPatternFlags(st.flags, false)))
	}
	return qBranch(OpSynonym, subs, 0)
}

// wildcardPatternFlags is the Query::WILDCARD_PATTERN_* value the parser
// passes: FLAG_WILDCARD_SINGLE → PATTERN_SINGLE, FLAG_WILDCARD_MULTI →
// PATTERN_MULTI; a partial term is "word*" (Term::as_partial_query passes
// the default, PATTERN_MULTI only).
// wildcardPatternFlags 返回解析器传入的 Query::WILDCARD_PATTERN_* 值：
// FLAG_WILDCARD_SINGLE → PATTERN_SINGLE，FLAG_WILDCARD_MULTI →
// PATTERN_MULTI；部分词项为 "word*"（Term::as_partial_query 传入
// 默认值，仅 PATTERN_MULTI）。
func wildcardPatternFlags(f QueryParserFlag, partial bool) uint32 {
	var w uint32
	if partial {
		return 1 // matcher.WildPatternMulti（中文：对应 matcher.WildPatternMulti）
	}
	// FLAG_WILDCARD is currently equivalent to FLAG_WILDCARD_MULTI |
	// FLAG_WILDCARD_SINGLE (Xapian::QueryParser flags).
	// 目前 FLAG_WILDCARD 等价于 FLAG_WILDCARD_MULTI |
	// FLAG_WILDCARD_SINGLE（Xapian::QueryParser 标志）。
	if f&(FlagWildcard|FlagWildcardMulti) != 0 {
		w |= 1
	}
	if f&(FlagWildcard|FlagWildcardSingle) != 0 {
		w |= 2
	}
	return w
}

// mkWildcardLimit is mkWildcard with a most-frequent-terms expansion limit
// and the active pattern flags.
// mkWildcardLimit 是带最频繁词项展开上限以及当前生效模式标志的 mkWildcard。
func mkWildcardLimit(prefix, pattern string, limit int, wildFlags uint32) *pq {
	if pattern == "" {
		return qMatchAll()
	}
	if !strings.ContainsAny(pattern, "*?") {
		// Right truncation (FLAG_WILDCARD without the glob flags): the
		// pattern is a prefix (libxapian's Query(OP_WILDCARD, "run") means
		// "run*"; this package's wildcard nodes spell it with the star).
		// 右侧截断（未启用 glob 标志时的 FLAG_WILDCARD）：
		// 模式即前缀（libxapian 的 Query(OP_WILDCARD, "run") 表示
		// "run*"；本包的通配符节点用星号显式写出）。
		pattern += "*"
	}
	matchAll, qm := false, false
	for _, ch := range pattern {
		if ch == '*' {
			matchAll = true
		} else if ch == '?' && !qm {
			qm = true
		} else {
			matchAll = false
			break
		}
	}
	if matchAll {
		return qMatchAll()
	}
	return &pq{&queryNode{op: OpWildcard, term: pattern, prefix: prefix, limit: limit, wildFlags: wildFlags}}
}

// asPartialQuery is Term::as_partial_query(): the partial terms as a synonym,
// OR'd with the full terms as a synonym.
// asPartialQuery 是 Term::as_partial_query()：部分词项作为同义词，
// 与完整词项的同义词做 OR。
func (t *qpTerm) asPartialQuery(st *qpState) *pq {
	var subqsPartial, subqsFull []*pq
	for _, prefix := range t.field.prefixes {
		// max_partial_expansion = 100, WILDCARD_LIMIT_MOST_FREQUENT.
		// 部分展开上限 = 100（WILDCARD_LIMIT_MOST_FREQUENT：只保留最常见的 100 个词项）。
		subqsPartial = append(subqsPartial, mkWildcardLimit(prefix, t.name, 100, wildcardPatternFlags(st.flags, true)))
		subqsFull = append(subqsFull, qTermNode(t.makeTerm(st, prefix), t.pos))
	}
	return qBranch(OpOr, []*pq{
		qBranch(OpSynonym, subqsPartial, 0),
		qBranch(OpSynonym, subqsFull, 0),
	}, 0)
}

// asUnbrokenQuery is Term::as_unbroken_query(): unigrams and bigrams ANDed.
// asUnbrokenQuery 是 Term::as_unbroken_query()：一元组与二元组做 AND。
func (t *qpTerm) asUnbrokenQuery() *pq {
	var prefixSubqs []*pq
	for _, prefix := range t.field.prefixes {
		var ngramSubqs []*pq
		for _, g := range ngramTokens(t.name) {
			ngramSubqs = append(ngramSubqs, qTermNode(prefix+g, t.pos))
		}
		prefixSubqs = append(prefixSubqs, qBranch(OpAnd, ngramSubqs, 0))
	}
	return qBranch(OpOr, prefixSubqs, 0)
}

// ngramTokens yields the n-grams of an unbroken-script word exactly like
// Xapian's NgramIterator: a, ab, b, bc, c, ...
// ngramTokens 生成连续文字（unbroken-script）单词的 n-gram，与
// Xapian 的 NgramIterator 完全一致：a、ab、b、bc、c、……
func ngramTokens(word string) []string {
	runes := []rune(word)
	var out []string
	for i := 0; i < len(runes); i++ {
		out = append(out, string(runes[i]))
		if i+1 < len(runes) {
			out = append(out, string(runes[i:i+2]))
		}
	}
	return out
}

// addPositional is Terms::add_positional_term.
// addPositional 是 Terms::add_positional_term。
func (t *qpTerm) addPositional(ts *qpTerms) {
	if len(ts.terms) == 0 {
		ts.prefixes = t.field.prefixes
		ts.uniform = true
	} else if ts.uniform && !sameStrings(ts.prefixes, t.field.prefixes) {
		ts.prefixes = nil
		ts.uniform = false
	}
	t.needPositions()
	ts.terms = append(ts.terms, t)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// adjustWindow is Terms::adjust_window.
// adjustWindow 是 Terms::adjust_window。
func (ts *qpTerms) adjustWindow(w uint32) {
	if w > ts.window {
		ts.window = w
	}
}

// asPositionalUnbroken handles UNBROKEN_WORDS inside a phrase.
// asPositionalUnbroken 处理短语中的 UNBROKEN_WORDS。
func (t *qpTerm) asPositionalUnbroken(ts *qpTerms) {
	for _, r := range t.name {
		c := *t
		c.name = string(r)
		c.addPositional(ts)
	}
}

func opwindowSubq(op QueryOp, subqs []*pq, w uint32) *pq {
	if op == OpAnd {
		return qBranch(OpAnd, subqs, 0)
	}
	return qBranch(op, subqs, w)
}

// asOpwindow is Terms::as_opwindow_query.
// asOpwindow 是 Terms::as_opwindow_query。
func (ts *qpTerms) asOpwindow(st *qpState, op QueryOp, wDelta uint32) *pq {
	if st.flags&FlagNoPositions != 0 {
		op = OpAnd
	}
	w := wDelta + uint32(len(ts.terms))
	if w < wDelta {
		w = math.MaxUint32
	}
	var q *pq
	if ts.uniform {
		for _, prefix := range ts.prefixes {
			var subqs []*pq
			for _, t := range ts.terms {
				term := t.makeTerm(st, prefix)
				if term == "" {
					continue
				}
				subqs = append(subqs, qTermNode(term, t.pos))
			}
			q = qAddToQuery(q, OpOr, opwindowSubq(op, subqs, w))
		}
	} else {
		var subqs []*pq
		for _, t := range ts.terms {
			subqs = append(subqs, t.query(st))
		}
		q = opwindowSubq(op, subqs, w)
	}
	if q == nil {
		return &pq{}
	}
	return q
}

func (ts *qpTerms) asPhraseQuery(st *qpState) *pq { return ts.asOpwindow(st, OpPhrase, 0) }

func (ts *qpTerms) asNearQuery(st *qpState) *pq {
	w := ts.window
	if w == 0 {
		w = 10
	}
	return ts.asOpwindow(st, OpNear, w-1)
}

func (ts *qpTerms) asAdjQuery(st *qpState) *pq {
	w := ts.window
	if w == 0 {
		w = 10
	}
	return ts.asOpwindow(st, OpPhrase, w-1)
}

// asSynonymPhraseQuery is Terms::as_synonym_phrase_query.
// asSynonymPhraseQuery 是 Terms::as_synonym_phrase_query。
func (ts *qpTerms) asSynonymPhraseQuery(st *qpState) *pq {
	if !ts.uniform || len(ts.prefixes) == 0 || len(ts.terms) == 0 {
		return &pq{}
	}
	var name strings.Builder
	pos := ts.terms[0].pos
	for i, t := range ts.terms {
		if i > 0 {
			name.WriteByte(' ')
		}
		name.WriteString(t.name)
	}
	prefix := ts.prefixes[0]
	term := prefix + name.String()
	if prefix != "" && prefixNeedsColon(prefix, name.String()) {
		term = prefix + ":" + name.String()
	}
	var syns []string
	if db := st.db(); db != nil {
		syns, _ = db.Synonyms(term)
	}
	q := ts.asOpwindow(st, OpPhrase, 0)
	subs := []*pq{q}
	for _, s := range syns {
		subs = append(subs, qTermNode(s, pos))
	}
	return qBranch(OpSynonym, subs, 0)
}

// asGroup is TermGroup::as_group.
// asGroup 是 TermGroup::as_group。
func (g *qpGroup) asGroup(st *qpState) *pq {
	op := st.op()
	positional := isPositionalOp(op)
	var subqs []*pq
	if st.flags&FlagAutoMultiwordSynonyms != 0 && st.db() != nil {
		// Greedily match multi-word synonym keys.
		// 贪婪地匹配多词同义词键。
		db := st.db()
		for i := 0; i < len(g.terms); {
			longest, longestEnd := 0, 0
			if len(g.terms)-i >= 2 {
				key := g.terms[i].name + " " + g.terms[i+1].name
				if keys, _ := db.SynonymKeys(key); len(keys) > 0 {
					longest, longestEnd = len(key), i+2
					for j := i + 2; j < len(g.terms); j++ {
						key += " " + g.terms[j].name
						keys, _ = db.SynonymKeys(key)
						found := false
						for _, k := range keys {
							if strings.HasPrefix(k, key) {
								found = true
								if len(k) == len(key) {
									longest, longestEnd = len(key), j+1
								}
							}
						}
						if !found {
							break
						}
					}
				}
			}
			if longest == 0 {
				if positional {
					g.terms[i].needPositions()
				}
				subqs = append(subqs, g.terms[i].queryWithAutoSynonyms(st))
				i++
				continue
			}
			var subqs2 []*pq
			for j := i; j < longestEnd; j++ {
				if positional {
					g.terms[j].needPositions()
				}
				subqs2 = append(subqs2, g.terms[j].query(st))
			}
			var w uint32
			if positional {
				w = uint32(len(subqs2) + 9)
			}
			original := qBranch(op, subqs2, w)
			subs := []*pq{original}
			key := strings.Join(qpTermNames(g.terms[i:longestEnd]), " ")
			syns, _ := db.Synonyms(key)
			for _, s := range syns {
				subs = append(subs, qTermNode(s, g.terms[i].pos))
			}
			subqs = append(subqs, qBranch(OpSynonym, subs, 0))
			i = longestEnd
		}
	} else {
		for _, t := range g.terms {
			if stopper := st.isStopword(t.name); stopper {
				continue
			}
			if positional {
				t.needPositions()
			}
			subqs = append(subqs, t.queryWithAutoSynonyms(st))
		}
	}
	if len(subqs) == 0 && !g.emptyOK && st.stopStrategy != StopAll &&
		st.stopper != nil && len(g.terms) > 0 {
		// The group consists only of stop words: roll back and keep them
		// (Terms::as_group's reprocess), so "to be or not to be" still
		// searches for something.
		// 该组全由停用词组成：回滚并保留它们
		// （Terms::as_group 的 reprocess），这样 "to be or not to be"
		// 仍能搜索到一些内容。
		for _, t := range g.terms {
			if positional {
				t.needPositions()
			}
			subqs = append(subqs, t.queryWithAutoSynonyms(st))
		}
	}
	var w uint32
	if positional {
		w = uint32(len(subqs) + 9)
	}
	return qBranch(op, subqs, w)
}

func qpTermNames(terms []*qpTerm) []string {
	out := make([]string, len(terms))
	for i, t := range terms {
		out[i] = t.name
	}
	return out
}

// ---------- Lexer ----------
// ---------- 词法分析器 ----------

type qpLexMode uint8

const (
	lxDefault qpLexMode = iota
	lxInQuotes
	lxInPrefixedQuotes
	lxInPhrasedTerm
	lxInGroup
	lxInGroup2
	lxExplicitSynonym
)

type qpLexer struct {
	st      *qpState
	runes   []rune
	offsets []int // byte offset of rune i（中文：第 i 个 rune 的字节偏移）
	qs      string
	n       int
}

// qpMinWildcardPrefixLen / qpMinPartialPrefixLen are libxapian's defaults
// (min_wildcard_prefix_len = 0, min_partial_prefix_len = 2).
// qpMinWildcardPrefixLen / qpMinPartialPrefixLen 是 libxapian 的默认值
// （min_wildcard_prefix_len = 0，min_partial_prefix_len = 2）。
const (
	qpMinWildcardPrefixLen = 0
	qpMinPartialPrefixLen  = 2
	qpNoWildcard           = -1
	qpDefaultEditDistance  = 2
)

func (lx *qpLexer) at(i int) rune {
	if i >= lx.n {
		return 0
	}
	return lx.runes[i]
}

func qpIsWhitespace(r rune) bool { return unicode.IsSpace(r) }

func qpIsDoubleQuote(r rune) bool { return r == '"' || r == 0x201c || r == 0x201d }

func qpIsPhraseGenerator(r rune) bool {
	switch r {
	case '.', '-', '/', ':', '\\', '@':
		return true
	}
	return false
}

func qpIsStemPreventer(r rune) bool {
	switch r {
	case '(', '/', '\\', '@', '<', '>', '=', '*', '[', '{', '"':
		return true
	}
	return false
}

func qpIsSuffix(r rune) bool { return r == '+' || r == '#' }

func (lx *qpLexer) isExtWildcard(r rune) bool {
	if r == '*' {
		return lx.st.flags&FlagWildcardMulti != 0
	}
	if r == '?' {
		return lx.st.flags&FlagWildcardSingle != 0
	}
	return false
}

// scanTerm is parse_term(): it returns the term text, the rune index after
// it, the rune count of the term, the index of the first wildcard (or
// qpNoWildcard), the edit distance (ok=false when none), whether the term is
// an unbroken-script run, and whether it was an acronym.
// scanTerm 是 parse_term()：返回词项文本、词项之后的 rune 索引、
// 词项的 rune 数量、第一个通配符的索引（或 qpNoWildcard）、
// 编辑距离（没有时为 ok=false）、词项是否为连续文字的一段，
// 以及它是否为缩写词。
func (lx *qpLexer) scanTerm(it int) (term string, end int, charCount int, firstWildcard int, editDist uint32, hasEdit, needsWordBreak, wasAcronym bool) {
	flags := lx.st.flags
	tryWordBreak := flags&FlagCjkNgram != 0
	n := lx.n
	firstWildcard = qpNoWildcard
	// Initials separated by '.' (e.g. P.T.O., U.N.C.L.E).
	// 由 '.' 分隔的首字母缩写（例如 P.T.O.、U.N.C.L.E）。
	if isASCIIUpper(lx.at(it)) {
		p := it
		var t []rune
		for {
			t = append(t, lx.at(p))
			p++
			charCount++
			if p >= n || lx.at(p) != '.' {
				break
			}
			p++
			if p >= n || !isASCIIUpper(lx.at(p)) {
				break
			}
		}
		if len(t) > 1 {
			if p >= n || !isWordChar(lx.at(p)) {
				it = p
				term = string(t)
			} else {
				charCount = 0
			}
		}
	}
	wasAcronym = term != ""
	if term != "" {
		end = it
		return
	}
	if tryWordBreak && term == "" && it < n && isUnbrokenScript(lx.at(it)) {
		j := it
		for j < n && isUnbrokenScript(lx.at(j)) {
			j++
		}
		term = string(lx.runes[it:j])
		charCount = j - it
		it = j
		needsWordBreak = true
		end = it
		return
	}
	prevch := lx.at(it)
	if lx.isExtWildcard(prevch) {
		firstWildcard = 0
	}
	var tb []rune
	tb = append(tb, prevch)
	charCount = 1
	it++
	for it < n {
		ch := lx.at(it)
		if tryWordBreak && isUnbrokenScript(ch) {
			break
		}
		if lx.isExtWildcard(ch) {
			if firstWildcard == qpNoWildcard {
				firstWildcard = charCount
			}
		} else if !isWordChar(ch) {
			if it+1 >= n {
				break
			}
			nextch := lx.at(it + 1)
			if lx.isExtWildcard(nextch) {
				chOrig := ch
				var ok, ignore bool
				ch, ok, ignore = checkInfix(ch)
				if ch == 0 && isDecimalDigit(prevch) {
					ch, ok, ignore = checkInfixDigit(chOrig)
				}
				if ch == 0 {
					break
				}
				_ = ok
				_ = ignore
			} else {
				if !isWordChar(nextch) {
					break
				}
				var ignore bool
				if isDecimalDigit(prevch) && isDecimalDigit(nextch) {
					ch, _, ignore = checkInfixDigit(ch)
				} else {
					ch, _, ignore = checkInfix(ch)
				}
				if ch == 0 {
					break
				}
				if ignore {
					it++
					continue
				}
			}
			if ch == 0 {
				break
			}
			tb = append(tb, ch)
			charCount++
			prevch = ch
			it++
			continue
		}
		tb = append(tb, ch)
		charCount++
		prevch = ch
		it++
	}
	// Trailing '+' or '#' (up to three).
	// 末尾的 '+' 或 '#'（最多三个）。
	if it < n && qpIsSuffix(lx.at(it)) {
		suff := append([]rune(nil), tb...)
		p := it
		for {
			if len(suff)-len(tb) == 3 {
				suff = nil
				break
			}
			suff = append(suff, lx.at(p))
			p++
			if p >= n || !qpIsSuffix(lx.at(p)) {
				break
			}
		}
		if len(suff) > 0 && (p >= n || !isWordChar(lx.at(p))) {
			db := lx.st.db()
			lower := strings.ToLower(string(suff))
			use := db == nil
			if !use {
				if _, ok := db.st.TermInfo(lower); ok {
					use = true
				} else if _, ok := db.st.TermInfo(strings.ToLower(string(tb))); !ok {
					use = true
				}
			}
			if use {
				charCount += len(suff) - len(tb)
				tb = suff
				it = p
			}
		}
	}
	// Right truncation.
	// 右侧截断。
	if firstWildcard == qpNoWildcard && flags&FlagWildcard != 0 && it < n && lx.at(it) == '*' {
		it++
		firstWildcard = charCount
	}
	// Fuzzy suffix.
	// 模糊后缀。
	if it < n && flags&FlagFuzzy != 0 && firstWildcard == qpNoWildcard && lx.at(it) == '~' {
		p := it + 1
		ch := lx.at(p)
		if p >= n || qpIsWhitespace(ch) || ch == ')' {
			it = p
			editDist, hasEdit = qpDefaultEditDistance, true
		} else if ch >= '0' && ch <= '9' {
			distance := uint32(ch - '0')
			p++
			for p < n && lx.at(p) >= '0' && lx.at(p) <= '9' {
				distance = distance*10 + uint32(lx.at(p)-'0')
				p++
			}
			if p < n && lx.at(p) == '.' {
				if distance == 0 {
					return lx.scanFuzzyFraction(it, p, string(tb), editDist)
				}
				p++
				for p < n && lx.at(p) >= '0' && lx.at(p) <= '9' {
					p++
				}
			}
			if p >= n || ch == ')' {
				it = p
				editDist, hasEdit = distance, true
			}
		} else if ch == '.' {
			return lx.scanFuzzyFraction(it, p, string(tb), editDist)
		}
	}
	term = string(tb)
	end = it
	return
}

// scanFuzzyFraction handles the "~0.x" / "~.x" fractional edit distance.
// scanFuzzyFraction 处理 "~0.x" / "~.x" 的小数编辑距离。
func (lx *qpLexer) scanFuzzyFraction(it, p int, term string, _ uint32) (string, int, int, int, uint32, bool, bool, bool) {
	n := lx.n
	fraction := 0.0
	digit := 0.1
	p++
	for p < n && lx.at(p) >= '0' && lx.at(p) <= '9' {
		fraction += digit * float64(lx.at(p)-'0')
		digit *= 0.1
		p++
	}
	if p >= n || lx.at(it+1) == ')' {
		it = p
		return term, it, len([]rune(term)), qpNoWildcard, uint32(float64(len([]rune(term))) * fraction), true, false, false
	}
	return term, it, len([]rune(term)), qpNoWildcard, 0, false, false, false
}

// emit sends a token to the parser.
// emit 向解析器发送一个词元。
func (lx *qpLexer) emit(tok int, t *qpTerm) {
	if lx.st.parser != nil {
		lx.st.parser.parse(tok, t)
	}
}

// run lexes the whole query string, feeding the parser.  It follows the
// structure of the lemony main_lex_loop; the C++ gotos (just_had_operator,
// phrased_term, leading_wildcard, done) are expressed with the carry/phrased/
// leadingWild flags and a labelled loop.
// run 对完整查询字符串进行词法分析并馈送给解析器。它遵循
// lemony main_lex_loop 的结构；C++ 中的 goto（just_had_operator、
// phrased_term、leading_wildcard、done）用 carry/phrased/
// leadingWild 标志与带标签的循环表达。
func (lx *qpLexer) run(parser *qpParser) {
	st := lx.st
	flags := st.flags
	n := lx.n
	mode := lxDefault
	newprev := ' '
	it := 0
	carry := false // the previous iteration ended in "just_had_operator"（中文：上一轮迭代以 "just_had_operator" 结束）
	phrased := false
	leadingWild := false
	termStartIndex := 0
	field := (*qpField)(nil) // survives "goto phrased_term": author:/path/name keeps the prefix（中文：跨越 "goto phrased_term" 保留：author:/path/name 保持该前缀）
	lastWasOperator := false
	lastWasOpNeedingTerm := false
	justHad := func(needing bool) {
		mode = lxDefault
		lastWasOperator = true
		lastWasOpNeedingTerm = needing
		carry = true
	}
mainLoop:
	for it < n && st.err == "" {
		if !carry && !phrased && !leadingWild {
			lastWasOperator, lastWasOpNeedingTerm = false, false
			if mode == lxExplicitSynonym {
				mode = lxDefault
			}
			if mode == lxInPhrasedTerm {
				mode = lxDefault
			}
		}
		if !phrased && !leadingWild && qpIsWhitespace(lx.at(it)) {
			newprev = ' '
			for it < n && qpIsWhitespace(lx.at(it)) {
				it++
			}
			if it == n {
				break mainLoop
			}
		}
		carry = false
		if !phrased && !leadingWild && len(st.ranges) > 0 &&
			(mode == lxDefault || mode == lxInGroup || mode == lxInGroup2) {
			// Range scan (lemony: "start of range" lookahead for "lo..hi").
			// 范围扫描（lemony：针对 "lo..hi" 的 "范围起点" 前瞻）。
			p, ch := it, rune(0)
			handled := false
			for p < n {
				if ch == '.' && lx.at(p) == '.' {
					a := string(lx.runes[it:p])
					if len(a) > 0 && a[len(a)-1] == '.' {
						a = a[:len(a)-1]
					}
					p++
					if a != "" || (p < n && lx.at(p) > ' ' && lx.at(p) != ')') {
						b := ""
						for p < n && lx.at(p) > ' ' && lx.at(p) != ')' {
							b += string(lx.at(p))
							p++
						}
						if q, grouping, ok := st.rangeQuery(a, b); ok {
							lx.emit(tkRANGE, &qpTerm{name: grouping, q: q})
						} else if strings.Contains(a[1:], ":") {
							// Might be a boolean filter containing "..":
							// leave it to the normal lexing.
							// 可能是包含 ".." 的布尔过滤器：
							// 留给常规词法分析处理。
							break
						} else {
							st.err = "Unknown range operation"
							return
						}
					}
					it = p
					handled = true
					break
				}
				ch = lx.at(p)
				if ch <= ' ' || ch == '(' {
					break
				}
				p++
			}
			if handled {
				continue mainLoop
			}
		}
		if !phrased && !leadingWild && !isWordChar(lx.at(it)) {
			prev := newprev
			ch := lx.at(it)
			it++
			newprev = ch
			if mode == lxInGroup || mode == lxInGroup2 {
				mode = lxDefault
			}
			switch {
			case qpIsDoubleQuote(ch):
				if mode == lxDefault {
					for it < n && qpIsWhitespace(lx.at(it)) {
						it++
					}
					if it == n {
						break mainLoop
					}
					if qpIsDoubleQuote(lx.at(it)) {
						newprev = lx.at(it)
						it++
						continue mainLoop
					}
				}
				if flags&FlagPhrase != 0 {
					if ch == '"' && it < n && lx.at(it) == '"' {
						it++
						continue mainLoop
					}
					lx.emit(tkQUOTE, nil)
					if mode == lxDefault {
						mode = lxInQuotes
					} else {
						if mode == lxInPrefixedQuotes {
							st.prefixStack = st.prefixStack[:len(st.prefixStack)-1]
						}
						mode = lxDefault
					}
				}
			case ch == '+' || ch == '-':
				if it == n {
					break mainLoop
				}
				if prev > ' ' && prev != '(' {
					continue mainLoop
				}
				if qpIsWhitespace(lx.at(it)) || lx.at(it) == '+' || lx.at(it) == '-' {
					newprev = lx.at(it)
					it++
					continue mainLoop
				}
				if mode == lxDefault && flags&FlagLovehate != 0 {
					tok := tkHATE
					if ch == '+' {
						tok = tkLOVE
					} else if lastWasOperator {
						tok = tkHATEAfterAnd
					}
					lx.emit(tok, nil)
					justHad(true)
					continue mainLoop
				}
			case ch == '(':
				for it < n && qpIsWhitespace(lx.at(it)) {
					it++
				}
				if it == n {
					break mainLoop
				}
				if prev > ' ' && !strings.ContainsRune("()+-", prev) {
					continue mainLoop
				}
				if lx.at(it) == ')' {
					newprev = lx.at(it)
					it++
					continue mainLoop
				}
				if mode == lxDefault && flags&FlagBoolean != 0 {
					st.prefixStack = append(st.prefixStack, st.prefixStack[len(st.prefixStack)-1])
					lx.emit(tkBRA, nil)
				}
			case ch == ')':
				if mode == lxDefault && flags&FlagBoolean != 0 {
					if len(st.prefixStack) > 1 {
						st.prefixStack = st.prefixStack[:len(st.prefixStack)-1]
					}
					lx.emit(tkKET, nil)
				}
			case ch == '~':
				if it == n {
					break mainLoop
				}
				if mode == lxDefault && flags&FlagSynonym != 0 {
					if prev > ' ' && !strings.ContainsRune("+-(", prev) {
						continue mainLoop
					}
					if !isWordChar(lx.at(it)) && !qpIsDoubleQuote(lx.at(it)) {
						continue mainLoop
					}
					lx.emit(tkSYNONYM, nil)
					mode = lxExplicitSynonym
					if !qpIsDoubleQuote(lx.at(it)) {
						justHad(true)
						continue mainLoop
					}
					it++
					for it < n && qpIsWhitespace(lx.at(it)) {
						it++
					}
					if it == n {
						break mainLoop
					}
					if qpIsDoubleQuote(lx.at(it)) {
						newprev = lx.at(it)
						it++
						continue mainLoop
					}
					lx.emit(tkQUOTE, nil)
					mode = lxInQuotes
				}
			case ch == '*' && flags&FlagWildcardMulti != 0, ch == '?' && flags&FlagWildcardSingle != 0:
				it--
				leadingWild = true
			}
			if !leadingWild {
				continue mainLoop
			}
		}
		// leading_wildcard / phrased_term: a term starts at it.
		// leading_wildcard / phrased_term：词项从 it 开始。
		if leadingWild {
			leadingWild = false
		}
		if !phrased {
			termStartIndex = lx.offsets[it]
			newprev = 'A'
		}
		if !phrased {
			field = nil
		}
		if !phrased && (mode == lxDefault || mode == lxInGroup || mode == lxInGroup2 || mode == lxExplicitSynonym) && len(st.fields) > 0 {
			p := it
			for p < n && isWordChar(lx.at(p)) {
				p++
			}
			if p < n && lx.at(p) == ':' {
				p++
				if p < n && lx.at(p) > ' ' && lx.at(p) != ')' {
					fieldName := string(lx.runes[it : p-1])
					if f, ok := st.fields[fieldName]; ok {
						ch := lx.at(p)
						field = f
						if f.fType != 0 {
							// Boolean filter field (Xapian: BOOLEAN_FILTER):
							// the value is read up to whitespace/')' or as a
							// quoted string and passed through unchanged.
							// 布尔过滤器字段（Xapian：BOOLEAN_FILTER）：
							// 值一直读取到空白/')'，或读取为带引号字符串，
							// 然后原样传递。
							if mode == lxInGroup || mode == lxInGroup2 {
								mode = lxDefault
							}
							it = p
							var name strings.Builder
							if lx.at(it) == '"' || lx.at(it) == 0x201c || lx.at(it) == 0x201d {
								quote := lx.at(it)
								it++
								for it < n {
									if lx.at(it) == quote {
										it++
										break
									}
									name.WriteRune(lx.at(it))
									it++
								}
							} else {
								for it < n && lx.at(it) > ' ' && lx.at(it) != ')' {
									name.WriteRune(lx.at(it))
									it++
								}
							}
							// Boolean filter terms carry no position (libxapian).
							// 布尔过滤器词项不携带位置（libxapian）。
							tok := &qpTerm{name: name.String(), field: f, unstemmed: fieldName + ":" + name.String()}
							if f.proc != nil {
								if q, err := f.proc.ProcessField(tok.name); err != nil {
									st.err = err.Error()
									return
								} else if q == nil || q.closed {
									st.err = "FieldProcessor returned no query"
									return
								} else {
									tok.q = &pq{q.node}
								}
							} else {
								tok.q = qTermNode(f.prefixes[0]+tok.name, tok.pos)
							}
							lx.emit(tkBooleanFilter, tok)
							continue mainLoop
						}
						if flags&FlagPhrase != 0 && qpIsDoubleQuote(ch) {
							mode = lxInPrefixedQuotes
							lx.emit(tkQUOTE, nil)
							it = p
							newprev = ch
							it++
							st.prefixStack = append(st.prefixStack, field)
							continue mainLoop
						}
						if ch == '(' && flags&FlagBoolean != 0 {
							mode = lxDefault
							lx.emit(tkBRA, nil)
							it = p
							newprev = ch
							it++
							st.prefixStack = append(st.prefixStack, field)
							continue mainLoop
						}
						if ch != ':' {
							for qpIsPhraseGenerator(ch) {
								p++
								if p >= n {
									field = nil
									break
								}
								ch = lx.at(p)
							}
						}
						if field != nil {
							if isWordChar(ch) || lx.isExtWildcard(ch) {
								it = p
							} else {
								field = nil
							}
						}
					}
				}
			}
		}
		phrased = false
		term, newIt, charCount, firstWildcard, editDist, hasEdit, needsWordBreak, wasAcronym := lx.scanTerm(it)
		it = newIt
		// Boolean operators.
		// 布尔操作符。
		if firstWildcard == qpNoWildcard && !hasEdit && (mode == lxDefault || mode == lxInGroup || mode == lxInGroup2) &&
			flags&FlagBoolean != 0 && !wasAcronym && field == nil && len(term) >= 2 && len(term) <= 4 &&
			((term[0] >= 'a' && term[0] <= 'z') || (term[0] >= 'A' && term[0] <= 'Z')) {
			op := term
			if flags&FlagBooleanAnyCase != 0 {
				op = strings.ToUpper(op)
			}
			tok := 0
			positional := false
			switch op {
			case "AND":
				tok = tkAND
			case "OR":
				tok = tkOR
			case "NOT":
				tok = tkNOT
			case "XOR":
				tok = tkXOR
			case "SYN":
				tok = tkSYN
			case "ADJ":
				tok, positional = tkADJ, true
			case "NEAR":
				tok, positional = tkNEAR, true
			}
			if tok != 0 {
				emitted := false
				if positional {
					if it >= n || lx.at(it) != '/' {
						lx.emit(tok, nil)
						emitted = true
					} else {
						p := it + 1
						width := uint32(0)
						for p < n && lx.at(p) >= '0' && lx.at(p) <= '9' {
							if width > (math.MaxUint32-9)/10 {
								width = math.MaxUint32
							} else {
								width = width*10 + uint32(lx.at(p)-'0')
							}
							p++
						}
						if p == n || qpIsWhitespace(lx.at(p)) {
							it = p
							if width == 0 {
								width = 1
							}
							lx.emit(tok, &qpTerm{width: width})
							emitted = true
						}
					}
				} else {
					lx.emit(tok, nil)
					emitted = true
				}
				if emitted {
					justHad(false)
					continue mainLoop
				}
			}
		}
		if field == nil {
			field = st.prefixStack[len(st.prefixStack)-1]
		}
		unstemmed := term
		term = strings.ToLower(term)
		stemTerm := st.qp.stemStrategy
		if st.qp.stem == nil || isChineseStemmer(st.qp.stem) {
			stemTerm = StemNone
		}
		if stemTerm != StemNone {
			if firstWildcard != qpNoWildcard || hasEdit {
				stemTerm = StemNone
			} else if stemTerm == StemSome || stemTerm == StemSomeFullPos {
				if !st.shouldStem(unstemmed) {
					stemTerm = StemNone
				} else if it < n && qpIsStemPreventer(lx.at(it)) {
					stemTerm = StemNone
				}
			}
		}
		if firstWildcard != qpNoWildcard && uint32(firstWildcard) < qpMinWildcardPrefixLen {
			st.err = "Too few characters before wildcard"
			return
		}
		t := &qpTerm{name: term, field: field, unstemmed: unstemmed, stem: stemTerm, pos: st.termPos, editDist: editDist, hasEdit: hasEdit}
		st.termPos++
		if firstWildcard != qpNoWildcard || hasEdit {
			if mode == lxInGroup || mode == lxInGroup2 {
				if mode == lxInGroup2 {
					lx.emit(tkEmptyGroupOK, nil)
				}
				mode = lxDefault
			}
			if firstWildcard != qpNoWildcard {
				lx.emit(tkWildTerm, t)
			} else {
				lx.emit(tkEditTerm, t)
			}
			continue mainLoop
		}
		if needsWordBreak {
			lx.emit(tkUnbrokenWords, t)
			if mode == lxInGroup || mode == lxInGroup2 {
				mode = lxDefault
			}
			if it == n {
				break mainLoop
			}
			continue mainLoop
		}
		if mode == lxDefault || mode == lxInGroup || mode == lxInGroup2 {
			if it == n && flags&FlagPartial != 0 && charCount >= qpMinPartialPrefixLen {
				if mode == lxInGroup || mode == lxInGroup2 {
					if mode == lxInGroup2 {
						lx.emit(tkEmptyGroupOK, nil)
					}
					mode = lxDefault
				}
				lx.emit(tkPartialTerm, t)
				continue mainLoop
			}
		}
		// Spelling correction of plain terms in the default field.
		// 默认字段中普通词项的拼写纠正。
		if flags&FlagSpellingCorrection != 0 && !wasAcronym {
			for _, prefix := range field.prefixes {
				if prefix != "" {
					continue
				}
				if db := st.db(); db != nil {
					if suggest, _ := db.GetSpellingSuggestion(term); suggest != "" {
						if st.corrected == "" {
							st.corrected = lx.qs
						}
						termEndIndex := lx.offsets[it]
						nn := termEndIndex - termStartIndex
						pos := termStartIndex + st.corrOff
						if pos <= len(st.corrected) && pos+nn <= len(st.corrected) {
							st.corrected = st.corrected[:pos] + suggest + st.corrected[pos+nn:]
							st.corrOff += len(suggest) - nn
						}
					}
				}
				break
			}
		}
		if mode == lxInPhrasedTerm {
			lx.emit(tkPhrTerm, t)
		} else {
			if (mode == lxInGroup || mode == lxInGroup2) && it < n && qpIsPhraseGenerator(lx.at(it)) {
				p := it
				for {
					p++
					if p >= n || !qpIsPhraseGenerator(lx.at(p)) {
						break
					}
				}
				if p < n && isWordChar(lx.at(p)) {
					mode = lxDefault
				}
			}
			token := tkTERM
			if mode == lxInGroup || mode == lxInGroup2 {
				mode = lxInGroup2
				token = tkGroupTerm
			}
			lx.emit(token, t)
			if token == tkTERM && mode != lxDefault {
				continue mainLoop
			}
		}
		if it == n {
			break mainLoop
		}
		if qpIsPhraseGenerator(lx.at(it)) {
			for {
				it++
				if it >= n || !qpIsPhraseGenerator(lx.at(it)) {
					break
				}
			}
			if it < n && isWordChar(lx.at(it)) {
				mode = lxInPhrasedTerm
				termStartIndex = lx.offsets[it]
				phrased = true
				continue mainLoop
			}
		} else if mode == lxDefault || mode == lxInGroup || mode == lxInGroup2 {
			oldMode := mode
			mode = lxDefault
			if !lastWasOpNeedingTerm && qpIsWhitespace(lx.at(it)) {
				newprev = ' '
				for {
					it++
					if it >= n || !qpIsWhitespace(lx.at(it)) {
						break
					}
				}
				if it < n && isWordChar(lx.at(it)) {
					if oldMode == lxInGroup || oldMode == lxInGroup2 {
						mode = lxInGroup2
					} else {
						mode = lxInGroup
					}
				}
			}
		}
	}
	if st.err == "" {
		// Implicitly close any unclosed quotes and brackets.
		// 隐式关闭所有未闭合的引号与括号。
		if mode == lxInQuotes || mode == lxInPrefixedQuotes {
			lx.emit(tkQUOTE, nil)
		}
		for len(st.prefixStack) > 1 {
			lx.emit(tkKET, nil)
			st.prefixStack = st.prefixStack[:len(st.prefixStack)-1]
		}
		lx.emit(tkEnd, nil)
	}
}

// qpDecodeUTF8 splits s into code points the way Xapian's Utf8Iterator does:
// an invalid byte is yielded as its own byte value (so U+00A0 written as a
// raw byte is still whitespace), and offsets[i] is the byte offset of rune i.
// qpDecodeUTF8 按 Xapian 的 Utf8Iterator 的方式将 s 拆分为码点：
// 非法字节作为其自身的字节值产出（因此写成原始字节的 U+00A0
// 仍被视为空白），offsets[i] 是第 i 个 rune 的字节偏移。
func qpDecodeUTF8(s string) ([]rune, []int) {
	runes := make([]rune, 0, len(s))
	offsets := make([]int, 1, len(s)+1)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size <= 1 {
			r = rune(s[i])
			size = 1
		}
		runes = append(runes, r)
		offsets = append(offsets, i+size)
		i += size
	}
	// The last offset must be len(s) even for a trailing invalid byte.
	// 即使末尾是非法字节，最后一个偏移也必须是 len(s)。
	offsets[len(offsets)-1] = len(s)
	return runes, offsets
}

// shouldStem applies the State::should_stem_mask to the first code point.
// shouldStem 将 State::should_stem_mask 应用于第一个码点。
func (st *qpState) shouldStem(term string) bool {
	if term == "" {
		return false
	}
	r := []rune(term)[0]
	if unicode.IsLower(r) || unicode.Is(unicode.Lt, r) || unicode.Is(unicode.Lm, r) || unicode.Is(unicode.Lo, r) {
		return true
	}
	if st.shouldStemUpper && unicode.IsUpper(r) {
		return true
	}
	return false
}

// parse converts a Xapian query string into the root AST node of the query,
// mirroring QueryParser::parse_query (including the retry without boolean
// syntax after a "parse error").
// parse 将 Xapian 查询字符串转换为查询的根 AST 节点，
// 对应 QueryParser::parse_query（包括在出现 "parse error" 后
// 禁用布尔语法重试）。
func (qp *QueryParser) parse(queryString string, flags QueryParserFlag) (*queryNode, error) {
	if qp == nil || qp.closed {
		return nil, ErrClosed
	}
	qp.rawQuery = queryString
	qp.correctedQuery = ""
	qp.correctionOffset = 0
	if queryString == "" {
		return &queryNode{op: OpAnd}, nil
	}
	node, err := qp.parseOnce(queryString, flags)
	if err != nil && IsTypeError(err, "QueryParserError") && qp.lastParseErr == "parse error" {
		// libxapian: retry with only the n-gram/word-break/no-positions/
		// proper-noun flags, which turns operators into plain words.
		// libxapian：仅保留 n-gram/断词/无位置/专有名词标志重试，
		// 这会把操作符变为普通单词。
		flags &= FlagCjkNgram | FlagWordBreaks | FlagNoPositions | FlagNoProperNounHeuristic
		node, err = qp.parseOnce(queryString, flags)
	}
	return node, err
}

func (qp *QueryParser) parseOnce(queryString string, flags QueryParserFlag) (*queryNode, error) {
	if isChineseStemmer(qp.stem) {
		// Stem("chinese") is a character normaliser: apply it to the whole
		// query string (so n-grams are formed from normalised text) and
		// disable "Z" term generation below.
		// Stem("chinese") 是字符归一化器：将其应用于整个查询字符串
		// （这样 n-gram 由归一化后的文本构成），并禁用下面
		// 的 "Z" 词项生成。
		queryString = normalizeChinese(queryString)
	}
	defOp := qp.defaultOp
	if flags&FlagNoPositions != 0 && isPositionalOp(defOp) {
		defOp = OpAnd
	}
	st := &qpState{
		qp:              qp,
		flags:           flags,
		defaultOp:       defOp,
		shouldStemUpper: flags&FlagNoProperNounHeuristic != 0 || qp.stem == nil,
		stopper:         qp.stopper,
		stopStrategy:    qp.stopStrategy,
		ranges:          qp.rangeProcs,
	}
	if qp.prefixes == nil {
		qp.prefixes = make(map[string]string)
	}
	st.fields = make(map[string]*qpField, len(qp.prefixes)+len(qp.booleanPrefixes)+len(qp.fieldProcs))
	for f, p := range qp.prefixes {
		st.fields[f] = &qpField{prefixes: []string{p}, proc: qp.fieldProcs[f]}
	}
	for f, b := range qp.booleanPrefixes {
		ft := 2
		g := ""
		if b.exclusive {
			ft, g = 1, f
		}
		st.fields[f] = &qpField{prefixes: []string{b.prefix}, fType: ft, grouping: g}
	}
	for f, proc := range qp.fieldProcs {
		if qp.procPlain[f] {
			if _, exists := st.fields[f]; !exists {
				st.fields[f] = &qpField{proc: proc}
			}
			continue
		}
		ft, g := 2, ""
		if qp.procExclusive[f] {
			ft, g = 1, f
		}
		st.fields[f] = &qpField{fType: ft, grouping: g, proc: proc}
	}
	st.defaultField = &qpField{prefixes: []string{""}}
	st.prefixStack = []*qpField{st.defaultField}
	parser := newQpParser(st)
	lx := &qpLexer{st: st, qs: queryString}
	st.termPos = 1
	lx.runes, lx.offsets = qpDecodeUTF8(queryString)
	lx.n = len(lx.runes)
	st.parser = parser
	lx.run(parser)
	qp.correctedQuery = st.corrected
	qp.correctionOffset = st.corrOff
	if st.err != "" {
		qp.lastParseErr = st.err
		return nil, newError("QueryParserError", "%s", st.err)
	}
	qp.lastParseErr = ""
	if st.result == nil {
		st.result = &pq{}
	}
	node := st.result.n
	if node == nil {
		return &queryNode{op: OpAnd}, nil
	}
	return node, nil
}
