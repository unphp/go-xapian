// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/eset.cc, expand/esetinternal.cc.
// expand terms (ESet)
// 移植自 xapian-core 2.2.1：api/eset.cc、expand/esetinternal.cc。
// 扩展词项（ESet）。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"errors"
	"math"
	"sort"
	"sync"
)

// Expansion flags for Enquire.GetESet (values match xapian/enquire.h).
// Enquire.GetESet 的扩展标志（取值与 xapian/enquire.h 一致）。
const (
	// ExpandIncludeQueryTerms allows query terms to appear in the ESet.  By
	// default they are excluded (appropriate when using the ESet for query
	// expansion).
	// ExpandIncludeQueryTerms 允许查询词项出现在 ESet 中。
	// 默认会排除查询词项（将 ESet 用于查询扩展时这是合适的）。
	ExpandIncludeQueryTerms = 1
	// ExpandUseExactTermFreq forces exact term frequencies.  This binding always
	// computes exact frequencies, so the flag is accepted for compatibility.
	// ExpandUseExactTermFreq 强制使用精确词频。本绑定始终计算精确词频，
	// 因此接受该标志只是为了兼容。
	ExpandUseExactTermFreq = 2
)

// RSet is a set of document ids marked as relevant, used for query expansion.
// RSet 是被标记为相关的文档 ID 集合，用于查询扩展。
type RSet struct {
	mu   sync.Mutex
	docs map[uint32]struct{}
}

// NewRSet returns an empty RSet.
// NewRSet 返回一个空的 RSet。
func NewRSet() *RSet { return &RSet{docs: make(map[uint32]struct{})} }

// AddDocument marks docID as relevant.
// AddDocument 将 docID 标记为相关。
func (r *RSet) AddDocument(docID uint) {
	if r == nil || docID == 0 {
		return
	}
	r.mu.Lock()
	if r.docs == nil {
		r.docs = make(map[uint32]struct{})
	}
	r.docs[uint32(docID)] = struct{}{}
	r.mu.Unlock()
}

// RemoveDocument removes docID from the set.
// RemoveDocument 将 docID 从集合中移除。
func (r *RSet) RemoveDocument(docID uint) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.docs, uint32(docID))
	r.mu.Unlock()
}

// Contains reports whether docID is in the set.
// Contains 报告 docID 是否在集合中。
func (r *RSet) Contains(docID uint) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	_, ok := r.docs[uint32(docID)]
	r.mu.Unlock()
	return ok
}

// Size returns the number of documents in the set.
// Size 返回集合中的文档数量。
func (r *RSet) Size() uint {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	n := len(r.docs)
	r.mu.Unlock()
	return uint(n)
}

// Documents returns the docids in the set in ascending order.
// Documents 按升序返回集合中的 docid。
func (r *RSet) Documents() []uint {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	out := make([]uint, 0, len(r.docs))
	for id := range r.docs {
		out = append(out, uint(id))
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ESetItem is one term/weight pair in an ESet.
// ESetItem 是 ESet 中的一个词项/权重对。
type ESetItem struct {
	Term   string
	Weight float64
}

// ESet is a ranked list of expansion terms, produced by Enquire.GetESet.
// ESet 是由 Enquire.GetESet 生成的扩展词项排序列表。
type ESet struct {
	items  []ESetItem
	ebound uint
	closed bool
}

// Close marks the ESet handle closed (no-op if already closed).
// Close 将 ESet 句柄标记为已关闭（已关闭时为空操作）。
func (e *ESet) Close() {
	if e != nil {
		e.closed = true
	}
}

// Len returns the number of terms in the ESet.
// Len 返回 ESet 中的词项数量。
func (e *ESet) Len() int {
	if e == nil || e.closed {
		return 0
	}
	return len(e.items)
}

// Item returns the i-th term (0-based), ordered by descending weight and then
// lexically ascending term name.
// Item 返回第 i 个词项（从 0 开始），按权重降序排列，
// 权重相同时按词项名的字典序升序排列。
func (e *ESet) Item(i int) (ESetItem, error) {
	if e == nil || e.closed {
		return ESetItem{}, ErrClosed
	}
	if i < 0 || i >= len(e.items) {
		return ESetItem{}, ErrIndexOutOfRange
	}
	return e.items[i], nil
}

// Terms returns a copy of all items in rank order.
// Terms 按排名顺序返回所有条目的副本。
func (e *ESet) Terms() []ESetItem {
	if e == nil || e.closed {
		return nil
	}
	return append([]ESetItem(nil), e.items...)
}

// EBound returns the number of terms that were considered (after filtering
// query terms) before the maxitems cut-off, matching Xapian's ESet::get_ebound.
// EBound 返回在 maxitems 截断之前（过滤查询词项之后）考虑过的
// 词项数量，与 Xapian 的 ESet::get_ebound 一致。
func (e *ESet) EBound() uint {
	if e == nil || e.closed {
		return 0
	}
	return e.ebound
}

// ESetOption configures Enquire.GetESet.
// ESetOption 用于配置 Enquire.GetESet。
type ESetOption func(*esetOptions)

type esetOptions struct {
	flags     int
	minWeight float64
}

// WithESetFlags sets the expansion flags (ExpandIncludeQueryTerms,
// ExpandUseExactTermFreq).
// WithESetFlags 设置扩展标志（ExpandIncludeQueryTerms、
// ExpandUseExactTermFreq）。
func WithESetFlags(flags int) ESetOption { return func(o *esetOptions) { o.flags = flags } }

// WithESetMinWeight sets the minimum weight (default 0); terms with weight
// <= minWeight are omitted, matching Xapian's get_eset().
// WithESetMinWeight 设置最小权重（默认 0）；权重 <= minWeight 的
// 词项会被省略，与 Xapian 的 get_eset() 一致。
func WithESetMinWeight(min float64) ESetOption {
	return func(o *esetOptions) { o.minWeight = min }
}

// SetExpansionScheme selects the ESet weighting scheme: "prob" (default),
// "trad" (deprecated alias for "prob") or "bo1".  expandK is the probabilistic
// expansion parameter k (default 1.0), mirroring Enquire::set_expansion_scheme.
// SetExpansionScheme 选择 ESet 权重方案："prob"（默认）、
// "trad"（"prob" 的已废弃别名）或 "bo1"。expandK 是概率扩展
// 参数 k（默认 1.0），对应 Enquire::set_expansion_scheme。
func (e *Enquire) SetExpansionScheme(name string, expandK ...float64) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	switch name {
	case "prob", "trad":
		e.expansionScheme = "prob"
	case "bo1":
		e.expansionScheme = "bo1"
	default:
		return newError("InvalidArgumentError",
			"Enquire::set_expansion_scheme(): eweightname must be 'bo1', 'prob' or 'trad'")
	}
	e.expandK = 1.0
	if len(expandK) > 0 && expandK[0] != 0 {
		e.expandK = expandK[0]
	}
	return nil
}

// GetESet computes query-expansion terms weighted by their occurrence in the
// documents marked relevant in rset.  maxItems is the maximum number of terms
// returned.  By default (scheme "prob", expand_k=1) this mirrors Xapian 2.2.1's
// get_eset(..., ESet::USE_EXACT_TERMFREQ not needed on single DB); with
// several shards the term frequency is estimated from the shards the RSet
// touches (ExpandWeight::collect_stats).
//
// Query terms are excluded unless ExpandIncludeQueryTerms is passed via
// WithESetFlags.  The ESet is ordered by descending weight, then lexically
// ascending term.
// GetESet 计算查询扩展词项，权重取决于它们在 rset 中被标记为相关的
// 文档里的出现情况。maxItems 是返回的最大词项数。默认情况下
// （方案 "prob"，expand_k=1）对应 Xapian 2.2.1 的
// get_eset(...)（在单库上不需要 ESet::USE_EXACT_TERMFREQ）；
// 多个分片时，词频由 RSet 涉及的各分片估计得出
// （ExpandWeight::collect_stats）。
//
// 除非通过 WithESetFlags 传入 ExpandIncludeQueryTerms，否则查询词项
// 会被排除。ESet 按权重降序排列，权重相同时按词项字典序升序排列。
type rsetTermStats struct {
	rtermfreq       int
	rcollectionFreq float64
	multiplier      float64
	// dbsize / termfreq are ExpandStats::dbsize / termfreq: summed over
	// the shards seen in the RSet, once per shard.
	// dbsize / termfreq 即 ExpandStats::dbsize / termfreq：
	// 对 RSet 涉及的每个分片各累加一次。
	dbsize   uint32
	termfreq uint32
	dbsSeen  map[int]bool
}

// accumulate is ExpandStats::accumulate (expand/expandweight.h): the RSet
// statistics of one term in one relevant document, with the owning shard's
// term frequency and document count added once per shard seen.
// accumulate 是 ExpandStats::accumulate（expand/expandweight.h）：
// 某个词项在一个相关文档中的 RSet 统计量，并把所属分片的词频
// 与文档数按分片各累加一次。
func (c *rsetTermStats) accumulate(shard int, wdf, doclen, subTf, subDbsize uint32, avlen, expandK float64) {
	if wdf == 0 {
		wdf = 1
	}
	c.rtermfreq++
	c.rcollectionFreq += float64(wdf)
	c.multiplier += (expandK + 1) * float64(wdf) / (expandK*float64(doclen)/avlen + float64(wdf))
	if !c.dbsSeen[shard] {
		c.dbsSeen[shard] = true
		c.dbsize += subDbsize
		c.termfreq += subTf
	}
}

// shardStatter is an optional storage capability of multi-databases giving
// the per-shard statistics ExpandStats::accumulate needs for a document and
// term (GlassTermList::accumulate_stats plus the shard's get_freqs).
// shardStatter 是多数据库的一种可选存储能力，提供
// ExpandStats::accumulate 所需的按分片统计（文档与词项）：
// GlassTermList::accumulate_stats 加上分片的 get_freqs。
type shardStatter interface {
	ShardStatsFor(did uint32, term string) (shard int, subTf, subDbsize uint32)
}

// shardStatsFor is the shard index and the shard's term frequency and
// document count for accumulate; a single database is one shard holding
// every document, so its collected statistics are already exact.
// shardStatsFor 返回 accumulate 所需的分片索引、该分片对词项的
// 词频与文档数；单个数据库就是包含所有文档的一个分片，
// 因此收集到的统计已经是精确的。
func shardStatsFor(st storage, did uint32, term string, dbSize float64) (int, uint32, uint32) {
	if ss, ok := st.(shardStatter); ok {
		return ss.ShardStatsFor(did, term)
	}
	ti, _ := st.TermInfo(term)
	return 0, ti.DocFreq, uint32(dbSize)
}

// collectStats is ExpandWeight::collect_stats: the term frequency over the
// shards seen in the RSet, scaled to the whole database unless every shard
// was seen or exact term frequencies were asked for.
// collectStats 是 ExpandWeight::collect_stats：对 RSet 涉及的
// 各分片统计词频，除非看到了全部分片或要求精确词频，
// 否则按整个数据库缩放。
func collectStats(c *rsetTermStats, ti termInfo, dbSize, rsize uint32, useExact bool) termInfo {
	if c.dbsize == dbSize {
		ti.DocFreq = c.termfreq
		return ti
	}
	if useExact {
		return ti
	}
	tf := uint32(float64(c.termfreq)*float64(dbSize)/float64(c.dbsize) + 0.5)
	if ub := dbSize - (rsize - uint32(c.rtermfreq)); tf > ub {
		tf = ub
	}
	ti.DocFreq = tf
	return ti
}

func (e *Enquire) GetESet(maxItems uint, rset *RSet, opts ...ESetOption) (*ESet, error) {
	if e == nil || e.closed {
		return nil, ErrClosed
	}
	if rset == nil {
		return &ESet{}, nil
	}
	var cfg esetOptions
	for _, opt := range opts {
		opt(&cfg)
	}
	st := e.db.st
	dbSize := float64(st.DocCount())
	if dbSize == 0 {
		return &ESet{}, nil
	}
	avgLen := st.AvgDocLen()
	if avgLen <= 0 {
		avgLen = 1.0
	}
	rsize := rset.Size()
	if rsize == 0 {
		return &ESet{}, nil
	}

	queryTerms := make(map[string]struct{})
	if e.query != nil {
		collectLeafTerms(e.query, queryTerms)
	}

	lenOf := func(id uint32) uint32 {
		if p, ok := st.(docLenProvider); ok {
			return p.DocLen(id)
		}
		rec, err := st.GetDoc(id)
		if err == nil && rec != nil {
			return rec.DocLen
		}
		return 0
	}

	results := make([]ESetItem, 0, 16)
	ebound := uint(0)
	usedCandidates := false

	// Preferred path: collect candidate terms from the RSet documents' own
	// term lists, as Xapian does, instead of scanning the whole term dictionary.
	// 首选路径：像 Xapian 一样从 RSet 文档自身的词表收集候选词项，
	// 而不是扫描整个词项字典。
	if provider, ok := st.(docTermsProvider); ok {
		candidates := make(map[string]*rsetTermStats)
		okAll := true
		for _, id := range rset.Documents() {
			terms, err := provider.DocTerms(uint32(id))
			if err != nil {
				if errors.Is(err, errDocTermsUnavailable) {
					okAll = false
					break
				}
				return nil, err
			}
			docLen := lenOf(uint32(id))
			for _, tp := range terms {
				if _, isQueryTerm := queryTerms[tp.Term]; isQueryTerm &&
					cfg.flags&ExpandIncludeQueryTerms == 0 {
					continue
				}
				c := candidates[tp.Term]
				if c == nil {
					c = &rsetTermStats{dbsSeen: map[int]bool{}}
					candidates[tp.Term] = c
				}
				shard, subTf, subDbsize := shardStatsFor(st, uint32(id), tp.Term, dbSize)
				c.accumulate(shard, tp.Wdf, docLen, subTf, subDbsize, avgLen, e.expandK)
			}
		}
		if okAll {
			usedCandidates = true
			for term, c := range candidates {
				ti, found := st.TermInfo(term)
				if !found {
					continue
				}
				ebound++
				ti = collectStats(c, ti, uint32(dbSize), uint32(rsize), cfg.flags&ExpandUseExactTermFreq != 0)
				wt := e.expansionWeight(c.rtermfreq, c.rcollectionFreq, c.multiplier, rsize, dbSize, ti)
				if wt <= cfg.minWeight {
					continue
				}
				results = append(results, ESetItem{Term: term, Weight: wt})
			}
		}
	}

	if !usedCandidates {
		// Fallback for storage without per-document term lists (or old database
		// generations): scan every term and intersect its postings with the RSet.
		// 对不提供按文档词表的存储（或旧版本数据库）的回退：
		// 扫描每一个词项，并将其倒排表与 RSet 求交。
		docLens := make(map[uint32]uint32)
		for _, id := range rset.Documents() {
			docLens[uint32(id)] = lenOf(uint32(id))
		}
		for _, term := range st.AllTerms() {
			if _, isQueryTerm := queryTerms[term]; isQueryTerm && cfg.flags&ExpandIncludeQueryTerms == 0 {
				continue
			}
			pl, err := st.Postings(term)
			if err != nil {
				return nil, err
			}
			if len(pl) == 0 {
				continue
			}
			ti, found := st.TermInfo(term)
			if !found {
				continue
			}
			rtermfreq := 0
			rcollectionFreq := float64(0)
			multiplier := 0.0
			for _, p := range pl {
				if !rset.Contains(uint(p.DocID)) {
					continue
				}
				rtermfreq++
				wdf := p.Wdf
				if wdf == 0 {
					wdf = 1
				}
				rcollectionFreq += float64(wdf)
				docLen := docLens[p.DocID]
				multiplier += (e.expandK + 1) * float64(wdf) /
					(e.expandK*float64(docLen)/avgLen + float64(wdf))
			}
			if rtermfreq == 0 {
				continue
			}
			ebound++
			wt := e.expansionWeight(rtermfreq, rcollectionFreq, multiplier, rsize, dbSize, ti)
			if wt <= cfg.minWeight {
				continue
			}
			results = append(results, ESetItem{Term: term, Weight: wt})
		}
	}

	// Candidates arrive in ascending term order, as libxapian's termlist
	// merge does, and are ordered by ExpandTerm::operator<: weight
	// descending, then term descending.
	// 候选词项按词项升序到达（与 libxapian 的词表合并一致），
	// 排序按 ExpandTerm::operator<：权重降序，然后词项降序。
	less := func(a, b ESetItem) bool {
		if a.Weight != b.Weight {
			return a.Weight > b.Weight
		}
		return a.Term > b.Term
	}
	if maxItems == 0 {
		// Enquire::Internal::get_eset: maxitems 0 gives an empty ESet.
		// Enquire::Internal::get_eset：maxitems 为 0 时返回空 ESet。
		results = nil
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Term < results[j].Term })
	if maxItems > 0 && uint(len(results)) > maxItems {
		// ESet::Internal::expand: keep the first max_esize terms, then a
		// bounded min-heap under `less` (Heap::make / Heap::replace), and
		// finally Heap::sort.  Reproducing the heap keeps the order of
		// equal-weight terms identical to libxapian's.
		// ESet::Internal::expand：保留前 max_esize 个词项，然后在
		// `less` 下维护一个上限最小堆（Heap::make / Heap::replace），
		// 最后 Heap::sort。复现该堆可保证权重相等的词项顺序
		// 与 libxapian 完全一致。
		items := results[:maxItems]
		greater := func(i, j int) bool { return less(items[j], items[i]) }
		for i := int(maxItems)/2 - 1; i >= 0; i-- {
			siftDownG(items, i, greater)
		}
		minWt := items[0].Weight
		for _, it := range results[maxItems:] {
			if it.Weight <= minWt {
				continue
			}
			items[0] = it
			siftDownG(items, 0, greater)
			minWt = items[0].Weight
		}
		for n := len(items); n > 1; n-- {
			items[0], items[n-1] = items[n-1], items[0]
			sub := items[:n-1]
			greater := func(i, j int) bool { return less(sub[j], sub[i]) }
			siftDownG(sub, 0, greater)
		}
		results = items
	} else {
		sort.Slice(results, func(i, j int) bool { return less(results[i], results[j]) })
	}
	return &ESet{items: results, ebound: ebound}, nil
}

// expansionWeight computes the ESet term weight using the same formulas as
// Xapian's ProbEWeight/Bo1EWeight.
// expansionWeight 使用与 Xapian 的 ProbEWeight/Bo1EWeight
// 相同的公式计算 ESet 词项权重。
func (e *Enquire) expansionWeight(rtermfreq int, rcollectionFreq, multiplier float64,
	rsize uint, dbSize float64, ti termInfo) float64 {
	if e.expansionScheme == "bo1" {
		F := float64(ti.TotalWdf)
		mean := F / dbSize
		if mean > 0 {
			return rcollectionFreq*math.Log2((1+mean)/mean) + math.Log2(1+mean)
		}
		return 0
	}
	df := float64(ti.DocFreq)
	reldocsWithout := float64(rsize) - float64(rtermfreq)
	num := (float64(rtermfreq) + 0.5) * (dbSize - df - reldocsWithout + 0.5)
	denom := (df - float64(rtermfreq) + 0.5) * (reldocsWithout + 0.5)
	if num > 0 && denom > 0 {
		return multiplier * math.Log(num/denom)
	}
	return 0
}

// collectLeafTerms gathers all opTerm leaves under a query AST node.
// collectLeafTerms 收集查询 AST 节点下的所有 opTerm 叶子。
func collectLeafTerms(n *queryNode, out map[string]struct{}) {
	if n == nil {
		return
	}
	if n.op == opTerm {
		out[n.term] = struct{}{}
		return
	}
	for _, sub := range n.sub {
		collectLeafTerms(sub, out)
	}
}
