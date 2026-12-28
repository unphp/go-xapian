// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: weight/weightinternal.{h,cc} (TermFreqs,
// Weight::Internal statistics), weight/weight.cc (Weight::init_), weight/
// bm25weight.cc (BM25Weight), weight/boolweight.cc (BoolWeight).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：weight/weightinternal.{h,cc}（TermFreqs、
// Weight::Internal 统计信息）、weight/weight.cc（Weight::init_）、
// weight/bm25weight.cc（BM25Weight）、weight/boolweight.cc（BoolWeight）。

// Package matcher is a port of libxapian's matcher/ directory: the PostList
// tree, the query optimiser, the local sub-match, the matcher loop and the
// in-progress MSet, together with the weighting schemes they call.
// Package matcher 是 libxapian matcher/ 目录的移植：PostList 树、查询
// 优化器、本地子匹配、匹配循环以及进行中的 MSet，还有它们调用的权重
// 方案。
package matcher

import "math"

// TermFreqs are the statistics gathered for one query term
// (Xapian::Internal::TermFreqs).
// TermFreqs 是为一个查询词收集的统计信息（Xapian::Internal::TermFreqs）。
type TermFreqs struct {
	TermFreq    uint32
	RelTermFreq uint32
	CollFreq    uint32
	MaxPart     float64
}

// Add is TermFreqs::operator+=.
// Add 即 TermFreqs::operator+=。
func (t *TermFreqs) Add(other TermFreqs) {
	t.TermFreq += other.TermFreq
	t.RelTermFreq += other.RelTermFreq
	t.CollFreq += other.CollFreq
}

// MulFactor is TermFreqs::operator*=(double factor).
// MulFactor 即 TermFreqs::operator*=(double factor)。
func (t *TermFreqs) MulFactor(factor float64) {
	t.TermFreq = uint32(float64(t.TermFreq)*factor + 0.5)
	t.RelTermFreq = uint32(float64(t.RelTermFreq)*factor + 0.5)
	t.CollFreq = uint32(float64(t.CollFreq)*factor + 0.5)
}

// Div is TermFreqs::operator/=(unsigned x).
// Div 即 TermFreqs::operator/=(unsigned x)。
func (t *TermFreqs) Div(x uint32) {
	t.TermFreq /= x
	t.RelTermFreq /= x
	t.CollFreq /= x
}

// WeightStats are the statistics a Weight is initialised with
// (Xapian::Weight::Internal).
// WeightStats 是初始化 Weight 时使用的统计信息
// （Xapian::Weight::Internal）。
type WeightStats struct {
	TotalLength           uint64
	CollectionSize        uint32
	RSetSize              uint32
	DBDocLengthLowerBound uint32
	DBDocLengthUpperBound uint32
	DBUniqueTermsLower    uint32
	DBUniqueTermsUpper    uint32
	// HaveMaxPart is set once every shard's term weights are known.
	// 每个分片的词权重都已知后才会设置 HaveMaxPart。
	HaveMaxPart bool
	// QueryTerms lists the query's unique terms, in order, for
	// accumulate_stats (Xapian::Query::get_unique_terms_begin).
	// QueryTerms 按顺序列出查询的去重词，供 accumulate_stats 使用
	// （Xapian::Query::get_unique_terms_begin）。
	QueryTerms []string
	TermFreqs  map[string]TermFreqs
}

// NewWeightStats returns empty statistics with the term map allocated.
// NewWeightStats 返回空的统计信息，并已分配词映射。
func NewWeightStats() *WeightStats {
	return &WeightStats{TermFreqs: map[string]TermFreqs{}}
}

// Add is Weight::Internal::operator+=.
// Add 即 Weight::Internal::operator+=。
func (s *WeightStats) Add(inc *WeightStats) {
	s.TotalLength += inc.TotalLength
	s.CollectionSize += inc.CollectionSize
	s.RSetSize += inc.RSetSize
	s.DBDocLengthLowerBound = minNonZero(s.DBDocLengthLowerBound, inc.DBDocLengthLowerBound)
	s.DBDocLengthUpperBound = maxU32(s.DBDocLengthUpperBound, inc.DBDocLengthUpperBound)
	s.DBUniqueTermsLower = minNonZero(s.DBUniqueTermsLower, inc.DBUniqueTermsLower)
	s.DBUniqueTermsUpper = maxU32(s.DBUniqueTermsUpper, inc.DBUniqueTermsUpper)
	for term, tf := range inc.TermFreqs {
		cur := s.TermFreqs[term]
		cur.Add(tf)
		s.TermFreqs[term] = cur
	}
}

// Merge is Weight::Internal::merge: keep the largest max_part per term.
// Merge 即 Weight::Internal::merge：为每个词保留最大的 max_part。
func (s *WeightStats) Merge(o *WeightStats) {
	if !o.HaveMaxPart {
		return
	}
	for term, tf := range o.TermFreqs {
		cur := s.TermFreqs[term]
		if tf.MaxPart > cur.MaxPart {
			cur.MaxPart = tf.MaxPart
		}
		s.TermFreqs[term] = cur
	}
}

// GetStats is Weight::Internal::get_stats.  We pass an empty term when
// calculating the extra weight.
// GetStats 即 Weight::Internal::get_stats。计算额外权重时传入空词。
func (s *WeightStats) GetStats(term string) (termfreq, reltermfreq, collfreq uint32, ok bool) {
	if term == "" {
		return s.CollectionSize, s.RSetSize, s.CollectionSize, true
	}
	tf, ok := s.TermFreqs[term]
	if !ok {
		return 0, 0, 0, false
	}
	return tf.TermFreq, tf.RelTermFreq, tf.CollFreq, true
}

// GetTermweight is Weight::Internal::get_termweight: the largest max_part
// seen for a term across shards.
// GetTermweight 即 Weight::Internal::get_termweight：跨分片为某个词
// 见过的最大 max_part。
func (s *WeightStats) GetTermweight(term string) (float64, bool) {
	tf, ok := s.TermFreqs[term]
	return tf.MaxPart, ok
}

// AverageLength is Weight::Internal::get_average_length.
// AverageLength 即 Weight::Internal::get_average_length。
func (s *WeightStats) AverageLength() float64 {
	return float64(s.TotalLength) / float64(s.CollectionSize)
}

func minNonZero(a, b uint32) uint32 {
	if a == 0 {
		return b
	}
	if b == 0 || a < b {
		return a
	}
	return b
}

func maxU32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

// ShardStats supplies the per-shard document statistics a Weight asks for
// (Xapian::Database::Internal's get_doclength_* / get_unique_terms_*
// bounds), passed to Init instead of the shard object.
// ShardStats 提供 Weight 所请求的每个分片的文档统计信息
// （Xapian::Database::Internal 的 get_doclength_* / get_unique_terms_*
// 上下界），传给 Init 而不是分片对象。
type ShardStats struct {
	DocLengthLowerBound   uint32
	DocLengthUpperBound   uint32
	UniqueTermsLowerBound uint32
	UniqueTermsUpperBound uint32
}

// weightInit holds the fields Weight::init_ fills (weight.cc) plus the
// scheme's init(factor) result.
// weightInit 保存 Weight::init_ 填充的字段（weight.cc）以及该方案的
// init(factor) 结果。
type weightInit struct {
	stats *WeightStats
	shard ShardStats
	wdfUB uint32 // from the leaf postlist (stat WDF_MAX)（中文：来自叶子倒排表（统计项 WDF_MAX））

	collectionSize uint32
	rsetSize       uint32
	averageLength  float64
	docLenLB       uint32
	docLenUB       uint32
	uniqLB         uint32
	uniqUB         uint32
	totalLength    uint64
	dbDocLenLB     uint32
	dbDocLenUB     uint32
	dbUniqLB       uint32
	dbUniqUB       uint32
	collectionFreq uint32
	wdfUpperBound  uint32
	termFreq       uint32
	relTermFreq    uint32
	queryLength    uint32
	wqf            uint32
}

// prepareTerm is the Weight::init_ overload for a query term: it fills the
// getters the scheme's init(factor) reads.
// prepareTerm 是面向查询词的 Weight::init_ 重载：它填充该方案的
// init(factor) 所读取的取值方法。
func (w *weightBase) prepareTerm(stats *WeightStats, queryLength uint32, term string, wqf uint32, wdfUB uint32) {
	w.stats, w.shard = stats, ShardStats{}
	w.wdfUB = wdfUB
	w.collectionSize = stats.CollectionSize
	w.rsetSize = stats.RSetSize
	w.averageLength = stats.AverageLength()
	w.totalLength = stats.TotalLength
	w.dbDocLenLB = stats.DBDocLengthLowerBound
	w.dbDocLenUB = stats.DBDocLengthUpperBound
	w.dbUniqLB = stats.DBUniqueTermsLower
	w.dbUniqUB = stats.DBUniqueTermsUpper
	w.wdfUpperBound = w.wdfUB
	w.collectionFreq, w.termFreq, w.relTermFreq = 0, 0, 0
	w.termFreq, w.relTermFreq, w.collectionFreq, _ = stats.GetStats(term)
	w.queryLength = queryLength
	w.wqf = wqf
}

// prepareExtra is the Weight::init_ overload for the extra weight (term "").
// prepareExtra 是面向额外权重（词 ""）的 Weight::init_ 重载。
func (w *weightBase) prepareExtra(stats *WeightStats, queryLength uint32, shard ShardStats) {
	w.stats, w.shard = stats, shard
	w.collectionSize = stats.CollectionSize
	w.rsetSize = stats.RSetSize
	w.averageLength = stats.AverageLength()
	w.docLenLB = shard.DocLengthLowerBound
	w.docLenUB = shard.DocLengthUpperBound
	w.uniqLB = shard.UniqueTermsLowerBound
	w.uniqUB = shard.UniqueTermsUpperBound
	w.totalLength = stats.TotalLength
	w.dbDocLenLB = stats.DBDocLengthLowerBound
	w.dbDocLenUB = stats.DBDocLengthUpperBound
	w.dbUniqLB = stats.DBUniqueTermsLower
	w.dbUniqUB = stats.DBUniqueTermsUpper
	w.collectionFreq, w.termFreq, w.relTermFreq = 0, 0, 0
	w.queryLength = queryLength
	w.wqf = 1
	w.termFreq, w.relTermFreq, w.collectionFreq, _ = stats.GetStats("")
}

// preparer is implemented by weightBase; the matcher uses it to run
// Weight::init_ before the scheme's own init(factor).
// preparer 由 weightBase 实现；匹配器用它在该方案自身的 init(factor)
// 之前运行 Weight::init_。
type preparer interface {
	prepareTerm(stats *WeightStats, queryLength uint32, term string, wqf, wdfUB uint32)
	prepareExtra(stats *WeightStats, queryLength uint32, shard ShardStats)
}

// InitWeightTerm runs Weight::init_(stats, query_length, term, wqf, factor,
// shard, postlist) then init(factor) on a clone of scheme.
// InitWeightTerm 在 scheme 的副本上运行 Weight::init_(stats, query_length,
// term, wqf, factor, shard, postlist)，然后运行 init(factor)。
func InitWeightTerm(scheme Weight, stats *WeightStats, queryLength uint32, term string, wqf, wdfUB uint32, factor float64) Weight {
	w := scheme.Clone()
	w.(preparer).prepareTerm(stats, queryLength, term, wqf, wdfUB)
	w.Init(factor)
	return w
}

// InitWeightExtra runs Weight::init_(stats, query_length, shard) then
// init(0.0) on a clone of scheme: the extra weight of a document.
// InitWeightExtra 在 scheme 的副本上运行 Weight::init_(stats, query_length,
// shard)，然后运行 init(0.0)：即文档的额外权重。
func InitWeightExtra(scheme Weight, stats *WeightStats, queryLength uint32, shard ShardStats) Weight {
	w := scheme.Clone()
	w.(preparer).prepareExtra(stats, queryLength, shard)
	w.Init(0.0)
	return w
}

// Weight is Xapian::Weight as the matcher uses it.
// Weight 就是匹配器所使用的 Xapian::Weight。
type Weight interface {
	// InitInitialise weights for a query term.  (BM25Weight::init.)
	// InitInitialise 为查询词计算权重。（BM25Weight::init。）
	Init(factor float64)
	// GetSumpart is Weight::get_sumpart(wdf, len, unique_terms, wdfdocmax).
	// GetSumpart 即 Weight::get_sumpart(wdf, len, unique_terms, wdfdocmax)。
	GetSumpart(wdf, docLen, uniqueTerms, wdfDocMax uint32) float64
	// GetMaxpart is Weight::get_maxpart.
	// GetMaxpart 即 Weight::get_maxpart。
	GetMaxpart() float64
	// GetSumextra is Weight::get_sumextra.
	// GetSumextra 即 Weight::get_sumextra。
	GetSumextra(docLen, uniqueTerms, wdfDocMax uint32) float64
	// GetMaxextra is Weight::get_maxextra.
	// GetMaxextra 即 Weight::get_maxextra。
	GetMaxextra() float64
	// Name is Weight::name.
	// Name 即 Weight::name。
	Name() string
	// Clone returns a fresh, uninitialised copy (Weight::clone).
	// Clone 返回一个全新的、未初始化的副本（Weight::clone）。
	Clone() Weight
}

// weightBase provides the Weight::init_ getters.
// weightBase 提供 Weight::init_ 的取值方法。
type weightBase struct{ weightInit }

// CollectionSize is Weight::get_collection_size.
// CollectionSize 即 Weight::get_collection_size。
func (w *weightBase) CollectionSize() uint32 { return w.collectionSize }

// RSetSize is Weight::get_rset_size.
// RSetSize 即 Weight::get_rset_size。
func (w *weightBase) RSetSize() uint32 { return w.rsetSize }

// AverageLength is Weight::get_average_length.
// AverageLength 即 Weight::get_average_length。
func (w *weightBase) AverageLength() float64 { return w.averageLength }

// TermFreq is Weight::get_termfreq.
// TermFreq 即 Weight::get_termfreq。
func (w *weightBase) TermFreq() uint32 { return w.termFreq }

// RelTermFreq is Weight::get_reltermfreq.
// RelTermFreq 即 Weight::get_reltermfreq。
func (w *weightBase) RelTermFreq() uint32 { return w.relTermFreq }

// QueryLength is Weight::get_query_length.
// QueryLength 即 Weight::get_query_length。
func (w *weightBase) QueryLength() uint32 { return w.queryLength }

// Wqf is Weight::get_wqf.
// Wqf 即 Weight::get_wqf。
func (w *weightBase) Wqf() uint32 { return w.wqf }

// DocLengthLowerBound is Weight::get_doclength_lower_bound.
// DocLengthLowerBound 即 Weight::get_doclength_lower_bound。
func (w *weightBase) DocLengthLowerBound() uint32 { return w.docLenLB }

// WdfUpperBound is Weight::get_wdf_upper_bound.
// WdfUpperBound 即 Weight::get_wdf_upper_bound。
func (w *weightBase) WdfUpperBound() uint32 { return w.wdfUpperBound }

// BM25Weight is Xapian::BM25Weight (weight/bm25weight.cc).
// BM25Weight 即 Xapian::BM25Weight（weight/bm25weight.cc）。
type BM25Weight struct {
	weightBase
	paramK1, paramK2, paramK3, paramB, paramMinNormlen float64
	termweight, lenFactor                              float64
}

// NewBM25Weight is Xapian::BM25Weight(k1, k2, k3, b, min_normlen).
// NewBM25Weight 即 Xapian::BM25Weight(k1, k2, k3, b, min_normlen)。
func NewBM25Weight(k1, k2, k3, b, minNormlen float64) *BM25Weight {
	return &BM25Weight{paramK1: k1, paramK2: k2, paramK3: k3, paramB: b, paramMinNormlen: minNormlen}
}

// DefaultBM25Weight returns Xapian::BM25Weight()'s default parameters.
// DefaultBM25Weight 返回 Xapian::BM25Weight() 的默认参数。
func DefaultBM25Weight() *BM25Weight {
	return NewBM25Weight(1.0, 0.0, 1.0, 0.5, 0.5)
}

// Clone is BM25Weight::clone.
// Clone 即 BM25Weight::clone。
func (w *BM25Weight) Clone() Weight {
	return NewBM25Weight(w.paramK1, w.paramK2, w.paramK3, w.paramB, w.paramMinNormlen)
}

// Init is BM25Weight::init.
// Init 即 BM25Weight::init。
func (w *BM25Weight) Init(factor float64) {
	tf := w.TermFreq()
	var tw float64
	if w.RSetSize() != 0 {
		reltermfreq := w.RelTermFreq()
		reldocsNotIndexed := w.RSetSize() - reltermfreq
		q := w.CollectionSize() - reldocsNotIndexed
		nonreldocsIndexed := tf - reltermfreq
		numerator := (float64(reltermfreq) + 0.5) * (float64(q) - float64(tf) + 0.5)
		denom := (float64(reldocsNotIndexed) + 0.5) * (float64(nonreldocsIndexed) + 0.5)
		tw = numerator / denom
	} else {
		tw = (float64(w.CollectionSize()) - float64(tf) + 0.5) / (float64(tf) + 0.5)
	}
	if tw < 2 {
		tw = tw*0.5 + 1
	}
	w.termweight = math.Log(tw) * factor
	if w.paramK3 != 0 {
		wqf := float64(w.Wqf())
		w.termweight *= (w.paramK3 + 1) * wqf / (w.paramK3 + wqf)
	}
	w.termweight *= w.paramK1 + 1
	if w.paramK2 == 0 && (w.paramB == 0 || w.paramK1 == 0) {
		w.lenFactor = 0
	} else {
		w.lenFactor = w.AverageLength()
		if w.lenFactor != 0 {
			w.lenFactor = 1 / w.lenFactor
		}
	}
}

// Name is BM25Weight::name.
// Name 即 BM25Weight::name。
func (w *BM25Weight) Name() string { return "bm25" }

// GetSumpart is BM25Weight::get_sumpart.
// GetSumpart 即 BM25Weight::get_sumpart。
func (w *BM25Weight) GetSumpart(wdf, docLen, uniqueTerms, wdfDocMax uint32) float64 {
	normlen := math.Max(float64(docLen)*w.lenFactor, w.paramMinNormlen)
	wdfDouble := float64(wdf)
	denom := w.paramK1*(normlen*w.paramB+(1-w.paramB)) + wdfDouble
	return w.termweight * (wdfDouble / denom)
}

// GetMaxpart is BM25Weight::get_maxpart.
// GetMaxpart 即 BM25Weight::get_maxpart。
func (w *BM25Weight) GetMaxpart() float64 {
	denom := w.paramK1
	wdfMax := w.WdfUpperBound()
	if w.paramK1 != 0.0 {
		if w.paramB != 0.0 {
			normlenLB := math.Max(math.Max(float64(wdfMax), float64(w.DocLengthLowerBound()))*w.lenFactor, w.paramMinNormlen)
			denom *= normlenLB*w.paramB + (1 - w.paramB)
		}
	}
	denom += float64(wdfMax)
	return w.termweight * (float64(wdfMax) / denom)
}

// GetSumextra is BM25Weight::get_sumextra.
// GetSumextra 即 BM25Weight::get_sumextra。
func (w *BM25Weight) GetSumextra(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	num := 2.0 * w.paramK2 * float64(w.QueryLength())
	return num / (1.0 + math.Max(float64(docLen)*w.lenFactor, w.paramMinNormlen))
}

// GetMaxextra is BM25Weight:: GetMaxextra.
// GetMaxextra 即 BM25Weight::GetMaxextra。
func (w *BM25Weight) GetMaxextra() float64 {
	if w.paramK2 == 0.0 {
		return 0.0
	}
	num := 2.0 * w.paramK2 * float64(w.QueryLength())
	return num / (1.0 + math.Max(float64(w.DocLengthLowerBound())*w.lenFactor, w.paramMinNormlen))
}

// BoolWeight is Xapian::BoolWeight (weight/boolweight.cc): every weight 0.
// BoolWeight 即 Xapian::BoolWeight（weight/boolweight.cc）：所有权重都为 0。
type BoolWeight struct{}

// GetSumpart is BoolWeight::get_sumpart.
// GetSumpart 即 BoolWeight::get_sumpart。
func (BoolWeight) GetSumpart(wdf, docLen, uniqueTerms, wdfDocMax uint32) float64 {
	return 0
}

// GetMaxpart is BoolWeight::get_sumpart.
// GetMaxpart 即 BoolWeight::get_sumpart。
func (BoolWeight) GetMaxpart() float64 { return 0 }
func (BoolWeight) GetSumextra(docLen, uniqueTerms, wdfDocMax uint32) float64 {
	return 0
}
func (BoolWeight) GetMaxextra() float64 { return 0 }
func (BoolWeight) Init(float64)         {}
func (BoolWeight) Name() string         { return "bool" }
func (b BoolWeight) Clone() Weight      { return BoolWeight{} }
