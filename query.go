// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/query.cc, queryparser/*.cc (Query serialisation, get_description).
// query algebra and description format
// 移植自 xapian-core 2.2.1：api/query.cc、queryparser/*.cc（Query 序列化、get_description）。
// 查询代数与描述格式。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import "strings"

// QueryOp mirrors Xapian::Query::op — the operator a parsed or constructed
// query node applies to its subqueries.
// QueryOp 对应 Xapian::Query::op——解析或构造出的
// 查询节点对其子查询应用的运算符。
type QueryOp int

// Operator constants (values match xapian/query.h).
// 运算符常量（取值与 xapian/query.h 一致）。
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
// opTerm 是表示一个精确索引词项的内部叶节点。
const opTerm QueryOp = -1

// defaultPositionalWindow marks a positional query whose window was not given
// explicitly; the evaluator resolves it the way Xapian does (10 terms, i.e.
// slop 9) for NEAR and ADJ.
// defaultPositionalWindow 标记未显式给出窗口的位置查询；
// 求值器按 Xapian 的方式（10 个词，即
// slop 9）为 NEAR 和 ADJ 解析它。
const defaultPositionalWindow = ^uint32(0)

// QueryParserFlag mirrors the FLAG_* bitmask of Xapian::QueryParser.
// QueryParserFlag 对应 Xapian::QueryParser 的 FLAG_* 位掩码。
type QueryParserFlag uint32

// Parser flag constants (values match xapian/queryparser.h).
// 解析器标志常量（取值与 xapian/queryparser.h 一致）。
const (
	FlagBoolean               QueryParserFlag = 1       // AND / OR / AND NOT syntax（中文：AND / OR / AND NOT 语法）
	FlagPhrase                QueryParserFlag = 2       // "quoted phrases"（中文："引号短语"）
	FlagLovehate              QueryParserFlag = 4       // +mandatory -excluded terms（中文：+ 表示必须包含，- 表示排除的词）
	FlagBooleanAnyCase        QueryParserFlag = 8       // case-insensitive AND/OR/NOT（中文：AND/OR/NOT 不区分大小写）
	FlagWildcard              QueryParserFlag = 16      // right truncation (*)（中文：右侧截断（*））
	FlagPureNot               QueryParserFlag = 32      // allow leading NOT terms（中文：允许开头的 NOT 词项）
	FlagPartial               QueryParserFlag = 64      // tolerate incomplete trailing operators（中文：容忍不完整的末尾运算符）
	FlagSpellingCorrection    QueryParserFlag = 128     // suggest corrections for unknown words（中文：为未知词建议更正）
	FlagSynonym               QueryParserFlag = 256     // expand via synonym database (requires setup)（中文：通过同义词数据库扩展（需要预先配置））
	FlagAutoSynonyms          QueryParserFlag = 512     // automatically try synonyms when no results（中文：无结果时自动尝试同义词）
	FlagAutoMultiwordSynonyms QueryParserFlag = 1024    // automatically try synonyms for single terms and term groups（中文：自动为单个词项和词项组尝试同义词）
	FlagCjkNgram              QueryParserFlag = 2048    // CJK n-grams（中文：CJK n-gram）
	FlagWordBreaks            QueryParserFlag = 4096    // word breaks (requires ICU in Xapian; accepted here)（中文：词间断点（Xapian 中需要 ICU；此处接受该标志））
	FlagWildcardMulti         QueryParserFlag = 8192    // * matches any length (incl. empty)（中文：* 匹配任意长度（包括空））
	FlagWildcardSingle        QueryParserFlag = 16384   // ? matches exactly one character（中文：? 恰好匹配一个字符）
	FlagNoPositions           QueryParserFlag = 0x20000 // don't generate positional information（中文：不生成位置信息）
	FlagFuzzy                 QueryParserFlag = 32768   // ~term fuzzy matching (edit distance <= 2)（中文：~term 模糊匹配（编辑距离 <= 2））
	FlagAccumulate            QueryParserFlag = 65536   // accumulate unstem/stoplist data（中文：累积未词干/停用词表数据）
	FlagNoProperNounHeuristic QueryParserFlag = 0x40000 // stem uppercase-initial words too（中文：对首字母大写的词也做词干处理）
)

// FlagDefault is Xapian's documented parser default: FLAG_PHRASE |
// FLAG_BOOLEAN | FLAG_LOVEHATE (= 7).
// FlagDefault 是 Xapian 文档中的解析器默认值：FLAG_PHRASE |
// FLAG_BOOLEAN | FLAG_LOVEHATE（= 7）。
const FlagDefault QueryParserFlag = FlagPhrase | FlagBoolean | FlagLovehate

// Query is an immutable parsed query object.
// Query 是不可变的已解析查询对象。
type Query struct {
	node   *queryNode
	closed bool
}

// queryNode is an immutable AST node.  Nodes are GC-managed and shared by
// value between Query handles, so closing one Query never invalidates another.
// queryNode 是不可变的 AST 节点。节点由 GC 管理，并在各 Query 句柄之间
// 按值共享，因此关闭一个 Query 绝不会使另一个失效。
type queryNode struct {
	op       QueryOp
	term     string       // leaf term, wildcard pattern, or fuzzy word（中文：叶词项、通配符模式或模糊词）
	prefix   string       // field prefix (wildcard/fuzzy expansion)（中文：字段前缀（通配符/模糊展开））
	sub      []*queryNode // operands（中文：操作数）
	distance uint32       // OpNear positional distance（中文：OpNear 的位置距离）
	scale    float64      // OpScaleWeight factor（中文：OpScaleWeight 的缩放因子）
	slot     ValueSlot    // OpValueRange / OpValueGe / OpValueLe slot（中文：OpValueRange / OpValueGe / OpValueLe 的槽位）
	value    string       // OpValueRange / OpValueGe / OpValueLe bound (range: lower)（中文：OpValueRange / OpValueGe / OpValueLe 的边界（范围：下界））
	value2   string       // OpValueRange upper bound（中文：OpValueRange 的上界）
	pos      uint32       // term position assigned by QueryParser (description only)（中文：QueryParser 赋予的词项位置（仅用于描述））
	// limit caps a wildcard expansion at the most frequent terms
	// (Xapian::Query::WILDCARD_LIMIT_MOST_FREQUENT; used by FLAG_PARTIAL).
	// limit 将通配符展开限制在最频繁的词项上
	// （Xapian::Query::WILDCARD_LIMIT_MOST_FREQUENT；供 FLAG_PARTIAL 使用）。
	limit int
	// wildFlags is Query::WILDCARD_PATTERN_MULTI | WILDCARD_PATTERN_SINGLE:
	// which pattern characters are active for an OpWildcard node.
	// wildFlags 是 Query::WILDCARD_PATTERN_MULTI | WILDCARD_PATTERN_SINGLE：
	// 指定 OpWildcard 节点中哪些模式字符处于启用状态。
	wildFlags uint32
}

// Close marks the query handle closed (no-op if already closed).
// Close 将查询句柄标记为已关闭（若已关闭则为空操作）。
func (q *Query) Close() {
	if q != nil {
		q.closed = true
	}
}

// QueryParser converts query strings into Query objects.  Call SetDatabase
// before parsing if you rely on database-backed features (stemming decisions,
// wildcard expansion, spelling suggestions, …).
// QueryParser 将查询字符串转换为 Query 对象。如果你依赖由数据库支持的功能
// （词干决策、通配符展开、拼写建议等），请在解析前调用 SetDatabase。
type QueryParser struct {
	db            *Database
	defaultOp     QueryOp
	prefixes      map[string]string
	stem          *Stem
	stemStrategy  StemmingStrategy
	stopper       map[string]bool
	stopStrategy  StopStrategy
	rangeProcs    []ValueRangeProcessor
	procExclusive map[string]bool
	procPlain     map[string]bool // FieldProcessors registered via AddPrefixProcessor（中文：通过 AddPrefixProcessor 注册的 FieldProcessor）
	// booleanPrefixes: field -> (prefix, exclusive); fieldProcs: field ->
	// processor (non-boolean via AddPrefixProcessor, boolean via
	// AddBooleanPrefixProcessor).
	// booleanPrefixes：field -> (prefix, exclusive)；fieldProcs：field ->
	// 处理器（非布尔字段通过 AddPrefixProcessor 注册，布尔字段通过
	// AddBooleanPrefixProcessor 注册）。
	booleanPrefixes  map[string]*qpBoolPrefix
	fieldProcs       map[string]FieldProcessor
	rawQuery         string // query string being parsed (for corrected-query tracking)（中文：正在解析的查询字符串（用于跟踪更正后的查询））
	correctedQuery   string // query string with spelling suggestions applied（中文：应用拼写建议后的查询字符串）
	correctionOffset int    // byte delta between original rawQuery and correctedQuery（中文：原始 rawQuery 与 correctedQuery 之间的字节差）
	lastParseErr     string // native error text of the last parse (drives the no-boolean retry)（中文：上一次解析的原生错误文本（驱动无布尔重试））
	closed           bool
}

// NewQueryParser returns a parser with Xapian's default settings.
// NewQueryParser 返回使用 Xapian 默认设置的解析器。
func NewQueryParser() (*QueryParser, error) {
	return &QueryParser{
		defaultOp:    OpOr,
		prefixes:     make(map[string]string),
		stemStrategy: StemSome, stopStrategy: StopStemmed,
	}, nil
}

// Close marks the parser handle closed (no-op if already closed).
// Close 将解析器句柄标记为已关闭（若已关闭则为空操作）。
func (qp *QueryParser) Close() {
	if qp != nil {
		qp.closed = true
	}
}

// SetDatabase binds the parser to a database (optional but recommended).
// SetDatabase 将解析器绑定到一个数据库（可选但推荐）。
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
// SetDefaultOp 设置查询字符串不含显式运算符时使用的运算符
// （Xapian 自身的默认值是 OP_OR）。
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
// AddPrefix 注册 field→prefix 映射，使形如 "field:word" 的查询字符串
// 匹配用 TermGenerator.IndexTextWithPrefix 按该前缀索引的词项。
// Xapian 会将查询词转为小写，但原样保留前缀，因此索引侧和查询侧的
// 前缀必须是同一个字符串。
func (qp *QueryParser) AddPrefix(field, prefix string) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	// Xapian allows an optional trailing ':' on the field name for consistency
	// with range prefixes.
	// 为与范围前缀保持一致，Xapian 允许字段名带一个可选的末尾 ':'。
	field = strings.TrimSuffix(field, ":")
	if _, ok := qp.booleanPrefixes[field]; ok {
		return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
	}
	if qp.procExclusive[field] {
		return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
	}
	qp.prefixes[field] = prefix
	return nil
}

// SetStemmer attaches a stemmer to the query parser.
// SetStemmer 为查询解析器附加一个词干器。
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
// StemmingStrategy 的取值对应 Xapian::QueryParser::stem_strategy。
type StemmingStrategy int

const (
	StemNone        StemmingStrategy = 0
	StemSome        StemmingStrategy = 1 // Xapian's default (STEM_SOME)（中文：Xapian 的默认值（STEM_SOME））
	StemAll         StemmingStrategy = 2
	StemAllZ        StemmingStrategy = 3
	StemSomeFullPos StemmingStrategy = 4
)

// SetStemmingStrategy controls which parsed terms are stemmed.
// SetStemmingStrategy 控制对哪些已解析词项进行词干处理。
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
// GetCorrectedQueryString 返回将拼写错误的词替换为拼写建议后的查询字符串，
// 如果没有做任何更正则返回 ""。Parse 返回的 Query 是基于*未更正*的字符串构造的；
// 如果想用它搜索，请再次解析更正后的字符串。对应
// Xapian::QueryParser::get_corrected_query_string()。
func (qp *QueryParser) GetCorrectedQueryString() string {
	if qp == nil || qp.closed {
		return ""
	}
	return qp.correctedQuery
}

// StopStrategy mirrors Xapian::QueryParser::stop_strategy.
// StopStrategy 对应 Xapian::QueryParser::stop_strategy。
type StopStrategy int

const (
	// StopNone does not use the stopper at all.
	// StopNone 完全不使用停用词表。
	StopNone StopStrategy = iota
	// StopAll removes stop words everywhere, including phrases and NEAR/ADJ.
	// StopAll 在所有位置移除停用词，包括短语以及 NEAR/ADJ。
	StopAll
	// StopStemmed (Xapian's default) removes stop words from free-text
	// groups but keeps them where the unstemmed form is used (phrases,
	// NEAR/ADJ, operands of boolean operators), and never drops a group
	// consisting only of stop words.
	// StopStemmed（Xapian 的默认值）从自由文本组中移除停用词，
	// 但在使用未词干形式的位置保留它们（短语、
	// NEAR/ADJ、布尔运算符的操作数），并且绝不会丢弃
	// 完全由停用词组成的组。
	StopStemmed
)

// SetStopper installs a stop-word list (Xapian::QueryParser::set_stopper
// with a SimpleStopper).  nil removes the stopper.
// SetStopper 安装停用词表（对应 Xapian::QueryParser::set_stopper
// 配合 SimpleStopper）。nil 移除停用词表。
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
// SetStopperStrategy 选择停用词表的应用方式；默认值为
// StopStemmed，与 libxapian >= 2.0 一致。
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

// FieldProcessor turns a field's value into a query
// (Xapian::FieldProcessor::operator()).  ProcessField returns an error for a
// value the processor does not understand (QueryParserError).
// FieldProcessor 将一个字段的值转换为查询
// （Xapian::FieldProcessor::operator()）。ProcessField 对处理器
// 不理解的值返回错误（QueryParserError）。
type FieldProcessor interface {
	ProcessField(word string) (*Query, error)
}

type qpBoolPrefix struct {
	prefix    string
	exclusive bool // Xapian: exclusive=true groups the field's own filters with OR（中文：Xapian：exclusive=true 时同一字段自身的过滤条件之间取 OR）
}

// AddBooleanPrefix registers field as a boolean filter prefix
// (Xapian::QueryParser::add_boolean_prefix(field, prefix, exclusive)):
// `field:value` becomes the plain term prefix+value (no stemming, case kept)
// and acts as a FILTER.  With exclusive=true, several filters of the same
// field are OR'd and different fields are AND'd; with exclusive=false all
// non-exclusive filters are AND'd together.
// AddBooleanPrefix 将 field 注册为布尔过滤前缀
// （Xapian::QueryParser::add_boolean_prefix(field, prefix, exclusive)）：
// `field:value` 变为普通词项 prefix+value（不进行词干处理，保留大小写）
// 并作为 FILTER 使用。exclusive=true 时，同一字段的多个过滤条件
// 之间取 OR，不同字段之间取 AND；exclusive=false 时所有
// 非排他过滤条件一起取 AND。
func (qp *QueryParser) AddBooleanPrefix(field, prefix string, exclusive bool) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	field = trimFieldSuffix(field)
	if field == "" {
		return newError("UnimplementedError", "Can't set the empty prefix to be a boolean filter")
	}
	if qp.booleanPrefixes == nil {
		qp.booleanPrefixes = map[string]*qpBoolPrefix{}
	}
	if qp.fieldProcs != nil {
		if _, ok := qp.fieldProcs[field]; ok {
			return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
		}
	}
	if prev, ok := qp.booleanPrefixes[field]; ok {
		if prev.exclusive != exclusive {
			return newError("InvalidOperationError", "add_boolean_prefix() with different values of the 'exclusive' parameter")
		}
		prev.prefix = prefix
		return nil
	}
	if qp.prefixes != nil {
		if _, ok := qp.prefixes[field]; ok {
			return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
		}
	}
	qp.booleanPrefixes[field] = &qpBoolPrefix{prefix: prefix, exclusive: exclusive}
	return nil
}

// AddBooleanPrefixProcessor registers a FieldProcessor for a boolean filter
// field (Xapian::QueryParser::add_boolean_prefix(field, proc, exclusive)).
// AddBooleanPrefixProcessor 为布尔过滤字段注册一个 FieldProcessor
// （Xapian::QueryParser::add_boolean_prefix(field, proc, exclusive)）。
func (qp *QueryParser) AddBooleanPrefixProcessor(field string, proc FieldProcessor, exclusive bool) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if proc == nil {
		return newError("InvalidArgumentError", "nil FieldProcessor")
	}
	field = trimFieldSuffix(field)
	if field == "" {
		return newError("UnimplementedError", "Can't set the empty prefix to be a boolean filter")
	}
	if _, ok := qp.booleanPrefixes[field]; ok {
		return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
	}
	if qp.fieldProcs == nil {
		qp.fieldProcs = map[string]FieldProcessor{}
	}
	if old, ok := qp.fieldProcs[field]; ok && old != nil {
		if qp.procExclusive[field] != exclusive {
			return newError("InvalidOperationError", "add_boolean_prefix() with different values of the 'exclusive' parameter")
		}
	}
	if qp.procExclusive == nil {
		qp.procExclusive = map[string]bool{}
	}
	if _, plain := qp.prefixes[field]; plain && exclusive {
		return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
	}
	qp.procExclusive[field] = exclusive
	delete(qp.procPlain, field)
	qp.fieldProcs[field] = proc
	return nil
}

// AddPrefixProcessor registers a FieldProcessor for a free-text field
// (Xapian::QueryParser::add_prefix(field, proc)): each word of the field is
// passed to the processor instead of being prefixed and stemmed.
// AddPrefixProcessor 为自由文本字段注册一个 FieldProcessor
// （Xapian::QueryParser::add_prefix(field, proc)）：字段中的每个词都会
// 传给处理器，而不是加前缀和做词干处理。
func (qp *QueryParser) AddPrefixProcessor(field string, proc FieldProcessor) error {
	if qp == nil || qp.closed {
		return ErrClosed
	}
	if proc == nil {
		return newError("InvalidArgumentError", "nil FieldProcessor")
	}
	field = trimFieldSuffix(field)
	if _, ok := qp.booleanPrefixes[field]; ok {
		return newError("InvalidOperationError", "Can't use add_prefix() and add_boolean_prefix() on the same field name")
	}
	if qp.fieldProcs == nil {
		qp.fieldProcs = map[string]FieldProcessor{}
	}
	if qp.procExclusive == nil {
		qp.procExclusive = map[string]bool{}
	}
	delete(qp.procExclusive, field)
	if qp.procPlain == nil {
		qp.procPlain = map[string]bool{}
	}
	qp.procPlain[field] = true
	qp.fieldProcs[field] = proc
	return nil
}

func trimFieldSuffix(field string) string {
	if len(field) > 0 && field[len(field)-1] == ':' {
		return field[:len(field)-1]
	}
	return field
}

// AddValueRangeProcessor registers a processor for "lo..hi" tokens
// (Xapian::QueryParser::add_valuerangeprocessor); processors are tried in
// registration order and the first that accepts the range wins.
// AddValueRangeProcessor 为 "lo..hi" 形式的词元注册一个处理器
// （Xapian::QueryParser::add_valuerangeprocessor）；处理器按
// 注册顺序尝试，第一个接受该范围的生效。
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
// CombineQuery 使用 op 从两个子查询构造复合查询
// （例如 OpAnd、OpOr、OpAndNot），对应 Xapian::Query(op, a, b)。
func CombineQuery(op QueryOp, a, b *Query) (*Query, error) {
	if a == nil || b == nil || a.closed || b.closed || a.node == nil || b.node == nil {
		return nil, ErrClosed
	}
	return &Query{node: &queryNode{op: op, sub: []*queryNode{a.node, b.node}}}, nil
}

// Parse converts a query string.  With no flags argument it uses Xapian's
// FlagDefault; pass e.g. FlagBoolean|FlagWildcard to override.  Malformed
// input under strict flags yields an error rather than a partial Query.
// Parse 转换查询字符串。没有 flags 参数时使用 Xapian 的
// FlagDefault；可传入例如 FlagBoolean|FlagWildcard 来覆盖。在严格标志下，
// 格式错误的输入会返回错误，而不是部分 Query。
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
