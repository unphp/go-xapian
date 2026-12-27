package xapian

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// AST helpers used by the tests below.
func qTerm(s string) *queryNode { return &queryNode{op: opTerm, term: s} }
func qOp(op QueryOp, subs ...*queryNode) *queryNode {
	return &queryNode{op: op, sub: subs}
}
func qNear(dist uint32, subs ...*queryNode) *queryNode {
	return &queryNode{op: OpNear, sub: subs, distance: dist}
}
func qWild(pattern, prefix string) *queryNode {
	// Both glob characters are active (WILDCARD_PATTERN_MULTI | _SINGLE).
	return &queryNode{op: OpWildcard, term: pattern, prefix: prefix, wildFlags: 3}
}
func qFuzzy(word, prefix string, dist uint32) *queryNode {
	return &queryNode{op: OpEditDistance, term: word, prefix: prefix, distance: dist}
}

func newTestParser(t *testing.T) *QueryParser {
	t.Helper()
	qp, err := NewQueryParser()
	if err != nil {
		t.Fatalf("NewQueryParser: %v", err)
	}
	t.Cleanup(qp.Close)
	return qp
}

func checkParse(t *testing.T, qp *QueryParser, q string, flags QueryParserFlag, want *queryNode) {
	t.Helper()
	got, err := qp.parse(q, flags)
	if err != nil {
		t.Fatalf("parse(%q, %d) returned error: %v", q, flags, err)
	}
	// Term positions are description-only metadata assigned by the parser.
	clearPos(got)
	clearPos(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parse(%q, %d) =\n%s\nwant\n%s", q, flags, dumpNode(got), dumpNode(want))
	}
}

func clearPos(n *queryNode) {
	if n == nil {
		return
	}
	n.pos = 0
	for _, s := range n.sub {
		clearPos(s)
	}
}

func dumpNode(n *queryNode) string {
	if n == nil {
		return "<nil>"
	}
	var b strings.Builder
	b.WriteString("{op:")
	b.WriteString(queryOpName(n.op))
	if n.term != "" {
		b.WriteString(" term:" + n.term)
	}
	if n.prefix != "" {
		b.WriteString(" prefix:" + n.prefix)
	}
	if n.distance != 0 {
		b.WriteString(" distance:")
		b.WriteString(strconv.FormatUint(uint64(n.distance), 10))
	}
	if len(n.sub) > 0 {
		b.WriteString(" sub:[")
		for i, s := range n.sub {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(dumpNode(s))
		}
		b.WriteString("]")
	}
	b.WriteString("}")
	return b.String()
}

func queryOpName(op QueryOp) string {
	switch op {
	case opTerm:
		return "opTerm"
	case OpAnd:
		return "OpAnd"
	case OpOr:
		return "OpOr"
	case OpAndNot:
		return "OpAndNot"
	case OpXor:
		return "OpXor"
	case OpAndMaybe:
		return "OpAndMaybe"
	case OpFilter:
		return "OpFilter"
	case OpNear:
		return "OpNear"
	case OpPhrase:
		return "OpPhrase"
	case OpWildcard:
		return "OpWildcard"
	case OpEditDistance:
		return "OpEditDistance"
	default:
		return "QueryOp(" + strconv.Itoa(int(op)) + ")"
	}
}

func TestParseEmptyQuery(t *testing.T) {
	qp := newTestParser(t)
	for _, q := range []string{"", "   ", "\t\n  ", ",,,"} {
		checkParse(t, qp, q, 0, &queryNode{op: OpAnd})
		checkParse(t, qp, q, FlagDefault, &queryNode{op: OpAnd})
	}
}

func TestParsePlainWordsAndDefaultOp(t *testing.T) {
	qp := newTestParser(t)
	checkParse(t, qp, "hello", 0, qTerm("hello"))
	checkParse(t, qp, "HeLLo WORLD", 0, qOp(OpOr, qTerm("hello"), qTerm("world")))
	checkParse(t, qp, "a b c", 0, qOp(OpOr, qTerm("a"), qTerm("b"), qTerm("c")))
	checkParse(t, qp, "foo-bar", 0, qOp(OpPhrase, qTerm("foo"), qTerm("bar")))
	// Punctuation inside words follows tokenizer.go's word-continue rules.
	checkParse(t, qp, "C++ go1.27", 0, qOp(OpOr, qTerm("c++"), qTerm("go1.27")))

	if err := qp.SetDefaultOp(OpAnd); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, "a b", 0, qOp(OpAnd, qTerm("a"), qTerm("b")))
	if err := qp.SetDefaultOp(OpOr); err != nil {
		t.Fatal(err)
	}
	// Unicode lowercasing and CJK words.
	checkParse(t, qp, "ÜBER 怡宝", 0, qOp(OpOr, qTerm("über"), qTerm("怡宝")))
}

func TestParsePrefixes(t *testing.T) {
	qp := newTestParser(t)
	if err := qp.AddPrefix("hw", "HW"); err != nil {
		t.Fatal(err)
	}
	if err := qp.AddPrefix("name", "NAME"); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, "hw:Hello", 0, qTerm("HWhello"))
	// Field names are case-sensitive in Xapian; an unregistered spelling is
	// not a prefix (the colon then acts as a phrase generator).
	checkParse(t, qp, "HW:Hello", 0, qOp(OpPhrase, qTerm("hw"), qTerm("hello")))
	// Exact key fallback.
	if err := qp.AddPrefix("MiXeD", "PREFIX"); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, "MiXeD:Word", 0, qTerm("PREFIXword"))
	// Unknown field is not an error; colon is treated as punctuation.
	checkParse(t, qp, "unknown:hello", 0, qOp(OpPhrase, qTerm("unknown"), qTerm("hello")))
	checkParse(t, qp, "hw:hello world", 0, qOp(OpOr, qTerm("HWhello"), qTerm("world")))
}

func TestParseBooleanOperators(t *testing.T) {
	qp := newTestParser(t)
	const f = FlagBoolean
	checkParse(t, qp, "a AND b", f, qOp(OpAnd, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "a AND b AND c", f, qOp(OpAnd, qTerm("a"), qTerm("b"), qTerm("c")))
	checkParse(t, qp, "a OR b", f, qOp(OpOr, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "a XOR b", f, qOp(OpXor, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "a AND NOT b", f, qOp(OpAndNot, qTerm("a"), qTerm("b")))
	// FILTER / AND MAYBE are not libxapian keywords: plain words.
	checkParse(t, qp, "a FILTER b", f, qOp(OpOr, qTerm("a"), qTerm("filter"), qTerm("b")))
	checkParse(t, qp, "a AND MAYBE b", f, qOp(OpAnd, qTerm("a"), qOp(OpOr, qTerm("maybe"), qTerm("b"))))
	checkParse(t, qp, "a NEAR/3 b", f, qNear(2, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "a NEAR b", f, qNear(9, qTerm("a"), qTerm("b")))
	// PHRASE is not a libxapian keyword (ADJ is): plain words.
	checkParse(t, qp, "a PHRASE b", f, qOp(OpOr, qTerm("a"), qTerm("phrase"), qTerm("b")))
	checkParse(t, qp, "a ADJ b", f, &queryNode{op: OpPhrase, distance: 9, sub: []*queryNode{qTerm("a"), qTerm("b")}})
	checkParse(t, qp, "a ADJ/2 b ADJ/3 c", f, &queryNode{op: OpPhrase, distance: 2, sub: []*queryNode{qTerm("a"), qTerm("b"), qTerm("c")}})

	// Precedence: OR/XOR lowest, AND family higher, NOT highest.
	checkParse(t, qp, "a AND b OR c", f,
		qOp(OpOr, qOp(OpAnd, qTerm("a"), qTerm("b")), qTerm("c")))
	checkParse(t, qp, "a OR b AND c", f,
		qOp(OpOr, qTerm("a"), qOp(OpAnd, qTerm("b"), qTerm("c"))))
	checkParse(t, qp, "a XOR b AND c", f,
		qOp(OpXor, qTerm("a"), qOp(OpAnd, qTerm("b"), qTerm("c"))))
	// 'NOT a AND b' == '(NOT a) AND b' with NOT a = '(0 * <alldocuments>) AND_NOT a'.
	checkParse(t, qp, "NOT a AND b", f|FlagPureNot,
		qOp(OpAnd, qOp(OpAndNot, &queryNode{op: OpScaleWeight, scale: 0, sub: []*queryNode{qTerm("")}}, qTerm("a")), qTerm("b")))
	checkParse(t, qp, "(a OR b) AND c", f,
		qOp(OpAnd, qOp(OpOr, qTerm("a"), qTerm("b")), qTerm("c")))

	// Case sensitivity: lowercase operators are ordinary words by default.
	checkParse(t, qp, "a and b", f,
		qOp(OpOr, qTerm("a"), qTerm("and"), qTerm("b")))
	checkParse(t, qp, "a and b", FlagBoolean|FlagBooleanAnyCase,
		qOp(OpAnd, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "a And Not b", FlagBoolean|FlagBooleanAnyCase,
		qOp(OpAndNot, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "a or b And c", FlagBoolean|FlagBooleanAnyCase,
		qOp(OpOr, qTerm("a"), qOp(OpAnd, qTerm("b"), qTerm("c"))))
}

func TestParsePureNot(t *testing.T) {
	qp := newTestParser(t)
	// FLAG_PURE_NOT alone is not enough: without FLAG_BOOLEAN "NOT" is a word.
	checkParse(t, qp, "NOT foo", FlagPureNot, qOp(OpOr, qTerm("not"), qTerm("foo")))
	// 'NOT foo' -> '(0 * <alldocuments>) AND_NOT foo' (libxapian).
	checkParse(t, qp, "NOT foo", FlagBoolean|FlagPureNot,
		qOp(OpAndNot, &queryNode{op: OpScaleWeight, scale: 0, sub: []*queryNode{qTerm("")}}, qTerm("foo")))
	for _, fl := range []QueryParserFlag{FlagBoolean, FlagDefault} {
		if _, err := qp.parse("NOT foo", fl); !IsTypeError(err, "QueryParserError") {
			t.Errorf("parse(NOT foo, %v) error = %v, want QueryParserError", fl, err)
		}
	}
	checkParse(t, qp, "foo NOT bar", FlagDefault, qOp(OpAndNot, qTerm("foo"), qTerm("bar")))
}

func TestParseLovehate(t *testing.T) {
	qp := newTestParser(t)
	const f = FlagLovehate
	checkParse(t, qp, "+hello", f, qTerm("hello"))
	checkParse(t, qp, "-world", f, qTerm("world"))
	checkParse(t, qp, "+hello -world", f, qOp(OpAndNot, qTerm("hello"), qTerm("world")))
	checkParse(t, qp, "hello -world", f, qOp(OpAndNot, qTerm("hello"), qTerm("world")))
	checkParse(t, qp, "+a +b", f, qOp(OpAnd, qTerm("a"), qTerm("b")))
	checkParse(t, qp, "+a b -c", f, qOp(OpAndNot, qOp(OpAndMaybe, qTerm("a"), qTerm("b")), qTerm("c")))
	checkParse(t, qp, "a b -c", f, qOp(OpAndNot, qOp(OpOr, qTerm("a"), qTerm("b")), qTerm("c")))
	checkParse(t, qp, "-a -b", f, qOp(OpOr, qTerm("a"), qTerm("b")))
	// A hyphen inside a word is never lovehate.
	checkParse(t, qp, "foo-bar", FlagDefault, qOp(OpPhrase, qTerm("foo"), qTerm("bar")))
	// Parenthesised lovehate group.
	checkParse(t, qp, "(+a -b) OR c", FlagDefault,
		qOp(OpOr, qOp(OpAndNot, qTerm("a"), qTerm("b")), qTerm("c")))
	// Lovehate inside parentheses after a plain term.
	checkParse(t, qp, "a (b -c)", FlagDefault,
		qOp(OpOr, qTerm("a"), qOp(OpAndNot, qTerm("b"), qTerm("c"))))
	// Lovehate combined with explicit boolean operators.
	checkParse(t, qp, "+a AND b", FlagDefault, qOp(OpAnd, qTerm("a"), qTerm("b")))
}

func TestParsePhrases(t *testing.T) {
	qp := newTestParser(t)
	checkParse(t, qp, `"a b c"`, FlagPhrase,
		qOp(OpPhrase, qTerm("a"), qTerm("b"), qTerm("c")))
	checkParse(t, qp, `"Hello"`, FlagPhrase, qTerm("hello"))
	// Without FlagPhrase quotes are just punctuation.
	checkParse(t, qp, `"hello world"`, 0, qOp(OpOr, qTerm("hello"), qTerm("world")))
	// Prefixed phrase applies the prefix to every term.
	if err := qp.AddPrefix("title", "T"); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, `title:"a b"`, FlagPhrase,
		qOp(OpPhrase, qTerm("Ta"), qTerm("Tb")))
}

func TestParseWildcards(t *testing.T) {
	qp := newTestParser(t)
	if err := qp.AddPrefix("goods_name", "NAME"); err != nil {
		t.Fatal(err)
	}

	// Right truncation only (FlagWildcard).
	checkParse(t, qp, "fre*", FlagWildcard, qWild("fre*", ""))
	checkParse(t, qp, "goods_name:怡宝*", FlagWildcard, qWild("怡宝*", "NAME"))
	checkParse(t, qp, "NAME怡宝*", FlagWildcard, qWild("name怡宝*", ""))

	// Glob wildcards take precedence over FlagWildcard.
	checkParse(t, qp, "fre*", FlagWildcard|FlagWildcardMulti, qWild("fre*", ""))
	checkParse(t, qp, "searc?", FlagWildcardSingle, &queryNode{op: OpWildcard, term: "searc?", wildFlags: 2})
	checkParse(t, qp, "*abc*", FlagWildcardMulti, &queryNode{op: OpWildcard, term: "*abc*", wildFlags: 1})
	checkParse(t, qp, "a?c*", FlagWildcardMulti|FlagWildcardSingle, qWild("a?c*", ""))
	checkParse(t, qp, "a?c*", FlagWildcardMulti, qOp(OpOr, qTerm("a"), &queryNode{op: OpWildcard, term: "c*", wildFlags: 1}))

	// No wildcard flags: '*' and '?' are stripped.
	checkParse(t, qp, "fre*", 0, qTerm("fre"))
	checkParse(t, qp, "searc?", 0, qTerm("searc"))
}

func TestParseFuzzy(t *testing.T) {
	qp := newTestParser(t)
	if err := qp.AddPrefix("hw", "HW"); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, "hello~", FlagFuzzy, qFuzzy("hello", "", 2))
	checkParse(t, qp, "hello~3", FlagFuzzy, qFuzzy("hello", "", 3))
	checkParse(t, qp, "hw:Hello~1", FlagFuzzy, qFuzzy("hello", "HW", 1))
	// Without FlagFuzzy '~' is punctuation.
	checkParse(t, qp, "hello~", 0, qTerm("hello"))
}

func TestParseStemming(t *testing.T) {
	stem, err := NewStem("english")
	if err != nil {
		t.Fatal(err)
	}
	defer stem.Close()
	qp := newTestParser(t)
	if err := qp.SetStemmer(stem); err != nil {
		t.Fatal(err)
	}
	if err := qp.AddPrefix("hw", "HW"); err != nil {
		t.Fatal(err)
	}

	// StemNone disables stemming.
	_ = qp.SetStemmingStrategy(StemNone)
	checkParse(t, qp, "running", 0, qTerm("running"))

	// StemAll uses the bare stem, StemAllZ the Z-prefixed stem.
	_ = qp.SetStemmingStrategy(StemAll)
	checkParse(t, qp, "running", 0, qTerm(stem.stem("running")))
	checkParse(t, qp, "hw:running", 0, qTerm("HW"+stem.stem("running")))
	_ = qp.SetStemmingStrategy(StemAllZ)
	checkParse(t, qp, "running", 0, qTerm("Z"+stem.stem("running")))
	checkParse(t, qp, "hw:running", 0, qTerm("ZHW"+stem.stem("running")))

	// StemSome always uses the Z-stemmed term (libxapian 2.2.1: no
	// database-dependent fallback to the unstemmed form).
	_ = qp.SetStemmingStrategy(StemSome)
	stemmed := stem.stem("running")
	checkParse(t, qp, "running", 0, qTerm("Z"+stemmed))
	checkParse(t, qp, "hw:running", 0, qTerm("ZHW"+stemmed))

	// A database does not change the term choice, only synonyms do.
	qp.SetDatabase(&Database{st: &fakeTermStorage{terms: map[string]bool{"Z" + stemmed: true}}})
	checkParse(t, qp, "running", 0, qTerm("Z"+stemmed))
	checkParse(t, qp, "hw:running", 0, qTerm("ZHW"+stemmed))
	qp.SetDatabase(&Database{st: &fakeTermStorage{terms: map[string]bool{}}})
	checkParse(t, qp, "running", 0, qTerm("Z"+stemmed))

	// Wildcards, fuzzy words and phrase terms are never stemmed.
	checkParse(t, qp, "running*", FlagWildcard, qWild("running*", ""))
	checkParse(t, qp, "running~", FlagFuzzy, qFuzzy("running", "", 2))
	checkParse(t, qp, `"running shoes"`, FlagPhrase,
		qOp(OpPhrase, qTerm("running"), qTerm("shoes")))
}

func TestParseCjkNgram(t *testing.T) {
	qp := newTestParser(t)
	checkParse(t, qp, "怡宝", FlagCjkNgram,
		qOp(OpAnd, qTerm("怡"), qTerm("怡宝"), qTerm("宝")))
	checkParse(t, qp, "怡宝", 0, qTerm("怡宝"))
	if err := qp.AddPrefix("name", "NAME"); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, "name:怡宝", FlagCjkNgram,
		qOp(OpAnd, qTerm("NAME怡"), qTerm("NAME怡宝"), qTerm("NAME宝")))
}

func TestParseMalformedQueries(t *testing.T) {
	qp := newTestParser(t)
	for _, q := range []string{
		"foo AND", "AND foo", "foo OR", "foo AND NOT",
		"NOT", "foo XOR", "(foo AND)",
	} {
		_, err := qp.parse(q, FlagDefault)
		if !IsTypeError(err, "QueryParserError") {
			t.Errorf("parse(%q, FlagDefault) error = %v, want QueryParserError", q, err)
		}
	}
	// libxapian tolerates unbalanced brackets and an unterminated quote:
	// both are implicitly closed at the end of the query.
	for _, q := range []string{"(foo", "foo)", `foo "unterminated`} {
		if _, err := qp.parse(q, FlagDefault); err != nil {
			t.Errorf("parse(%q, FlagDefault) error = %v, want success", q, err)
		}
	}
}

func TestParsePartialFlag(t *testing.T) {
	qp := newTestParser(t)
	// FLAG_PARTIAL makes the final word (with no trailing characters) a
	// prefix wildcard (limited to the 100 most frequent expansions, as in
	// libxapian) ORed with the exact term.  It does NOT tolerate incomplete
	// boolean operators.
	checkParse(t, qp, "foo", FlagDefault|FlagPartial,
		qOp(OpOr, &queryNode{op: OpWildcard, term: "foo*", limit: 100, wildFlags: 1}, qTerm("foo")))
	checkParse(t, qp, "foo ", FlagDefault|FlagPartial, qTerm("foo"))
	for _, q := range []string{"foo AND", "foo OR", "foo AND NOT", "foo XOR", "foo AND "} {
		if _, err := qp.parse(q, FlagDefault|FlagPartial); !IsTypeError(err, "QueryParserError") {
			t.Errorf("parse(%q, FlagDefault|FlagPartial) error = %v, want QueryParserError", q, err)
		}
	}
	// Unbalanced parentheses are tolerated (implicitly closed).
	for _, q := range []string{"(foo", "foo)"} {
		if _, err := qp.parse(q, FlagDefault|FlagPartial); err != nil {
			t.Errorf("parse(%q, FlagDefault|FlagPartial) error = %v, want success", q, err)
		}
	}
}

func TestParseViaPublicAPI(t *testing.T) {
	qp := newTestParser(t)
	// No flags argument uses FlagDefault.
	q, err := qp.Parse("hello AND world")
	if err != nil {
		t.Fatal(err)
	}
	want := qOp(OpAnd, qTerm("hello"), qTerm("world"))
	clearPos(q.node)
	if !reflect.DeepEqual(q.node, want) {
		t.Fatalf("Parse default flags = %s, want %s", dumpNode(q.node), dumpNode(want))
	}
	q.Close()
	qp.Close()
	if _, err := qp.Parse("hello"); err != ErrClosed {
		t.Fatalf("Parse after Close = %v, want ErrClosed", err)
	}
}

// fakeTermStorage is a minimal storage implementation for parser unit tests
// that only needs to answer TermInfo queries.
type fakeTermStorage struct {
	terms map[string]bool
}

func (f *fakeTermStorage) DocCount() uint32    { return 0 }
func (f *fakeTermStorage) NextDocID() uint32   { return 1 }
func (f *fakeTermStorage) TotalDocLen() uint64 { return 0 }
func (f *fakeTermStorage) AvgDocLen() float64  { return 0 }
func (f *fakeTermStorage) TermInfo(term string) (termInfo, bool) {
	return termInfo{DocFreq: 1}, f.terms[term]
}
func (f *fakeTermStorage) AllTerms() []string { return nil }
func (f *fakeTermStorage) Postings(string) ([]posting, error) {
	return nil, nil
}
func (f *fakeTermStorage) GetDoc(uint32) (*docRecord, error) { return nil, nil }
func (f *fakeTermStorage) Add(*docRecord, []termPosting) (uint32, error) {
	return 0, nil
}
func (f *fakeTermStorage) Replace(uint32, *docRecord, []termPosting) error { return nil }
func (f *fakeTermStorage) Delete(uint32) error                             { return nil }
func (f *fakeTermStorage) Commit() error                                   { return nil }
func (f *fakeTermStorage) Close() error                                    { return nil }

func TestParseXapianWordRules(t *testing.T) {
	qp := newTestParser(t)
	checkParse(t, qp, "email@example.com", 0,
		qOp(OpPhrase, qTerm("email"), qTerm("example"), qTerm("com")))
	checkParse(t, qp, "U.S.A.", 0, qTerm("usa"))
	checkParse(t, qp, "AT&T", 0, qTerm("at&t"))
	checkParse(t, qp, "C++", 0, qTerm("c++"))
	checkParse(t, qp, "don't", 0, qTerm("don't"))
	checkParse(t, qp, "3.14", 0, qTerm("3.14"))
	checkParse(t, qp, "x_y", 0, qTerm("x_y"))
	checkParse(t, qp, "foo,bar", 0, qOp(OpOr, qTerm("foo"), qTerm("bar")))
	// Field names are case-sensitive; registered fields apply to every term of
	// an implicit phrase.
	if err := qp.AddPrefix("name", "NAME"); err != nil {
		t.Fatal(err)
	}
	checkParse(t, qp, "name:foo.bar", 0,
		qOp(OpPhrase, qTerm("NAMEfoo"), qTerm("NAMEbar")))
	checkParse(t, qp, "NAME:foo", 0, qOp(OpPhrase, qTerm("name"), qTerm("foo")))
}
