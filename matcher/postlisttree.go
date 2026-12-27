// Copyright (C) 2007,2009 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/postlisttree.h (PostListTree: the
// current postlist of every shard and the cached maximum weight), the
// docid mapping of backends/multi.h (shard_docid / shard_number / unshard),
// and api/roundestimate.h (round_estimate).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

import "math"

// PostListTree is class PostListTree.
type PostListTree struct {
	pl                 PostList
	useCachedMaxWeight bool
	needDoclen         bool
	needUniqueTerms    bool
	needWdfdocmax      bool
	maxWeight          float64
	currentShard       int
	shardPls           []PostList
	maxAfter           []float64
	vsdoc              *ValueStreamDocument
	shards             []ShardDB
	vsrc               *shardValueSource
	// shardBase[i] is the first docid of shard i in the database's docid
	// space (this package's multi-database lays shards out consecutively).
	shardBase []uint32
}

// NewPostListTree is PostListTree(vsdoc, db, wtscheme).  BM25Weight needs the
// document length for get_sumpart and nothing else.
func NewPostListTree(vsdoc *ValueStreamDocument, shards []ShardDB, wtscheme Weight) *PostListTree {
	t := &PostListTree{vsdoc: vsdoc, shards: shards, needDoclen: true}
	if _, isBool := wtscheme.(BoolWeight); isBool {
		t.needDoclen = false
	}
	return t
}

// DeletePostlists is PostListTree::delete_postlists.
func (t *PostListTree) DeletePostlists() {
	// The C++ destructor chain reports the selection ratios to the
	// EstimateOps; the lists that do so implement Delete().
	for _, pl := range t.shardPls {
		if d, ok := pl.(interface{ Delete() }); ok {
			d.Delete()
		}
	}
	t.shardPls = nil
	t.maxAfter = nil
	t.currentShard = 0
}

// SetPostlists is PostListTree::set_postlists; returns the maximum possible
// weight.
func (t *PostListTree) SetPostlists(pls []PostList) float64 {
	t.shardPls = pls
	nShards := len(pls)
	for t.shardPls[t.currentShard] == nil {
		t.currentShard++
	}
	t.pl = t.shardPls[t.currentShard]
	t.maxAfter = make([]float64, nShards)
	m := 0.0
	for i := nShards - 1; i >= 0; i-- {
		t.maxAfter[i] = m
		if pls[i] != nil {
			if w := pls[i].RecalcMaxWeight(); w > m {
				m = w
			}
		}
	}
	t.maxWeight = m
	t.useCachedMaxWeight = true
	return m
}

// RecalcMaxWeight is PostListTree::recalc_maxweight.
func (t *PostListTree) RecalcMaxWeight() float64 {
	if !t.useCachedMaxWeight {
		m := t.maxAfter[t.currentShard]
		if t.maxWeight > m {
			w := t.shardPls[t.currentShard].RecalcMaxWeight()
			if w > m {
				t.maxWeight = w
			} else {
				t.maxWeight = m
			}
		}
		t.useCachedMaxWeight = true
	}
	return t.maxWeight
}

// ForceRecalc is PostListTree::force_recalc.
func (t *PostListTree) ForceRecalc() { t.useCachedMaxWeight = false }

// GetMaxWeightCachedFlagPtr is PostListTree::get_max_weight_cached_flag_ptr.
func (t *PostListTree) GetMaxWeightCachedFlagPtr() *bool { return &t.useCachedMaxWeight }

// GetDocID is PostListTree::get_docid: the shard docid in the database's
// docid space.
func (t *PostListTree) GetDocID() uint32 {
	return t.unshard(t.pl.GetDocID(), t.currentShard)
}

func (t *PostListTree) unshard(shardDid uint32, shard int) uint32 {
	if len(t.shards) == 1 {
		return shardDid
	}
	return Unshard(shardDid, uint32(shard), len(t.shards))
}

// Unshard is backends/multi.h unshard: the global docid of shardDid in shard
// shard of nShards.
func Unshard(shardDid, shard uint32, nShards int) uint32 {
	return (shardDid-1)*uint32(nShards) + shard + 1
}

// GetDoclength is PostListTree::get_doclength.
func (t *PostListTree) GetDoclength(shardDid uint32) uint32 {
	return t.shards[t.currentShard].GetDoclength(shardDid)
}

// GetWeight is PostListTree::get_weight.
func (t *PostListTree) GetWeight() float64 {
	doclen, uniqueTerms, wdfdocmax := t.GetDocStats(t.pl.GetDocID())
	return t.pl.GetWeight(doclen, uniqueTerms, wdfdocmax)
}

// Next is PostListTree::next: advance to the next matching document,
// false when the match is exhausted or provably cannot reach w_min.
func (t *PostListTree) Next(wMin float64) (bool, error) {
	if wMin > 0.0 && t.RecalcMaxWeight() < wMin {
		return false, nil
	}
	for {
		result, err := t.pl.Next(wMin)
		if err != nil {
			return false, err
		}
		if result != nil {
			t.shardPls[t.currentShard] = result
			t.pl = result
			if !t.pl.AtEnd() {
				if wMin > 0.0 {
					t.useCachedMaxWeight = false
					if t.RecalcMaxWeight() < wMin {
						return false, nil
					}
				}
				return true, nil
			}
		} else if !t.pl.AtEnd() {
			return true, nil
		}
		for {
			t.currentShard++
			if t.currentShard == len(t.shardPls) {
				return false, nil
			}
			if t.shardPls[t.currentShard] != nil {
				break
			}
		}
		t.pl = t.shardPls[t.currentShard]
		// vsdoc.new_shard(current_shard)
		if t.vsrc != nil {
			t.vsrc.current = t.currentShard
			t.vsdoc.NewShard()
		}
		t.useCachedMaxWeight = false
	}
}

// GetDocStats is PostListTree::get_doc_stats.
func (t *PostListTree) GetDocStats(shardDid uint32) (doclen, uniqueTerms, wdfdocmax uint32) {
	db := t.shards[t.currentShard]
	if t.needDoclen {
		doclen = db.GetDoclength(shardDid)
	}
	if t.needUniqueTerms {
		uniqueTerms = db.GetUniqueTerms(shardDid)
	}
	if t.needWdfdocmax {
		wdfdocmax = db.GetWdfdocmax(shardDid)
	}
	return doclen, uniqueTerms, wdfdocmax
}

// CountMatchingSubqs is PostListTree::count_matching_subqs.
func (t *PostListTree) CountMatchingSubqs() uint32 { return t.pl.CountMatchingSubqs() }

// RoundEstimate is api/roundestimate.h round_estimate.
func RoundEstimate(lb, ub, est uint32) uint32 {
	scale := ub - lb
	if est < scale {
		scale = est
	}
	if scale <= 10 {
		return est
	}
	r := uint32(math.Pow(10, float64(int(math.Log10(float64(scale))))) + 0.5)
	result := est / r * r
	if result < lb {
		result += r
	} else if result > ub-r {
		// keep result
	} else {
		d := 2 * (est - result)
		if d > r || (d == r && result-lb <= ub-r-result) {
			result += r
		}
	}
	return result
}
