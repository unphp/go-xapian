package xapian

/*
#cgo CFLAGS: -I${SRCDIR}
#include "shim.h"
#include <stdlib.h>
*/
import "C"

import (
	"runtime"
	"unsafe"
)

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

// QueryParserFlag mirrors the FLAG_* bitmask of Xapian::QueryParser.
type QueryParserFlag uint32

// Parser flag constants (values match xapian/queryparser.h).
const (
	FlagBoolean            QueryParserFlag = 1     // AND / OR / AND NOT syntax
	FlagPhrase             QueryParserFlag = 2     // "quoted phrases"
	FlagLovehate           QueryParserFlag = 4     // +mandatory -excluded terms
	FlagBooleanAnyCase     QueryParserFlag = 8     // case-insensitive AND/OR/NOT
	FlagWildcard           QueryParserFlag = 16    // * and ? wildcards (see multi/single variants)
	FlagPureNot            QueryParserFlag = 32    // allow leading NOT terms
	FlagPartial            QueryParserFlag = 64    // tolerate incomplete trailing operators
	FlagSpellingCorrection QueryParserFlag = 128   // suggest corrections for unknown words
	FlagSynonym            QueryParserFlag = 256   // expand via synonym database (requires setup)
	FlagAutoSynonyms       QueryParserFlag = 512   // automatically try synonyms when no results
	FlagCjkNgram           QueryParserFlag = 2048  // CJK n-grams — useful for Chinese/Japanese text
	FlagWildcardMulti      QueryParserFlag = 8192  // * matches any length (incl. empty)
	FlagWildcardSingle     QueryParserFlag = 16384 // ? matches exactly one character
	FlagFuzzy              QueryParserFlag = 32768 // ~term fuzzy matching (edit distance <= 2)
)

// FlagDefault is Xapian's documented parser default: FLAG_PHRASE |
// FLAG_BOOLEAN | FLAG_LOVEHATE (= 7).
const FlagDefault QueryParserFlag = FlagPhrase | FlagBoolean | FlagLovehate

// Query is an immutable parsed query object.
type Query struct {
	h      unsafe.Pointer
	closed bool
}

// Close releases the query handle (no-op if already closed).
func (q *Query) Close() {
	if q == nil || q.closed || q.h == nil {
		return
	}
	q.closed = true
	C.gx_query_free(q.h)
	q.h = nil
	runtime.SetFinalizer(q, nil)
}

// QueryParser converts query strings into Query objects.  Call SetDatabase
// before parsing if you rely on database-backed features (spelling
// suggestions, configured stemmers, …).
type QueryParser struct {
	h      unsafe.Pointer
	closed bool
}

// NewQueryParser returns a parser with Xapian's default settings.
func NewQueryParser() (*QueryParser, error) {
	h := C.gx_qp_new()
	if h == nil {
		return nil, lastError()
	}
	qp := &QueryParser{h: h}
	runtime.SetFinalizer(qp, (*QueryParser).Close)
	return qp, nil
}

// Close releases the parser handle (no-op if already closed).
func (qp *QueryParser) Close() {
	if qp == nil || qp.closed || qp.h == nil {
		return
	}
	qp.closed = true
	C.gx_qp_free(qp.h)
	qp.h = nil
	runtime.SetFinalizer(qp, nil)
}

// SetDatabase binds the parser to a database (optional but recommended).
func (qp *QueryParser) SetDatabase(db *Database) error {
	if qp.closed {
		return ErrClosed
	}
	if C.gx_qp_set_database(qp.h, db.h) != 0 {
		return lastError()
	}
	return nil
}

// SetDefaultOp sets the operator used when a query string contains no
// explicit operators (Xapian's own default is OP_OR).
func (qp *QueryParser) SetDefaultOp(op QueryOp) error {
	if qp.closed {
		return ErrClosed
	}
	if C.gx_qp_set_default_op(qp.h, C.int(op)) != 0 {
		return lastError()
	}
	return nil
}

// AddPrefix registers a field→prefix mapping so query strings of the form
// "field:word" match terms indexed with TermGenerator.IndexTextWithPrefix
// using that prefix (mirrors Xapian::QueryParser::add_prefix).  Note that
// Xapian lower-cases query words but keeps prefixes verbatim, so index- and
// query-side prefixes must be the same string.
func (qp *QueryParser) AddPrefix(field, prefix string) error {
	if qp.closed {
		return ErrClosed
	}
	cfield := C.CString(field)
	defer C.free(unsafe.Pointer(cfield))
	cprefix := C.CString(prefix)
	defer C.free(unsafe.Pointer(cprefix))
	if C.gx_qp_add_prefix(qp.h, cfield, cprefix) != 0 {
		return lastError()
	}
	return nil
}

// SetStemmer attaches a stemmer to the query parser (Xapian::QueryParser::set_stemmer).
func (qp *QueryParser) SetStemmer(s *Stem) error {
	if qp.closed {
		return ErrClosed
	}
	if C.gx_qp_set_stemmer(qp.h, s.h) != 0 {
		return lastError()
	}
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
	if qp.closed {
		return ErrClosed
	}
	if C.gx_qp_set_stemming_strategy(qp.h, C.int(s)) != 0 {
		return lastError()
	}
	return nil
}

// CombineQuery builds a composite query from two subqueries using op
// (e.g. OpAnd, OpOr, OpAndNot), mirroring Xapian::Query(op, a, b).
func CombineQuery(op QueryOp, a, b *Query) (*Query, error) {
	if a == nil || b == nil || a.closed || b.closed {
		return nil, ErrClosed
	}
	h := C.gx_query_combine(C.int(op), a.h, b.h)
	if h == nil {
		return nil, lastError()
	}
	q := &Query{h: h}
	runtime.SetFinalizer(q, (*Query).Close)
	return q, nil
}

// Parse converts a query string.  With no flags argument it uses Xapian's
// FlagDefault; pass e.g. FlagBoolean|FlagWildcard to override.  Malformed
// input under strict flags yields an error rather than a partial Query.
func (qp *QueryParser) Parse(queryString string, flags ...QueryParserFlag) (*Query, error) {
	if qp.closed {
		return nil, ErrClosed
	}
	f := uint32(FlagDefault)
	if len(flags) > 0 {
		f = uint32(flags[0])
	}
	cs := C.CString(queryString)
	defer C.free(unsafe.Pointer(cs))
	h := C.gx_qp_parse(qp.h, cs, C.uint(f), nil)
	if h == nil {
		return nil, lastError()
	}
	q := &Query{h: h}
	runtime.SetFinalizer(q, (*Query).Close)
	return q, nil
}
