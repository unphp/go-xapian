package xapian

import "strings"

// QueryOp mirrors Xapian::Query::op — the operator a parsed or constructed
// query node applies to its subqueries.
type QueryOp int

// Operator constants (values match xapian/query.h).
const (
	OpAnd          QueryOp = 0
	OpOr           QueryOp = 1
	OpAndNot       QueryOp = 2
	OpXor          QueryOp = 3
	OpAndMaybe     QueryOp = 4
	OpFilter       QueryOp = 5
	OpNear         QueryOp = 6
	OpPhrase       QueryOp = 7
	OpValueRange   QueryOp = 8
	OpScaleWeight  QueryOp = 9
	OpEliteSet     QueryOp = 10
	OpValueGe      QueryOp = 11
	OpValueLe      QueryOp = 12
	OpSynonym      QueryOp = 13
	OpWildcard     QueryOp = 15
	OpEditDistance QueryOp = 16
)

// opTerm is an internal leaf node standing for an exact indexed term.
const opTerm QueryOp = -1

// defaultPositionalWindow marks a positional query whose window was not given
// explicitly; the evaluator resolves it the way Xapian does (10 terms, i.e.
// slop 9) for NEAR and ADJ.
const defaultPositionalWindow = ^uint32(0)

// QueryParserFlag mirrors the FLAG_* bitmask of Xapian::QueryParser.
type QueryParserFlag uint32

// Parser flag constants (values match xapian/queryparser.h).
const (
	FlagBoolean               QueryParserFlag = 1       // AND / OR / AND NOT syntax
	FlagPhrase                QueryParserFlag = 2       // "quoted phrases"
	FlagLovehate              QueryParserFlag = 4       // +mandatory -excluded terms
	FlagBooleanAnyCase        QueryParserFlag = 8       // case-insensitive AND/OR/NOT
	FlagWildcard              QueryParserFlag = 16      // right truncation (*)
	FlagPureNot               QueryParserFlag = 32      // allow leading NOT terms
	FlagPartial               QueryParserFlag = 64      // tolerate incomplete trailing operators
	FlagSpellingCorrection    QueryParserFlag = 128     // suggest corrections for unknown words
	FlagSynonym               QueryParserFlag = 256     // expand via synonym database (requires setup)
	FlagAutoSynonyms          QueryParserFlag = 512     // automatically try synonyms when no results
	FlagAutoMultiwordSynonyms QueryParserFlag = 1024    // automatically try synonyms for single terms and term groups
	FlagCjkNgram              QueryParserFlag = 2048    // CJK n-grams
	FlagWordBreaks            QueryParserFlag = 4096    // word breaks (requires ICU in Xapian; accepted here)
	FlagWildcardMulti         QueryParserFlag = 8192    // * matches any length (incl. empty)
	FlagWildcardSingle        QueryParserFlag = 16384   // ? matches exactly one character
	FlagNoPositions           QueryParserFlag = 0x20000 // don't generate positional information
	FlagFuzzy                 QueryParserFlag = 32768   // ~term fuzzy matching (edit distance <= 2)
	FlagAccumulate            QueryParserFlag = 65536   // accumulate unstem/stoplist data
	FlagNoProperNounHeuristic QueryParserFlag = 0x40000 // stem uppercase-initial words too
)

// FlagDefault is Xapian's documented parser default: FLAG_PHRASE |
// FLAG_BOOLEAN | FLAG_LOVEHATE (= 7).
const FlagDefault QueryParserFlag = FlagPhrase | FlagBoolean | FlagLovehate

// Query is an immutable parsed query object.
type Query struct {
	node   *queryNode
	closed bool
}

// queryNode is an immutable AST node.  Nodes are GC-managed and shared by
// value between Query handles, so closing one Query never invalidates another.
type queryNode struct {
	op       QueryOp
	term     string       // leaf term, wildcard pattern, or fuzzy word
	prefix   string       // field prefix (wildcard/fuzzy expansion)
	sub      []*queryNode // operands
	distance uint32       // OpNear positional distance
	scale    float64      // OpScaleWeight factor
	slot     ValueSlot    // OpValueRange / OpValueGe / OpValueLe slot
	value    string       // OpValueRange / OpValueGe / OpValueLe bound (range: lower)
	value2   string       // OpValueRange upper bound
	pos      uint32       // term position assigned by QueryParser (description only)
	// limit caps a wildcard expansion at the most frequent terms
	// (Xapian::Query::WILDCARD_LIMIT_MOST_FREQUENT; used by FLAG_PARTIAL).
	limit int
}

// Close marks the query handle closed (no-op if already closed).
func (q *Query) Close() {
	if q != nil {
		q.closed = true
	}
}

// QueryParser converts query strings into Query objects.  Call SetDatabase
// before parsing if you rely on database-backed features (stemming decisions,
// wildcard expansion, spelling suggestions, …).
type QueryParser struct {
	db               *Database
	defaultOp        QueryOp
	prefixes         map[string]string
	stem             *Stem
	stemStrategy     StemmingStrategy
	stopper          map[string]bool
	stopStrategy     StopStrategy
	rangeProcs       []ValueRangeProcessor
	rawQuery         string // query string being parsed (for corrected-query tracking)
	correctedQuery   string // query string with spelling suggestions applied
	correctionOffset int    // byte delta between original rawQuery and correctedQuery
	lastParseErr     string // native error text of the last parse (drives the no-boolean retry)
	closed           bool
}

// NewQueryParser returns a parser with Xapian's default settings.
func NewQueryParser() (*QueryParser, error) {
	return &QueryParser{
		defaultOp:    OpOr,
		prefixes:     make(map[string]string),
		stemStrategy: StemSome, stopStrategy: StopStemmed,
	}, nil
}

// Close marks the parser handle closed (no-op if already closed).
func (qp *QueryParser) Close() {
	if qp != nil {
		qp.closed = true
	}
}

// SetDatabase binds the parser to a database (optional but recommended).
func (qp *QueryParser) SetDatabase(db *Database) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if db == nil || db.closed {
		return ErrClosed
	}
	qp.db = db
	return nil
}

// SetDefaultOp sets the operator used when a query string contains no
// explicit operators (Xapian's own default is OP_OR).
func (qp *QueryParser) SetDefaultOp(op QueryOp) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	qp.defaultOp = op
	return nil
}

// AddPrefix registers a field→prefix mapping so query strings of the form
// "field:word" match terms indexed with TermGenerator.IndexTextWithPrefix
// using that prefix.  Xapian lower-cases query words but keeps prefixes
// verbatim, so index- and query-side prefixes must be the same string.
func (qp *QueryParser) AddPrefix(field, prefix string) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	// Xapian allows an optional trailing ':' on the field name for consistency
	// with range prefixes.
	field = strings.TrimSuffix(field, ":")
	qp.prefixes[field] = prefix
	return nil
}

// SetStemmer attaches a stemmer to the query parser.
func (qp *QueryParser) SetStemmer(s *Stem) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if s == nil || s.closed {
		return ErrClosed
	}
	qp.stem = s
	return nil
}

// StemmingStrategy values mirror Xapian::QueryParser::stem_strategy.
type StemmingStrategy int

const (
	StemNone        StemmingStrategy = 0
	StemSome        StemmingStrategy = 1 // Xapian's default (STEM_SOME)
	StemAll         StemmingStrategy = 2
	StemAllZ        StemmingStrategy = 3
	StemSomeFullPos StemmingStrategy = 4
)

// SetStemmingStrategy controls which parsed terms are stemmed.
func (qp *QueryParser) SetStemmingStrategy(s StemmingStrategy) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	qp.stemStrategy = s
	return nil
}

// GetCorrectedQueryString returns the query string after replacing misspelled
// words with spelling suggestions, or "" if no corrections were made.  The
// Query returned by Parse is built from the *uncorrected* string; parse the
// corrected string again if you want to search with it.  Mirrors
// Xapian::QueryParser::get_corrected_query_string().
func (qp *QueryParser) GetCorrectedQueryString() string {
	if qp == nil || qp.closed {
		return ""
	}
	return qp.correctedQuery
}

// StopStrategy mirrors Xapian::QueryParser::stop_strategy.
type StopStrategy int

const (
	// StopNone does not use the stopper at all.
	StopNone StopStrategy = iota
	// StopAll removes stop words everywhere, including phrases and NEAR/ADJ.
	StopAll
	// StopStemmed (Xapian's default) removes stop words from free-text
	// groups but keeps them where the unstemmed form is used (phrases,
	// NEAR/ADJ, operands of boolean operators), and never drops a group
	// consisting only of stop words.
	StopStemmed
)

// SetStopper installs a stop-word list (Xapian::QueryParser::set_stopper
// with a SimpleStopper).  nil removes the stopper.
func (qp *QueryParser) SetStopper(words []string) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if words == nil {
		qp.stopper = nil
		return nil
	}
	qp.stopper = make(map[string]bool, len(words))
	for _, w := range words {
		qp.stopper[strings.ToLower(w)] = true
	}
	return nil
}

// SetStopperStrategy selects how the stopper is applied; the default is
// StopStemmed, as in libxapian >= 2.0.
func (qp *QueryParser) SetStopperStrategy(strategy StopStrategy) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if strategy < StopNone || strategy > StopStemmed {
		return newError("InvalidArgumentError", "unknown stopper strategy %d", strategy)
	}
	qp.stopStrategy = strategy
	return nil
}

// AddValueRangeProcessor registers a processor for "lo..hi" tokens
// (Xapian::QueryParser::add_valuerangeprocessor); processors are tried in
// registration order and the first that accepts the range wins.
func (qp *QueryParser) AddValueRangeProcessor(proc ValueRangeProcessor) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if proc == nil {
		return newError("InvalidArgumentError", "nil ValueRangeProcessor")
	}
	qp.rangeProcs = append(qp.rangeProcs, proc)
	return nil
}

// CombineQuery builds a composite query from two subqueries using op
// (e.g. OpAnd, OpOr, OpAndNot), mirroring Xapian::Query(op, a, b).
func CombineQuery(op QueryOp, a, b *Query) (*Query, error) {
	if a == nil || b == nil || a.closed || b.closed || a.node == nil || b.node == nil {
		return nil, ErrClosed
	}
	return &Query{node: &queryNode{op: op, sub: []*queryNode{a.node, b.node}}}, nil
}

// Parse converts a query string.  With no flags argument it uses Xapian's
// FlagDefault; pass e.g. FlagBoolean|FlagWildcard to override.  Malformed
// input under strict flags yields an error rather than a partial Query.
func (qp *QueryParser) Parse(queryString string, flags ...QueryParserFlag) (*Query, error) {
	if qp == nil || qp.closed {
		return nil, ErrClosed
	}
	f := FlagDefault
	if len(flags) > 0 {
		f = flags[0]
	}
	node, err := qp.parse(queryString, f)
	if err != nil {
		return nil, err
	}
	return &Query{node: node}, nil
}
