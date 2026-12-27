package xapian

// This file is a faithful port of the LALR parser that lemon generates from
// xapian-core 2.2.1's queryparser/queryparser.lemony (queryparser_internal.cc):
// the same states, action tables and grammar actions, driven by the lexer in
// queryparser.go.  Keeping the generated tables means the Go parser accepts
// exactly the same query language with the same grouping, love/hate rules and
// error behaviour as libxapian.
//
// Semantic values on the parser stack are qpVal; a *pq of nil means a
// missing argument (bool_arg ::= .), while a *pq with n == nil is Xapian's
// empty Query() (MatchNothing).

// Terminal symbol codes (yyTokenName order in queryparser_internal.cc).
const (
	tkEnd            = 0
	tkError          = 1
	tkOR             = 2
	tkXOR            = 3
	tkAND            = 4
	tkNOT            = 5
	tkNEAR           = 6
	tkADJ            = 7
	tkLOVE           = 8
	tkHATE           = 9
	tkHATEAfterAnd   = 10
	tkSYNONYM        = 11
	tkSYN            = 12
	tkTERM           = 13
	tkGroupTerm      = 14
	tkPhrTerm        = 15
	tkEditTerm       = 16
	tkWildTerm       = 17
	tkPartialTerm    = 18
	tkBooleanFilter  = 19
	tkRANGE          = 20
	tkQUOTE          = 21
	tkBRA            = 22
	tkKET            = 23
	tkUnbrokenWords  = 24
	tkEmptyGroupOK   = 25
	qpSymQuery       = 27
	qpSymExpr        = 28
	qpSymProbExpr    = 29
	qpSymBoolArg     = 30
	qpSymProb        = 31
	qpSymTerm        = 32
	qpSymStopProb    = 33
	qpSymStopTerm    = 34
	qpSymCompound    = 35
	qpSymPhrase      = 36
	qpSymPhrasedTerm = 37
	qpSymGroup       = 38
	qpSymNearExpr    = 39
	qpSymAdjExpr     = 40
)

const (
	qpYYNState         = 42
	qpYYNRule          = 59
	qpYYNToken         = 26
	qpYYNoCode         = 42
	qpYYMaxShift       = 41
	qpYYMinShiftReduce = 83
	qpYYMaxShiftReduce = 141
	qpYYErrorAction    = 142
	qpYYAcceptAction   = 143
	qpYYNoAction       = 144
	qpYYMinReduce      = 145
	qpYYMaxReduce      = 203
)

// Rule table: left-hand side symbol and (negative) number of RHS symbols.
var qpRuleLHS = [59]uint8{
	27, 27, 28, 28, 28, 28, 28, 28, 28, 30, 29, 31, 31, 31, 31, 31,
	31, 31, 31, 31, 31, 31, 31, 31, 31, 33, 34, 32, 35, 35, 35, 35,
	35, 35, 35, 35, 35, 35, 35, 35, 36, 36, 36, 36, 37, 37, 38, 38,
	38, 39, 39, 40, 40, 28, 30, 29, 33, 34, 32,
}

var qpRuleNRHS = [59]int8{
	-1, 0, -3, -3, -4, -4, -3, -3, -3, 0, -1, -1, -2, -2, -2, -2,
	-3, -2, -3, -2, -3, -1, -2, -2, -3, -1, -1, -1, -1, -1, -1, -3,
	-1, -1, -1, -1, -3, -2, -4, -1, -1, -1, -2, -2, -2, -2, -2, -2,
	-2, -3, -3, -3, -3, -1, -1, -1, -1, -1, -1,
}

// Generated tables (yy_action, yy_lookahead, yy_shift_ofst, yy_reduce_ofst,
// yy_default).
var qpAction = [352]uint8{
	24, 25, 145, 144, 144, 3, 144, 34, 11, 10, 2, 27,
	144, 17, 13, 12, 111, 112, 113, 104, 94, 16, 4, 146,
	122, 105, 95, 7, 6, 1, 8, 11, 10, 119, 27, 123,
	17, 5, 5, 111, 112, 113, 104, 94, 16, 4, 124, 122,
	143, 41, 41, 19, 9, 41, 21, 14, 18, 135, 36, 28,
	35, 33, 32, 40, 40, 40, 9, 40, 21, 14, 18, 130,
	36, 28, 35, 33, 11, 10, 128, 27, 133, 17, 131, 120,
	111, 112, 113, 104, 94, 16, 4, 15, 122, 29, 29, 29,
	9, 29, 21, 14, 18, 134, 36, 28, 35, 33, 30, 30,
	30, 9, 30, 21, 14, 18, 132, 36, 28, 35, 33, 31,
	31, 19, 9, 31, 21, 14, 18, 144, 36, 28, 35, 33,
	153, 153, 153, 9, 153, 21, 14, 18, 144, 36, 28, 35,
	33, 26, 26, 26, 9, 26, 21, 14, 18, 144, 36, 28,
	35, 33, 23, 23, 23, 9, 23, 21, 14, 18, 144, 36,
	28, 35, 33, 39, 39, 39, 9, 39, 21, 14, 18, 144,
	36, 28, 35, 33, 201, 201, 144, 27, 144, 22, 144, 144,
	111, 112, 113, 201, 201, 16, 4, 172, 122, 172, 172, 172,
	172, 38, 37, 38, 37, 1, 8, 172, 144, 129, 127, 129,
	127, 5, 27, 144, 20, 144, 172, 111, 112, 113, 102, 144,
	16, 4, 27, 122, 20, 144, 144, 111, 112, 113, 106, 144,
	16, 4, 27, 122, 20, 144, 144, 111, 112, 113, 103, 144,
	16, 4, 27, 122, 20, 144, 144, 111, 112, 113, 107, 144,
	16, 4, 27, 122, 22, 144, 144, 111, 112, 113, 144, 144,
	16, 4, 203, 122, 203, 203, 203, 203, 144, 144, 144, 144,
	159, 159, 203, 36, 28, 35, 33, 144, 144, 162, 144, 144,
	162, 203, 36, 28, 35, 33, 160, 144, 125, 160, 144, 36,
	28, 35, 33, 163, 121, 125, 163, 126, 36, 28, 35, 33,
	161, 114, 144, 161, 126, 36, 28, 35, 33, 144, 144, 158,
	158, 144, 36, 28, 35, 33, 6, 1, 8, 144, 144, 144,
	144, 144, 144, 5,
}
var qpLookahead = [369]uint8{
	36, 36, 0, 41, 41, 5, 41, 6, 8, 9, 10, 11,
	41, 13, 8, 9, 16, 17, 18, 19, 20, 21, 22, 0,
	24, 19, 20, 2, 3, 4, 5, 8, 9, 23, 11, 13,
	13, 12, 12, 16, 17, 18, 19, 20, 21, 22, 24, 24,
	27, 28, 29, 30, 31, 32, 33, 34, 35, 13, 37, 38,
	39, 40, 7, 28, 29, 30, 31, 32, 33, 34, 35, 14,
	37, 38, 39, 40, 8, 9, 15, 11, 13, 13, 25, 13,
	16, 17, 18, 19, 20, 21, 22, 21, 24, 28, 29, 30,
	31, 32, 33, 34, 35, 13, 37, 38, 39, 40, 28, 29,
	30, 31, 32, 33, 34, 35, 13, 37, 38, 39, 40, 28,
	29, 30, 31, 32, 33, 34, 35, 41, 37, 38, 39, 40,
	28, 29, 30, 31, 32, 33, 34, 35, 41, 37, 38, 39,
	40, 28, 29, 30, 31, 32, 33, 34, 35, 41, 37, 38,
	39, 40, 28, 29, 30, 31, 32, 33, 34, 35, 41, 37,
	38, 39, 40, 28, 29, 30, 31, 32, 33, 34, 35, 41,
	37, 38, 39, 40, 8, 9, 41, 11, 41, 13, 41, 41,
	16, 17, 18, 19, 20, 21, 22, 0, 24, 2, 3, 4,
	5, 6, 7, 6, 7, 4, 5, 12, 41, 14, 15, 14,
	15, 12, 11, 41, 13, 41, 23, 16, 17, 18, 19, 41,
	21, 22, 11, 24, 13, 41, 41, 16, 17, 18, 19, 41,
	21, 22, 11, 24, 13, 41, 41, 16, 17, 18, 19, 41,
	21, 22, 11, 24, 13, 41, 41, 16, 17, 18, 19, 41,
	21, 22, 11, 24, 13, 41, 41, 16, 17, 18, 41, 41,
	21, 22, 0, 24, 2, 3, 4, 5, 41, 41, 41, 41,
	34, 35, 12, 37, 38, 39, 40, 41, 41, 32, 41, 41,
	35, 23, 37, 38, 39, 40, 32, 41, 13, 35, 41, 37,
	38, 39, 40, 32, 21, 13, 35, 24, 37, 38, 39, 40,
	32, 21, 41, 35, 24, 37, 38, 39, 40, 41, 41, 34,
	35, 41, 37, 38, 39, 40, 3, 4, 5, 41, 41, 41,
	41, 41, 41, 12, 41, 41, 41, 41, 41, 41, 41, 41,
	41, 41, 41, 41, 41, 41, 41, 41, 41,
}
var qpShiftOfst = [42]uint16{
	23, 0, 68, 68, 68, 68, 68, 68, 68, 176, 207, 219,
	231, 243, 255, 22, 22, 199, 278, 25, 201, 6, 201, 339,
	295, 304, 205, 70, 57, 26, 26, 10, 44, 55, 67, 1,
	63, 88, 101, 26, 26, 2,
}
var qpReduceOfst = [17]int16{
	21, 35, 65, 78, 91, 104, 117, 130, 143, 254, 265, 274,
	283, 292, 301, -36, -35,
}
var qpDefault = [42]uint8{
	154, 154, 154, 154, 154, 154, 154, 154, 154, 155, 142, 142,
	142, 142, 170, 142, 142, 171, 202, 142, 172, 142, 171, 151,
	142, 142, 152, 142, 178, 150, 149, 199, 142, 180, 142, 179,
	177, 142, 142, 148, 147, 199,
}

type qpVal struct {
	term  *qpTerm
	q     *pq
	prob  *qpProb
	group *qpGroup
	terms *qpTerms
	width uint32
}

type qpStackEntry struct {
	stateno int
	major   int
	val     qpVal
}

type qpParser struct {
	stack []qpStackEntry
	st    *qpState
}

func newQpParser(st *qpState) *qpParser {
	return &qpParser{stack: []qpStackEntry{{stateno: 0}}, st: st}
}

func qpFindShiftAction(stateno, lookahead int) int {
	if stateno > qpYYMaxShift {
		return stateno
	}
	i := int(qpShiftOfst[stateno]) + lookahead
	if int(qpLookahead[i]) != lookahead {
		return int(qpDefault[stateno])
	}
	return int(qpAction[i])
}

func qpFindReduceAction(stateno, lookahead int) int {
	if stateno > 16 {
		return int(qpDefault[stateno])
	}
	i := int(qpReduceOfst[stateno]) + lookahead
	if i < 0 || i >= len(qpAction) || int(qpLookahead[i]) != lookahead {
		return int(qpDefault[stateno])
	}
	return int(qpAction[i])
}

// parse feeds one token to the parser (lemon's Parse()).  The first syntax
// error aborts the parse: libxapian's yy_syntax_error calls yy_parse_failed,
// which reports "parse error", after which the lexer stops; the public
// parse_query then retries the whole string with boolean syntax disabled.
func (p *qpParser) parse(yymajor int, term *qpTerm) {
	if p.st.err != "" {
		return
	}
	yyminor := qpVal{term: term}
	if term != nil {
		yyminor.width = term.width
	}
	// lemon's do { ... } while (yymajor != YYNOCODE && stack.size() > 1).
	steps := 0
	for {
		steps++
		if steps > 100000 {
			// Defensive: a table/lexer regression must not hang a query.
			p.st.parseFailed()
			return
		}
		yyact := qpFindShiftAction(p.stack[len(p.stack)-1].stateno, yymajor)
		if yyact >= qpYYMinReduce {
			p.reduce(yyact - qpYYMinReduce)
			if p.st.err != "" {
				return
			}
		} else if yyact <= qpYYMaxShiftReduce {
			if yyact > qpYYMaxShift {
				yyact += qpYYMinReduce - qpYYMinShiftReduce
			}
			p.stack = append(p.stack, qpStackEntry{stateno: yyact, major: yymajor, val: yyminor})
			return
		} else if yyact == qpYYAcceptAction {
			p.stack = p.stack[:len(p.stack)-1]
			return
		} else {
			p.st.parseFailed()
			return
		}
		if yymajor == qpYYNoCode || len(p.stack) <= 1 {
			return
		}
	}
}

func (p *qpParser) reduce(rule int) {
	yysize := -int(qpRuleNRHS[rule])
	if yysize > len(p.stack)-1 {
		p.st.parseFailed()
		return
	}
	rhs := p.stack[len(p.stack)-yysize:]
	// yymsp[i] addresses the RHS symbol i slots from the top (i <= 0).
	yymsp := func(i int) *qpStackEntry { return &rhs[len(rhs)-1+i] }
	lhs := qpVal{}
	switch rule {
	case 0: // query ::= expr
		if q := yymsp(0).val.q; q != nil {
			p.st.result = q
		} else {
			p.st.result = &pq{}
		}
	case 1: // query ::=
		p.st.result = &pq{}
	case 2: // expr ::= bool_arg AND bool_arg
		a, b := yymsp(-2).val.q, yymsp(0).val.q
		if !p.st.vetBoolArgs(a, b, "AND") {
			return
		}
		lhs.q = qAndEq(a, b)
	case 3: // expr ::= bool_arg NOT bool_arg
		a, b := yymsp(-2).val.q, yymsp(0).val.q
		if a == nil && p.st.flags&FlagPureNot != 0 {
			// 'NOT foo' -> '(0 * <alldocuments>) NOT foo'
			a = qScale(0, qMatchAll())
		}
		if !p.st.vetBoolArgs(a, b, "NOT") {
			return
		}
		lhs.q = qAndNotEq(a, b)
	case 4: // expr ::= bool_arg AND NOT bool_arg
		a, b := yymsp(-3).val.q, yymsp(0).val.q
		if !p.st.vetBoolArgs(a, b, "AND NOT") {
			return
		}
		lhs.q = qAndNotEq(a, b)
	case 5: // expr ::= bool_arg AND HATE_AFTER_AND bool_arg
		a, b := yymsp(-3).val.q, yymsp(0).val.q
		if !p.st.vetBoolArgs(a, b, "AND") {
			return
		}
		lhs.q = qAndNotEq(a, b)
	case 6: // expr ::= bool_arg OR bool_arg
		a, b := yymsp(-2).val.q, yymsp(0).val.q
		if !p.st.vetBoolArgs(a, b, "OR") {
			return
		}
		lhs.q = qOrEq(a, b)
	case 7: // expr ::= bool_arg XOR bool_arg
		a, b := yymsp(-2).val.q, yymsp(0).val.q
		if !p.st.vetBoolArgs(a, b, "XOR") {
			return
		}
		lhs.q = qXorEq(a, b)
	case 8: // expr ::= bool_arg SYN bool_arg
		a, b := yymsp(-2).val.q, yymsp(0).val.q
		if !p.st.vetBoolArgs(a, b, "SYN") {
			return
		}
		lhs.q = qBranch(OpSynonym, []*pq{a, b}, 0)
	case 9: // bool_arg ::=
		lhs.q = nil
	case 10: // prob_expr ::= prob
		pr := yymsp(0).val.prob
		e := pr.query
		// Handle any "+ terms".
		if pr.love != nil {
			if pr.love.n == nil {
				e = pr.love
			} else if e != nil {
				e, pr.love = pr.love, e
				e = qAddToQuery(e, OpAndMaybe, pr.love)
			} else {
				e = pr.love
			}
			pr.love = nil
		}
		// Handle any value-range filters.
		if len(pr.filterKeys) > 0 {
			if e != nil {
				e = qBranch(OpFilter, []*pq{e, pr.mergeFilters()}, 0)
			} else {
				// Make the query a boolean one.
				e = qScale(0, pr.mergeFilters())
			}
		}
		// Handle any "- terms".
		if pr.hate != nil && pr.hate.n != nil {
			if e == nil {
				// Can't just hate!
				p.st.parseFailed()
				return
			}
			e = qBranch(OpAndNot, []*pq{e, pr.hate}, 0)
		}
		lhs.q = e
	case 11: // prob ::= RANGE
		pr := &qpProb{}
		pr.addFilter(yymsp(0).val.term.name, yymsp(0).val.term.q)
		lhs.prob = pr
	case 12: // prob ::= stop_prob RANGE
		pr := yymsp(-1).val.prob
		t := yymsp(0).val.term
		pr.appendFilterRange(t.name, t.q)
		lhs.prob = pr
	case 13: // prob ::= stop_term stop_term
		t, u := yymsp(-1).val.q, yymsp(0).val.q
		pr := &qpProb{query: t}
		if u != nil {
			op := p.st.op()
			if pr.query != nil && isPositionalOp(op) {
				// Window 11 for the first pair; grows by one per term.
				pr.query = qBranch(op, []*pq{pr.query, u}, 11)
			} else {
				pr.query = qAddToQuery(pr.query, op, u)
			}
		}
		lhs.prob = pr
	case 14: // prob ::= prob stop_term
		pr := yymsp(-1).val.prob
		if t := yymsp(0).val.q; t != nil {
			pr.query = qAddToQuery(pr.query, p.st.op(), t)
		}
		lhs.prob = pr
	case 15: // prob ::= LOVE term
		pr := &qpProb{}
		if p.st.op() == OpAnd {
			pr.query = yymsp(0).val.q
		} else {
			pr.love = yymsp(0).val.q
		}
		lhs.prob = pr
	case 16: // prob ::= stop_prob LOVE term
		pr := yymsp(-2).val.prob
		if p.st.op() == OpAnd {
			pr.query = qAddToQuery(pr.query, OpAnd, yymsp(0).val.q)
		} else {
			pr.love = qAddToQuery(pr.love, OpAnd, yymsp(0).val.q)
		}
		lhs.prob = pr
	case 17: // prob ::= HATE term
		lhs.prob = &qpProb{hate: yymsp(0).val.q}
	case 18: // prob ::= stop_prob HATE term
		pr := yymsp(-2).val.prob
		pr.hate = qAddToQuery(pr.hate, OpOr, yymsp(0).val.q)
		lhs.prob = pr
	case 19: // prob ::= HATE BOOLEAN_FILTER
		pr := &qpProb{hate: yymsp(0).val.term.q}
		lhs.prob = pr
	case 20: // prob ::= stop_prob HATE BOOLEAN_FILTER
		pr := yymsp(-2).val.prob
		pr.hate = qAddToQuery(pr.hate, OpOr, yymsp(0).val.term.q)
		lhs.prob = pr
	case 21: // prob ::= BOOLEAN_FILTER
		pr := &qpProb{}
		t := yymsp(0).val.term
		pr.addFilter(t.field.grouping, t.q)
		lhs.prob = pr
	case 22: // prob ::= stop_prob BOOLEAN_FILTER
		pr := yymsp(-1).val.prob
		t := yymsp(0).val.term
		pr.appendFilter(t.field.grouping, t.q)
		lhs.prob = pr
	case 23: // prob ::= LOVE BOOLEAN_FILTER (same as BOOLEAN_FILTER)
		pr := &qpProb{}
		t := yymsp(0).val.term
		pr.addFilter(t.field.grouping, t.q)
		lhs.prob = pr
	case 24: // prob ::= stop_prob LOVE BOOLEAN_FILTER
		pr := yymsp(-2).val.prob
		t := yymsp(0).val.term
		pr.appendFilter(t.field.grouping, t.q)
		lhs.prob = pr
	case 25: // stop_prob ::= stop_term
		lhs.prob = &qpProb{query: yymsp(0).val.q}
	case 56: // stop_prob ::= prob
		lhs.prob = yymsp(0).val.prob
	case 26: // stop_term ::= TERM
		if t := yymsp(0).val.term; p.st.isStopword(t.name) {
			lhs.q = nil
		} else {
			lhs.q = t.queryWithAutoSynonyms(p.st)
		}
	case 27: // term ::= TERM
		lhs.q = yymsp(0).val.term.queryWithAutoSynonyms(p.st)
	case 28: // compound_term ::= EDIT_TERM
		lhs.q = yymsp(0).val.term.asFuzzyQuery(p.st)
	case 29: // compound_term ::= WILD_TERM
		lhs.q = yymsp(0).val.term.asWildcardQuery(p.st)
	case 30: // compound_term ::= PARTIAL_TERM
		lhs.q = yymsp(0).val.term.asPartialQuery(p.st)
	case 31: // compound_term ::= QUOTE phrase QUOTE
		lhs.q = yymsp(-1).val.terms.asPhraseQuery(p.st)
	case 32: // compound_term ::= phrased_term
		lhs.q = yymsp(0).val.terms.asPhraseQuery(p.st)
	case 33: // compound_term ::= group
		lhs.q = yymsp(0).val.group.asGroup(p.st)
	case 34: // compound_term ::= near_expr
		lhs.q = yymsp(0).val.terms.asNearQuery(p.st)
	case 35: // compound_term ::= adj_expr
		lhs.q = yymsp(0).val.terms.asAdjQuery(p.st)
	case 36: // compound_term ::= BRA expr KET
		lhs.q = yymsp(-1).val.q
	case 37: // compound_term ::= SYNONYM TERM
		lhs.q = yymsp(0).val.term.queryWithSynonyms(p.st)
	case 38: // compound_term ::= SYNONYM QUOTE phrase QUOTE
		lhs.q = yymsp(-1).val.terms.asSynonymPhraseQuery(p.st)
	case 39: // compound_term ::= UNBROKEN_WORDS
		lhs.q = yymsp(0).val.term.asUnbrokenQuery()
	case 40: // phrase ::= TERM
		t := &qpTerms{}
		yymsp(0).val.term.addPositional(t)
		lhs.terms = t
	case 41: // phrase ::= UNBROKEN_WORDS
		t := &qpTerms{}
		yymsp(0).val.term.asPositionalUnbroken(t)
		lhs.terms = t
	case 42: // phrase ::= phrase TERM
		t := yymsp(-1).val.terms
		yymsp(0).val.term.addPositional(t)
		lhs.terms = t
	case 43: // phrase ::= phrase UNBROKEN_WORDS
		t := yymsp(-1).val.terms
		yymsp(0).val.term.asPositionalUnbroken(t)
		lhs.terms = t
	case 44: // phrased_term ::= TERM PHR_TERM
		t := &qpTerms{}
		yymsp(-1).val.term.addPositional(t)
		yymsp(0).val.term.addPositional(t)
		lhs.terms = t
	case 45: // phrased_term ::= phrased_term PHR_TERM
		t := yymsp(-1).val.terms
		yymsp(0).val.term.addPositional(t)
		lhs.terms = t
	case 46: // group ::= TERM GROUP_TERM
		lhs.group = &qpGroup{terms: []*qpTerm{yymsp(-1).val.term, yymsp(0).val.term}}
	case 47: // group ::= group GROUP_TERM
		g := yymsp(-1).val.group
		g.terms = append(g.terms, yymsp(0).val.term)
		lhs.group = g
	case 48: // group ::= group EMPTY_GROUP_OK
		g := yymsp(-1).val.group
		g.emptyOK = true
		lhs.group = g
	case 49, 51: // near_expr / adj_expr ::= TERM NEAR|ADJ TERM
		t := &qpTerms{}
		yymsp(-2).val.term.addPositional(t)
		yymsp(0).val.term.addPositional(t)
		if n := yymsp(-1).val; n.term != nil {
			t.adjustWindow(n.width)
		}
		lhs.terms = t
	case 50, 52: // near_expr / adj_expr ::= ... NEAR|ADJ TERM
		t := yymsp(-2).val.terms
		yymsp(0).val.term.addPositional(t)
		if n := yymsp(-1).val; n.term != nil {
			t.adjustWindow(n.width)
		}
		lhs.terms = t
	case 53: // expr ::= prob_expr
		lhs.q = yymsp(0).val.q
	case 54: // bool_arg ::= expr
		lhs.q = yymsp(0).val.q
	case 55: // prob_expr ::= term
		lhs.q = yymsp(0).val.q
	case 57: // stop_term ::= compound_term
		lhs.q = yymsp(0).val.q
	case 58: // term ::= compound_term
		lhs.q = yymsp(0).val.q
	default:
		panic("queryparser: unknown rule")
	}
	// Goto: pop the RHS and push the LHS.
	p.stack = p.stack[:len(p.stack)-yysize]
	yyact := qpFindReduceAction(p.stack[len(p.stack)-1].stateno, int(qpRuleLHS[rule]))
	// lemon pushes the action as the new state even when it is a pending
	// reduce (the next find_shift_action returns it as stateno > MAX_SHIFT).
	if yyact == qpYYErrorAction {
		p.st.parseFailed()
		return
	}
	p.stack = append(p.stack, qpStackEntry{stateno: yyact, major: int(qpRuleLHS[rule]), val: lhs})
}
