// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_database.cc (the
// read-side Database::Internal methods: open_leaf_postlist, open_allterms,
// open_value_list, get_doclength, get_unique_terms, get_wdfdocmax, the
// version-file statistics and get_used_docid_range) as the ShardDB the
// matcher port sees, and Enquire::Internal::get_mset's parameter handling
// (api/enquire.cc: the default check_at_least, the empty-query MSet).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_database.cc（读侧的
// Database::Internal 方法：open_leaf_postlist、open_allterms、
// open_value_list、get_doclength、get_unique_terms、get_wdfdocmax、
// version 文件统计信息和 get_used_docid_range），作为匹配器移植版看到的
// ShardDB，以及 Enquire::Internal::get_mset 的参数处理
// （api/enquire.cc：默认的 check_at_least、空查询的 MSet）。

package xapian

import (
	"errors"
	"os"

	"github.com/unphp/go-xapian/glass"
	"github.com/unphp/go-xapian/matcher"
)

// portedMatcher selects the ported matcher for local glass databases; set
// XAPIAN_LEGACY_EVALUATOR=1 to use the original set-based evaluator instead
// (three-way comparison during the port).
// portedMatcher 为本地 glass 数据库选择已移植的匹配器；设置
// XAPIAN_LEGACY_EVALUATOR=1 可改用原有的基于集合的求值器
// （移植期间用于三方比较）。
var portedMatcher = os.Getenv("XAPIAN_LEGACY_EVALUATOR") == ""

// glassShard adapts a read-only glass database to matcher.ShardDB.  All
// table access goes through the handle's read lock, one call at a time.
// glassShard 将只读 glass 数据库适配为 matcher.ShardDB。所有表访问都
// 通过句柄的读锁进行，每次只进行一次调用。
type glassShard struct {
	gs       *glassStorage
	lock     func()
	unlock   func()
	postlist *glass.Table
	termlist *glass.Table
	position *glass.Table
	doclenPl *glass.PostList
	vm       *glass.ValueManager
}

// newGlassShard wraps a locked glass storage.  Every method takes the lock
// for its own duration (the lock is not reentrant).
// newGlassShard 包装一个已加锁的 glass 存储。每个方法只在自身执行期间
// 持锁（该锁不可重入）。
func newGlassShard(l *lockedGlassStorage) *glassShard {
	gs := l.glassStorage
	s := &glassShard{gs: gs, postlist: gs.tables[glass.Postlist], termlist: gs.tables[glass.Termlist], position: gs.tables[glass.Position]}
	s.lock = func() { l.rlock() }
	s.unlock = func() { l.runlock() }
	return s
}

func (s *glassShard) DocCount() uint32 { return s.gs.version.DocCount }

func (s *glassShard) TotalLength() uint64 { return s.gs.version.TotalLen }

// GetUsedDocIDRange is GlassDatabase::get_used_docid_range.
// GetUsedDocIDRange 即 GlassDatabase::get_used_docid_range。
func (s *glassShard) GetUsedDocIDRange() (uint32, uint32) {
	last := s.gs.version.LastDocID
	if last == s.gs.version.DocCount {
		// Contiguous range starting at 1.
		// 从 1 开始的连续范围。
		return 1, last
	}
	s.lock()
	defer s.unlock()
	first, l, err := glass.GetUsedDocIDRange(s.postlist)
	if err != nil {
		// GlassDatabase::get_used_docid_range throws in libxapian; the match
		// boundary turns the panic into the public error.
		// GlassDatabase::get_used_docid_range 在 libxapian 中抛出异常；
		// 匹配边界把这个 panic 转换为对外错误。
		panic(err)
	}
	return first, l
}

func (s *glassShard) DocLengthLowerBound() uint32 { return s.gs.version.DocLenLB }
func (s *glassShard) DocLengthUpperBound() uint32 { return s.gs.version.DocLenUB }

// UniqueTermsLowerBound is GlassVersionFile::get_unique_terms_lower_bound.
// UniqueTermsLowerBound 即 GlassVersionFile::get_unique_terms_lower_bound。
func (s *glassShard) UniqueTermsLowerBound() uint32 {
	v := s.gs.version
	if v.TotalLen == 0 {
		return 0
	}
	return (v.DocLenLB-1)/v.WdfUB + 1
}

// UniqueTermsUpperBound is Database::Internal::get_unique_terms_upper_bound.
// UniqueTermsUpperBound 即 Database::Internal::get_unique_terms_upper_bound。
func (s *glassShard) UniqueTermsUpperBound() uint32 { return s.gs.version.DocLenUB }

// GetDoclength is GlassDatabase::get_doclength through the cached doclen
// postlist (GlassPostListTable::get_doclength).
// GetDoclength 通过缓存的 doclen 倒排表实现 GlassDatabase::get_doclength
// （GlassPostListTable::get_doclength）。
func (s *glassShard) GetDoclength(did uint32) uint32 {
	s.lock()
	defer s.unlock()
	if s.doclenPl == nil {
		s.doclenPl = glass.OpenPostListPersistent(s.postlist, s.position, "")
	}
	l, ok := glass.GetDoclength(s.doclenPl, did)
	if !ok {
		if err := s.doclenPl.Err(); err != nil {
			panic(err)
		}
		return 0
	}
	return l
}

// GetUniqueTerms is GlassDatabase::get_unique_terms.
// GetUniqueTerms 即 GlassDatabase::get_unique_terms。
func (s *glassShard) GetUniqueTerms(did uint32) uint32 {
	s.lock()
	defer s.unlock()
	tl, err := glass.NewDocTermList(s.termlist, s.postlist, s.position, did)
	if err != nil {
		panic(err)
	}
	if tl.NotPresent() {
		return 0
	}
	return tl.GetUniqueTerms()
}

// GetWdfdocmax is GlassDatabase::get_wdfdocmax: the largest wdf in the
// document's term list.
// GetWdfdocmax 即 GlassDatabase::get_wdfdocmax：文档词表中最大的 wdf。
func (s *glassShard) GetWdfdocmax(did uint32) uint32 {
	s.lock()
	defer s.unlock()
	tl, err := glass.NewDocTermList(s.termlist, s.postlist, s.position, did)
	if err != nil {
		panic(err)
	}
	if tl.NotPresent() {
		return 0
	}
	var maxWdf uint32
	for {
		atEnd, err := tl.Next()
		if err != nil {
			panic(err)
		}
		if atEnd {
			break
		}
		if w := tl.GetWDF(); w > maxWdf {
			maxWdf = w
		}
	}
	return maxWdf
}

// GetFreqs is GlassDatabase::get_freqs.
// GetFreqs 即 GlassDatabase::get_freqs。
func (s *glassShard) GetFreqs(term string) (uint32, uint32) {
	s.lock()
	defer s.unlock()
	f, err := glass.GetFreqs(s.postlist, term)
	if err != nil {
		panic(err)
	}
	return f.TermFreq, f.CollFreq
}

// HasPositions is GlassDatabase::has_positions.
// HasPositions 即 GlassDatabase::has_positions。
func (s *glassShard) HasPositions() bool { return !s.position.Empty() }

// OpenLeafPostList is GlassDatabase::open_leaf_postlist.
// OpenLeafPostList 即 GlassDatabase::open_leaf_postlist。
func (s *glassShard) OpenLeafPostList(term string, needReadPos bool) *matcher.LeafPostList {
	s.lock()
	defer s.unlock()
	if term == "" {
		doccount := s.gs.version.DocCount
		if doccount == 0 {
			return nil
		}
		if s.gs.version.LastDocID == doccount {
			// ContiguousAllDocsPostList(doccount)
			// 对应 ContiguousAllDocsPostList(doccount)。
			return matcher.NewLeafPostListContiguous(glass.NewContiguousAllDocsPostList(doccount))
		}
		// GlassAllDocsPostList(db, doccount)
		// 对应 GlassAllDocsPostList(db, doccount)。
		pl := glass.OpenPostList(s.postlist, s.position, "")
		pl.SetAllDocs(doccount)
		return matcher.NewLeafPostList(pl, "")
	}
	pl := glass.OpenPostList(s.postlist, s.position, term)
	if pl.GetTermfreq() == 0 {
		return nil
	}
	return matcher.NewLeafPostList(pl, term)
}

// OpenAllTerms is GlassDatabase::open_allterms(prefix).
// OpenAllTerms 即 GlassDatabase::open_allterms(prefix)。
func (s *glassShard) OpenAllTerms(prefix string) matcher.TermListIter {
	return &glassTerms{list: glass.NewAllTermsList(s.postlist, prefix), lock: s.lock, unlock: s.unlock}
}

// Release is ~GlassAllTermsList (the cursor's block buffer returns to the
// pool).
// Release 即 ~GlassAllTermsList（游标的块缓冲归还到池中）。
func (g *glassTerms) Release() {
	if r, ok := g.list.(interface{ Release() }); ok {
		g.lock()
		defer g.unlock()
		r.Release()
	}
}

// OpenValueList is GlassDatabase::open_value_list(slot).
// OpenValueList 即 GlassDatabase::open_value_list(slot)。
func (s *glassShard) OpenValueList(slot uint32) matcher.ValueListIter {
	return &glassValues{list: glass.NewValueList(s.postlist, slot), lock: s.lock, unlock: s.unlock}
}

func (s *glassShard) valueManager() *glass.ValueManager {
	if s.vm == nil {
		s.vm = glass.NewValueManager(s.postlist, s.termlist)
	}
	return s.vm
}

// GetValueLowerBound is GlassDatabase::get_value_lower_bound.
// GetValueLowerBound 即 GlassDatabase::get_value_lower_bound。
func (s *glassShard) GetValueLowerBound(slot uint32) string {
	s.lock()
	defer s.unlock()
	v, err := s.valueManager().GetValueLowerBound(slot)
	if err != nil {
		panic(err)
	}
	return v
}

// GetValueUpperBound is GlassDatabase::get_value_upper_bound.
// GetValueUpperBound 即 GlassDatabase::get_value_upper_bound。
func (s *glassShard) GetValueUpperBound(slot uint32) string {
	s.lock()
	defer s.unlock()
	v, err := s.valueManager().GetValueUpperBound(slot)
	if err != nil {
		panic(err)
	}
	return v
}

// GetValueFreq is GlassDatabase::get_value_freq.
// GetValueFreq 即 GlassDatabase::get_value_freq。
func (s *glassShard) GetValueFreq(slot uint32) uint32 {
	s.lock()
	defer s.unlock()
	f, err := s.valueManager().GetValueFreq(slot)
	if err != nil {
		panic(err)
	}
	return f
}

// OpenTermList is GlassDatabase::open_term_list(did).
// OpenTermList 即 GlassDatabase::open_term_list(did)。
func (s *glassShard) OpenTermList(did uint32) matcher.DocTermListIter {
	s.lock()
	tl, err := glass.NewDocTermList(s.termlist, s.postlist, s.position, did)
	s.unlock()
	if err != nil {
		panic(err)
	}
	if tl.NotPresent() {
		return nil
	}
	return &glassTerms{list: tl, lock: s.lock, unlock: s.unlock}
}

// glassTerms serialises access to a glass term iterator (the handle's read
// lock is not reentrant, so it is taken per call).
// glassTerms 串行化对 glass 词表迭代器的访问（句柄的读锁不可重入，
// 因此每次调用都获取一次锁）。
type glassTerms struct {
	list interface {
		Next() (bool, error)
		SkipTo(string) (bool, error)
		CurrentTerm() string
	}
	lock, unlock func()
}

func (g *glassTerms) Next() (bool, error) {
	g.lock()
	defer g.unlock()
	return g.list.Next()
}

func (g *glassTerms) SkipTo(term string) (bool, error) {
	g.lock()
	defer g.unlock()
	return g.list.SkipTo(term)
}

func (g *glassTerms) CurrentTerm() string { return g.list.CurrentTerm() }

// glassValues serialises access to a glass value stream.
// glassValues 串行化对 glass 值流的访问。
type glassValues struct {
	list         *glass.ValueList
	lock, unlock func()
}

// Release is ~GlassValueList (the cursor's block buffer returns to the pool).
// Release 即 ~GlassValueList（游标的块缓冲归还到池中）。
func (v *glassValues) Release() {
	v.lock()
	defer v.unlock()
	v.list.Release()
}

func (g *glassValues) Next() error {
	g.lock()
	defer g.unlock()
	return g.list.Next()
}

func (g *glassValues) SkipTo(did uint32) error {
	g.lock()
	defer g.unlock()
	return g.list.SkipTo(did)
}

func (g *glassValues) Check(did uint32) (bool, error) {
	g.lock()
	defer g.unlock()
	return g.list.Check(did)
}

func (g *glassValues) AtEnd() bool      { return g.list.AtEnd() }
func (g *glassValues) GetDocID() uint32 { return g.list.GetDocID() }
func (g *glassValues) GetValue() string { return g.list.GetValue() }

// toMatcherQuery converts the public query tree into the matcher's Query
// (the parameters Xapian::Query::Internal's subclasses carry).
// toMatcherQuery 将公开的查询树转换为匹配器的 Query
// （Xapian::Query::Internal 各子类所携带的参数）。
func toMatcherQuery(n *queryNode) *matcher.Query {
	q := &matcher.Query{}
	switch n.op {
	case opTerm:
		// QueryTerm's wqf defaults to 1.
		// QueryTerm 的 wqf 默认为 1。
		q.Op, q.Term, q.Pos, q.Wqf = matcher.QTerm, n.term, n.pos, 1
	case OpAnd, OpOr, OpAndNot, OpXor, OpAndMaybe, OpFilter, OpSynonym, OpEliteSet:
		q.Op = map[QueryOp]matcher.QueryOpK{OpAnd: matcher.QAnd, OpOr: matcher.QOr, OpAndNot: matcher.QAndNot,
			OpXor: matcher.QXor, OpAndMaybe: matcher.QAndMaybe, OpFilter: matcher.QFilter,
			OpSynonym: matcher.QSynonym, OpEliteSet: matcher.QEliteSet}[n.op]
		if n.op == OpEliteSet {
			q.SetSize = n.distance
		}
	case OpNear, OpPhrase:
		// The parser stores the slop (window - 1); a NEAR/ADJ without a
		// window is window 10.  QueryWindowed's window is the span in
		// positions: n_subqueries + slop.
		// 解析器保存 slop（window - 1）；没有 window 的 NEAR/ADJ 的 window 为 10。
		// QueryWindowed 的 window 是位置跨度：n_subqueries + slop。
		slop := n.distance
		if slop == defaultPositionalWindow {
			slop = 9
		}
		if n.op == OpNear {
			q.Op = matcher.QNear
		} else {
			q.Op = matcher.QPhrase
		}
		q.Window = uint32(len(n.sub)) + slop
	case OpScaleWeight:
		q.Op, q.Scale = matcher.QScaleWeight, n.scale
	case OpValueRange:
		q.Op, q.Slot, q.Begin, q.End = matcher.QValueRange, uint32(n.slot), n.value, n.value2
	case OpValueGe:
		q.Op, q.Slot, q.Begin = matcher.QValueGE, uint32(n.slot), n.value
	case OpValueLe:
		q.Op, q.Slot, q.Begin = matcher.QValueLE, uint32(n.slot), n.value
	case OpWildcard:
		q.Op, q.Wqf = matcher.QWildcard, 1
		q.Pattern = n.prefix + n.term
		q.WildFlags = n.wildFlags
		q.MaxExpansion = uint32(n.limit)
		q.MaxType = matcher.WildLimitError
		if n.limit > 0 {
			q.MaxType = matcher.WildLimitMostFrequent
		}
		q.Combiner = matcher.QSynonym
	case OpEditDistance:
		q.Op, q.Wqf = matcher.QEditDistance, 1
		q.Pattern = n.prefix + n.term
		q.Threshold = float64(n.distance)
		q.MaxExpansion = 0
		q.MaxType = matcher.WildLimitError
		q.Combiner = matcher.QSynonym
	}
	for _, s := range n.sub {
		q.Sub = append(q.Sub, toMatcherQuery(s))
	}
	return q
}

// matchPorted runs the ported matcher for a local glass database.  It
// returns ok=false when the request needs a feature the port does not have
// yet (collapse key, match spies, non-default BM25 parameters, remote or
// multi-database handles), so the caller can fall back.
// matchPorted runs the ported matcher and turns a read error the port raises
// as a panic (libxapian throws Xapian::DatabaseModifiedError here) into an
// error, so a concurrent writer's commit surfaces as DatabaseModifiedError to
// the caller, which can reopen and retry.
// matchPorted 为本地 glass 数据库运行已移植的匹配器。如果请求需要移植版
// 尚不具备的功能（折叠键、匹配 spy、非默认 BM25 参数、远程或多数据库
// 句柄），则返回 ok=false，让调用方可以回退。
// matchPorted 运行已移植的匹配器，并将移植版以 panic 抛出的读错误
// （libxapian 在此抛出 Xapian::DatabaseModifiedError）转换为 error，
// 这样并发写者的提交会以 DatabaseModifiedError 呈现给调用方，调用方
// 可以重新打开并重试。
func (e *Enquire) matchPorted(first, maxItems uint, allowPruning bool) (ms *MSet, handled bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			e2, ok := r.(error)
			if !ok {
				panic(r)
			}
			ms, handled, err = nil, true, mapMatcherError(e2)
			return
		}
	}()
	ms, handled, err = e.matchPortedInner(first, maxItems, allowPruning)
	if err != nil {
		err = mapMatcherError(err)
	}
	return ms, handled, err
}

// mapMatcherError is the public error for a glass read error raised during
// the match (libxapian throws Xapian::DatabaseModifiedError here): the
// postlist guard reports read errors as raw glass errors, and
// GlassPostList::init and friends throw (panic here).
// mapMatcherError 返回匹配期间抛出的 glass 读错误对应的公开错误
// （libxapian 在此抛出 Xapian::DatabaseModifiedError）：倒排表守卫
// 将读错误报告为原始 glass 错误，而 GlassPostList::init 等函数会抛出
// 异常（这里为 panic）。
func mapMatcherError(err error) error {
	if IsTypeError(err, "DatabaseModifiedError") || errors.Is(err, glass.ErrDatabaseModified) {
		return newError("DatabaseModifiedError", "%v", err)
	}
	if errors.Is(err, glass.ErrCorrupt) || errors.Is(err, glass.ErrBadValueKey) ||
		errors.Is(err, glass.ErrBadPostlistKey) || errors.Is(err, glass.ErrPositionListCorrupt) ||
		contains(err.Error(), "corrupt") {
		return newError("DatabaseCorruptError", "%v", err)
	}
	var xe *XapianError
	if errors.As(err, &xe) {
		return xe
	}
	return newError("DatabaseError", "%v", err)
}

func (e *Enquire) matchPortedInner(first, maxItems uint, allowPruning bool) (*MSet, bool, error) {
	if !portedMatcher || e.topKPruning {
		if e.keyMaker != nil || e.matchDecider != nil {
			// The original evaluator of this package's own format has no
			// counterpart of these (they are matcher features).
			// 本包自有格式的原始求值器没有这些功能（它们是匹配器的功能）。
			return nil, true, ErrKeyMakerNeedsPortedMatcher
		}
		return nil, false, nil
	}
	var shards []matcher.ShardDB
	switch st := e.db.st.(type) {
	case *lockedGlassStorage:
		shards = []matcher.ShardDB{newGlassShard(st)}
	case *multiStorage:
		// A multi-database: every shard must be a local glass database.
		// 多数据库：每个分片都必须是本地 glass 数据库。
		for _, sh := range st.shards {
			l, ok := sh.(*lockedGlassStorage)
			if !ok {
				return nil, false, nil
			}
			shards = append(shards, newGlassShard(l))
		}
	default:
		return nil, false, nil
	}
	// Enquire::Internal::get_mset: an empty query yields an empty MSet.
	// Enquire::Internal::get_mset：空查询产生空的 MSet。
	if e.query == nil {
		return &MSet{db: e.db}, true, nil
	}
	queries := make([]*matcher.Query, len(shards))
	for i := range queries {
		queries[i] = toMatcherQuery(e.query)
		queries[i].Prepare()
	}
	qlen := uint32(queryLength(e.query))
	// Xapian::BM25Weight(k1, k2 = 0, k3 = 1, b, min_normlen); a zero Enquire
	// field means the default.
	// Xapian::BM25Weight(k1, k2 = 0, k3 = 1, b, min_normlen)；Enquire 字段
	// 为零表示使用默认值。
	k1, b, minNormlen := e.bm25K1, e.bm25B, e.bm25MinNormlen
	if k1 == 0 {
		k1 = 1.0
	}
	if b == 0 {
		b = 0.5
	}
	if minNormlen == 0 {
		minNormlen = 0.5
	}
	wt := matcher.NewBM25Weight(k1, 0.0, 1.0, b, minNormlen)

	// first = min(first, docs); maxitems = min(maxitems, docs - first);
	// checkatleast = min(checkatleast, docs); checkatleast = max(checkatleast, first + maxitems).
	// 边界计算：first = min(first, docs)；maxitems = min(maxitems, docs - first)；
	// checkatleast = min(checkatleast, docs)；checkatleast = max(checkatleast, first + maxitems)。
	var docs uint32
	for _, sh := range shards {
		docs += sh.DocCount()
	}
	f, m := uint64(first), uint64(maxItems)
	if f > uint64(docs) {
		f = uint64(docs)
	}
	if m > uint64(docs)-f {
		m = uint64(docs) - f
	}
	maxItems = uint(m)
	first = uint(f)
	checkAtLeast := uint64(e.checkAtLeast)
	if checkAtLeast > uint64(docs) {
		checkAtLeast = uint64(docs)
	}
	if checkAtLeast < f+m {
		checkAtLeast = f + m
	}
	sortBy := matcher.SortRel
	var sortKey *uint32
	sortValueReverse := false
	if e.sortByValue {
		sortBy = matcher.SortVal
		slot := uint32(e.sortSlot)
		sortKey = &slot
		sortValueReverse = e.sortReverse
	}
	if e.keyMaker != nil {
		// sort_functor set: sort_by is VAL, VAL_REL or REL_VAL.
		// 设置了 sort_functor：sort_by 为 VAL、VAL_REL 或 REL_VAL。
		switch e.keyMakerMode {
		case keyMakerVal:
			sortBy = matcher.SortVal
		case keyMakerValRel:
			sortBy = matcher.SortValRel
		case keyMakerRelVal:
			sortBy = matcher.SortRelVal
		}
		sortKey = nil
		sortValueReverse = e.sortReverse
	}
	collapseKey, collapseMax := glass.BadValueNo, uint32(0)
	if e.collapseSet {
		collapseKey, collapseMax = uint32(e.collapseKey), uint32(e.collapseMax)
	}
	var spies []matcher.Spy
	if len(e.matchSpies) != 0 {
		// SpyMaster::operator()(doc, weight): the spies receive the document
		// (its values, data and terms) at the matched docid.
		// SpyMaster::operator()(doc, weight)：spy 在匹配到的 docid 处接收
		// 文档（其值、数据和词项）。
		spies = append(spies, func(did uint32, weight float64) {
			doc, err := e.db.GetDocument(uint(did))
			if err != nil {
				return
			}
			for _, spy := range e.matchSpies {
				spy.Match(doc, weight)
			}
			doc.Close()
		})
	}
	// Enquire::Internal's match decider and key maker see the document
	// at the matched docid.
	// Enquire::Internal 的匹配判定器和键生成器在匹配到的 docid 处查看
	// 文档。
	var mdecider matcher.Decider
	var sorter func(did uint32) string
	if e.matchDecider != nil {
		mdecider = func(did uint32) bool {
			doc, err := e.db.GetDocument(uint(did))
			if err != nil {
				return false
			}
			defer doc.Close()
			return e.matchDecider.Match(doc)
		}
	}
	if e.keyMaker != nil {
		sorter = func(did uint32) string {
			doc, err := e.db.GetDocument(uint(did))
			if err != nil {
				return ""
			}
			defer doc.Close()
			return e.keyMaker.Key(doc)
		}
	}
	for _, sh := range shards {
		if g, ok := sh.(*glassShard); ok {
			// The match's postlists own leaf buffers; they are released
			// when the match ends.
			// 匹配使用的倒排表拥有叶子缓冲；它们会在匹配结束时释放。
			g.postlist.BeginMatch()
			defer g.postlist.EndMatch()
		}
	}
	res, err := matcher.GetLocalMSet(uint32(first), uint32(maxItems), wt,
		shards, queries, qlen, nil,
		uint32(checkAtLeast), collapseKey, collapseMax, e.percentCutoff, e.weightCutoff, matcher.Ascending, sortKey, sortBy, sortValueReverse, spies, mdecider, sorter, e.timeLimit)
	if err != nil {
		return nil, true, err
	}
	ms := &MSet{db: e.db,
		matchesLower: uint(res.MatchesLowerBound), matchesEstimated: uint(res.GetMatchesEstimated()),
		matchesUpper: uint(res.MatchesUpperBound), uncollapsed: uint(res.GetUncollapsedMatchesEstimated())}
	for _, r := range res.Results {
		ms.hits = append(ms.hits, Result{DocID: uint(r.GetDocID()), Weight: r.GetWeight(), Percent: r.GetPercent(), CollapseCount: uint(r.GetCollapseCount())})
	}
	return ms, true, nil
}
