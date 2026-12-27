// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/enquire.cc, matcher/,
// weight/weightinternal.cc, bm25weight.cc); the BM25 formulas are ported from
// weight/bm25weight.cc and weight/weightinternal.cc.  The evaluator below is
// an original set-based implementation and is NOT a port of the matcher/
// PostList tree (that port is the matcher package, used for every glass
// database).  It remains the matcher of this package's own on-disk format
// (storage.go), which has no libxapian counterpart, and is selected for
// glass databases only with XAPIAN_LEGACY_EVALUATOR=1.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"bytes"
	"errors"
	"math"
	"sort"
	"strings"
	"sync"
)

// Enquire runs queries against a database and produces ranked result sets.
type Enquire struct {
	db              *Database
	query           *queryNode
	sortByValue     bool
	sortSlot        ValueSlot
	sortReverse     bool
	expansionScheme string
	expandK         float64
	// Optional BM25 parameter override (zero values mean Xapian defaults);
	// used by the wire server for a client-supplied BM25Weight.
	bm25K1, bm25B, bm25MinNormlen float64
	matchSpies                    []MatchSpy
	matchDecider                  MatchDecider
	keyMaker                      KeyMaker
	keyMakerMode                  int
	timeLimit                     float64
	// lastPruned records the documents the pruned evaluator left unscored.
	lastPruned map[uint32]struct{}
	// topKPruning enables the exact upper-bound pruning for wide ORs.
	// Measured off by default: with fully decoded posting lists the weights
	// are cheap and the bounds (collection wdf upper bound, document length
	// lower bound) are too loose to prune much, so the heap and merge
	// overhead outweighs the savings (see TECHNICAL.md §6.5).
	topKPruning bool
	// Result shaping (Xapian::Enquire): collapsing, cutoffs, check_at_least.
	collapseSet   bool
	collapseKey   ValueSlot
	collapseMax   uint
	checkAtLeast  uint
	percentCutoff int
	weightCutoff  float64
	closed        bool
}

// SetCollapseKey keeps at most collapseMax documents per non-empty value of
// slot among the matches ("best" = highest ranked), like
// Xapian::Enquire::set_collapse_key.  collapseMax 0 disables collapsing.
// Documents with an empty value in slot are never collapsed.
func (e *Enquire) SetCollapseKey(slot ValueSlot, collapseMax uint) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	e.collapseSet = collapseMax != 0
	e.collapseKey = slot
	e.collapseMax = collapseMax
	return nil
}

// SetCutoff drops matches whose percentage score is below percentCutoff
// (relative to the top match, 100) and/or whose weight is below
// weightCutoff (Xapian::Enquire::set_cutoff); 0 disables a threshold.
func (e *Enquire) SetCutoff(percentCutoff int, weightCutoff float64) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	if percentCutoff < 0 || percentCutoff > 100 {
		return newError("InvalidArgumentError", "percent cutoff %d is out of range 0..100", percentCutoff)
	}
	if weightCutoff < 0 {
		return newError("InvalidArgumentError", "weight cutoff %v is negative", weightCutoff)
	}
	e.percentCutoff = percentCutoff
	e.weightCutoff = weightCutoff
	return nil
}

// SetTopKPruning enables or disables exact upper-bound pruning for wide
// disjunctions of plain terms (MaxScore-style; results are always identical
// to the unpruned evaluation).  It is disabled by default because it is
// slower on this engine's in-memory posting lists; see TECHNICAL.md §6.5.
func (e *Enquire) SetTopKPruning(on bool) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	e.topKPruning = on
	return nil
}

// SetCheckAtLeast asks for at least n documents to be examined before the
// match bounds are reported (Xapian::Enquire::set_check_at_least).  This
// engine always examines every match, so the bounds are exact regardless;
// with a collapse key it only affects the collapse counts' exactness, which
// are exact here too.  It is accepted for API compatibility.
func (e *Enquire) SetCheckAtLeast(n uint) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	e.checkAtLeast = n
	return nil
}

// NewEnquire creates an enquirer bound to db (writable or read-only).
func NewEnquire(db *Database) (*Enquire, error) {
	if db == nil || db.closed {
		return nil, ErrClosed
	}
	return &Enquire{db: db, expansionScheme: "prob", expandK: 1.0}, nil
}

// Close marks the enquirer handle closed (no-op if already closed).
func (e *Enquire) Close() {
	if e != nil {
		e.closed = true
	}
}

// SetQuery sets the query for subsequent GetMSet calls.
func (e *Enquire) SetQuery(q *Query) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	if q == nil || q.closed {
		return ErrClosed
	}
	e.query = q.node
	return nil
}

// SetSortByValue replaces relevance ranking with value-slot ordering.
// reverse=true gives descending order (largest serialised value first).
// Values should be SortableSerialise-encoded (see SortableSerialise).
func (e *Enquire) SetSortByValue(slot ValueSlot, reverse bool) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	e.keyMaker, e.keyMakerMode = nil, keyMakerNone // sort_functor = nullptr
	e.sortByValue = true
	e.sortSlot = slot
	e.sortReverse = reverse
	return nil
}

// Result is one ranked hit in an MSet.
type Result struct {
	DocID  uint    // document id within the database
	Weight float64 // relevance weight (higher = better match under BM25-ish weighting)
	// Percent is the weight as a percentage of the top match
	// (Xapian::MSetIterator::get_percent).
	Percent int
	// CollapseCount is the number of matches sharing this hit's collapse
	// key value that were not included in the MSet (0 without collapsing).
	CollapseCount uint
}

// ErrIndexOutOfRange is returned when accessing a result slot beyond Len().
var ErrIndexOutOfRange = errors.New("xapian: result index out of range")

// MSet is an immutable ranked set of results produced by Enquire.GetMSet.
type MSet struct {
	db               *Database
	hits             []Result
	matchesEstimated uint
	matchesLower     uint
	matchesUpper     uint
	uncollapsed      uint // matches before collapsing / cutoffs
	closed           bool
}

// GetUncollapsedMatchesEstimated returns the exact number of documents
// matching the query before any collapsing or cutoff was applied
// (Xapian::MSet::get_uncollapsed_matches_estimated).
func (m *MSet) GetUncollapsedMatchesEstimated() uint {
	if m == nil || m.closed {
		return 0
	}
	return m.uncollapsed
}

// Close marks the MSet handle closed (no-op if already closed).
func (m *MSet) Close() {
	if m != nil {
		m.closed = true
	}
}

// Len returns the number of results in the set.
func (m *MSet) Len() int {
	if m == nil || m.closed {
		return 0
	}
	return len(m.hits)
}

// GetMatchesEstimated returns the estimated total number of documents matching
// the query, which can exceed Len() (the number of items actually fetched).
func (m *MSet) GetMatchesEstimated() uint {
	if m == nil || m.closed {
		return 0
	}
	return m.matchesEstimated
}

// GetMatchesLowerBound returns a lower bound on the number of matching
// documents (Xapian::MSet::get_matches_lower_bound).
func (m *MSet) GetMatchesLowerBound() uint {
	if m == nil || m.closed {
		return 0
	}
	return m.matchesLower
}

// GetMatchesUpperBound returns an upper bound on the number of matching
// documents (Xapian::MSet::get_matches_upper_bound).
func (m *MSet) GetMatchesUpperBound() uint {
	if m == nil || m.closed {
		return 0
	}
	return m.matchesUpper
}

// Item returns the lightweight summary (id + weight) of result i.
func (m *MSet) Item(i int) (Result, error) {
	if m == nil || m.closed {
		return Result{}, ErrClosed
	}
	if i < 0 || i >= len(m.hits) {
		return Result{}, ErrIndexOutOfRange
	}
	return m.hits[i], nil
}

// Document returns a full independent copy of the document behind result i,
// including its data blob and value slots.
func (m *MSet) Document(i int) (*Document, error) {
	if m == nil || m.closed {
		return nil, ErrClosed
	}
	if i < 0 || i >= len(m.hits) {
		return nil, ErrIndexOutOfRange
	}
	rec, err := m.db.st.GetDoc(uint32(m.hits[i].DocID))
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, newError("DocNotFoundError", "Document id %d not found", m.hits[i].DocID)
	}
	return docFromRecord(rec), nil
}

// slotValues returns one value slot for every hit ("" when absent), reading
// just that slot's value stream when the storage supports it — the
// Xapian::ValueStreamDocument path the native matcher uses for sort and
// collapse keys — and falling back to whole documents otherwise.  Hits are
// visited in their given order, so docid-ordered hits reuse one decoded
// chunk for many lookups.
func (e *Enquire) slotValues(hits []Result, slot uint32) (map[uint]string, error) {
	values := make(map[uint]string, len(hits))
	if vr, ok := e.db.st.(slotValueReader); ok {
		for _, h := range hits {
			v, err := vr.ValueAt(uint32(h.DocID), slot)
			if err != nil {
				return nil, err
			}
			if v != "" {
				values[h.DocID] = v
			}
		}
		return values, nil
	}
	for _, h := range hits {
		rec, err := e.db.st.GetDoc(uint32(h.DocID))
		if err != nil {
			return nil, err
		}
		if rec != nil && rec.Values[ValueSlot(slot)] != "" {
			values[h.DocID] = rec.Values[ValueSlot(slot)]
		}
	}
	return values, nil
}

// GetMSet executes the current query and returns up to maxItems results
// starting at position first (0-based), ranked by relevance or value slot.
func (e *Enquire) GetMSet(first, maxItems uint) (*MSet, error) {
	ms, err := e.getMSet(first, maxItems, true)
	if err != nil {
		return nil, err
	}
	// A pruned document would be returned with weight 0 if it reached the
	// page (possible when the page covers all matches or ties on 0): redo
	// the query without pruning so every returned weight is exact.
	if len(e.lastPruned) > 0 {
		for i := 0; i < ms.Len(); i++ {
			it, _ := ms.Item(i)
			if _, ok := e.lastPruned[uint32(it.DocID)]; ok {
				return e.getMSet(first, maxItems, false)
			}
		}
	}
	return ms, nil
}

func (e *Enquire) getMSet(first, maxItems uint, allowPruning bool) (*MSet, error) {
	if e == nil || e.closed {
		return nil, ErrClosed
	}
	e.lastPruned = nil
	// Local glass databases use the ported matcher (T12); the original
	// evaluator below remains as the fallback and for comparison.
	if ms, ok, err := e.matchPorted(uint(first), uint(maxItems), allowPruning); ok {
		return ms, err
	}
	// A remote (Xapian wire protocol) database evaluates the query on the
	// server and returns only the requested page, as Xapian's RemoteDatabase
	// does; match spies then see the returned page.
	if rp, ok := e.db.st.(remoteMSetProvider); ok {
		if e.percentCutoff != 0 && e.sortByValue {
			return nil, newError("UnimplementedError", "Use of a percentage cutoff while sorting by value without relevance is not implemented")
		}
		opts := remoteMSetOptions{collapseKey: e.collapseKey, collapseMax: e.collapseMax,
			checkAtLeast: e.checkAtLeast, percentCutoff: e.percentCutoff, weightCutoff: e.weightCutoff}
		if !e.collapseSet {
			opts.collapseMax = 0
		}
		reply, err := rp.RemoteMSet(e.query, first, maxItems, nil, e.sortByValue, e.sortSlot, e.sortReverse, opts)
		if err != nil {
			return nil, err
		}
		ms := &MSet{db: e.db, hits: reply.hits, matchesEstimated: reply.estimated,
			matchesLower: reply.lower, matchesUpper: reply.upper, uncollapsed: reply.uncollapsed}
		for _, h := range ms.hits {
			rec, err := e.db.st.GetDoc(uint32(h.DocID))
			if err != nil {
				ms.Close()
				return nil, err
			}
			if rec == nil {
				continue
			}
			doc := docFromRecord(rec)
			for _, spy := range e.matchSpies {
				spy.Match(doc, h.Weight)
			}
		}
		return ms, nil
	}
	ev := newEvaluator(e.db.st)
	if allowPruning && e.topKPruning && len(e.matchSpies) == 0 && !e.sortByValue && !e.collapseSet && e.percentCutoff == 0 && e.weightCutoff == 0 && !disablePruning {
		// Exact top-K pruning is only sound when nothing but the top-K
		// weights are observed.
		ev.topK = int(first) + int(maxItems)
	}
	if e.bm25K1 != 0 {
		ev.bm25K1 = e.bm25K1
	}
	if e.bm25B != 0 {
		ev.bm25B = e.bm25B
	}
	if e.bm25MinNormlen != 0 {
		ev.bm25MinNormlen = e.bm25MinNormlen
	}
	scores, err := ev.eval(e.query)
	if err != nil {
		return nil, err
	}
	// Release whatever `scores` ends up being (it may be re-evaluated below);
	// binding the method value now would release a stale set twice.
	defer func() { scores.release() }()

	if e.percentCutoff != 0 && e.sortByValue {
		return nil, newError("UnimplementedError", "Use of a percentage cutoff while sorting by value without relevance is not implemented")
	}
	n := uint(len(scores.ids))
	ms := &MSet{db: e.db, matchesEstimated: n, matchesLower: n, matchesUpper: n, uncollapsed: n}
	hits := make([]Result, 0, len(scores.ids))
	for _, docID := range scores.ids {
		hits = append(hits, Result{DocID: uint(docID), Weight: scores.w[docID]})
	}
	// Cutoffs (Xapian::Enquire::set_cutoff): the percentage is relative to
	// the heaviest match, and matches strictly below a threshold are
	// dropped.  Spies only see surviving documents, as in libxapian.
	if e.percentCutoff != 0 || e.weightCutoff != 0 {
		greatest := 0.0
		for _, h := range hits {
			if h.Weight > greatest {
				greatest = h.Weight
			}
		}
		minWeight := e.weightCutoff
		if e.percentCutoff != 0 && greatest > 0 {
			// percent_threshold_factor -= DBL_EPSILON in the matcher.
			if mw := (float64(e.percentCutoff)/100.0 - 2.220446049250313e-16) * greatest; mw > minWeight {
				minWeight = mw
			}
		}
		kept := hits[:0]
		for _, h := range hits {
			if h.Weight >= minWeight {
				kept = append(kept, h)
			}
		}
		hits = kept
	}
	// Percentages are reported relative to the heaviest surviving match.
	greatest := 0.0
	for _, h := range hits {
		if h.Weight > greatest {
			greatest = h.Weight
		}
	}
	for i := range hits {
		hits[i].Percent = percentOf(hits[i].Weight, greatest)
	}
	if len(e.matchSpies) == 0 && !e.sortByValue && !e.collapseSet {
		// Top-K selection: keep only the first+maxItems best documents instead
		// of sorting every match.  Order among kept items is finalised below.
		if k := int(first) + int(maxItems); k < len(hits) {
			hits = selectTopK(hits, k, lessByRelevance)
		}
	}

	if e.sortByValue {
		values, err := e.slotValues(hits, uint32(e.sortSlot))
		if err != nil {
			return nil, err
		}
		sort.Slice(hits, func(i, j int) bool {
			cmp := bytes.Compare([]byte(values[hits[i].DocID]), []byte(values[hits[j].DocID]))
			if cmp != 0 {
				if e.sortReverse {
					return cmp > 0
				}
				return cmp < 0
			}
			return hits[i].DocID < hits[j].DocID
		})
	} else {
		sort.Slice(hits, func(i, j int) bool {
			return lessByRelevance(hits[i], hits[j])
		})
	}

	// Collapsing (Xapian::Enquire::set_collapse_key): in ranked order keep
	// at most collapseMax documents per non-empty key value; the counts
	// are exact because every match was evaluated.
	if e.collapseSet && e.collapseMax != 0 && len(hits) > 0 {
		keys, err := e.slotValues(hits, uint32(e.collapseKey))
		if err != nil {
			return nil, err
		}
		total := make(map[string]uint, len(hits))
		for _, h := range hits {
			if k := keys[h.DocID]; k != "" {
				total[k]++
			}
		}
		keptCount := make(map[string]uint, len(total))
		kept := hits[:0]
		for _, h := range hits {
			k := keys[h.DocID]
			if k == "" {
				kept = append(kept, h)
				continue
			}
			if keptCount[k] == e.collapseMax {
				continue
			}
			keptCount[k]++
			h.CollapseCount = total[k] - keptCount[k]
			kept = append(kept, h)
		}
		hits = kept
		ms.matchesEstimated, ms.matchesLower, ms.matchesUpper = uint(len(hits)), uint(len(hits)), uint(len(hits))
	}

	// Match spies see every matching document (not just the requested page),
	// in ranked order — see Xapian::MatchSpy.  Values are fetched from the
	// stored document; a spy must not mutate the document it receives.
	if len(e.matchSpies) > 0 {
		for _, h := range hits {
			rec, err := e.db.st.GetDoc(uint32(h.DocID))
			if err != nil {
				return nil, err
			}
			if rec == nil {
				continue
			}
			doc := docFromRecord(rec)
			for _, spy := range e.matchSpies {
				spy.Match(doc, h.Weight)
			}
		}
	}

	start := int(first)
	if start > len(hits) {
		start = len(hits)
	}
	end := len(hits)
	if maxItems < uint(end-start) {
		end = start + int(maxItems)
	}
	ms.hits = hits[start:end]
	e.lastPruned = ev.pruned
	return ms, nil
}

// scoreSet is a weighted document set used during query evaluation.  Members
// are addressed by docid through dense slices (w = weight, on = membership)
// and additionally listed in ids, so set operations cost O(members) with no
// hashing.  Buffers come from setPool and are recycled by release.
type scoreSet struct {
	w   []float64
	on  []bool
	ids []uint32
}

var setPool = sync.Pool{New: func() any { return new(scoreSet) }}

func newScoreSet(capacity int) *scoreSet {
	s := setPool.Get().(*scoreSet)
	if cap(s.w) < capacity {
		s.w = make([]float64, capacity)
		s.on = make([]bool, capacity)
	} else {
		s.w = s.w[:capacity]
		s.on = s.on[:capacity]
	}
	s.ids = s.ids[:0]
	return s
}

// release clears the membership marks of every member (so the buffers can be
// reused without wiping the whole docid range) and returns the set to the pool.
func (s *scoreSet) release() {
	for _, id := range s.ids {
		if int(id) < len(s.on) {
			s.on[id] = false
			s.w[id] = 0
		}
	}
	s.ids = s.ids[:0]
	setPool.Put(s)
}

func (s *scoreSet) grow(docID uint32) {
	if int(docID) < len(s.w) {
		return
	}
	n := len(s.w) * 2
	if n <= int(docID) {
		n = int(docID) + 1
	}
	w := make([]float64, n)
	on := make([]bool, n)
	copy(w, s.w)
	copy(on, s.on)
	s.w, s.on = w, on
}

// add inserts docID with weight w, or adds w if it is already a member.
func (s *scoreSet) add(docID uint32, w float64) {
	s.grow(docID)
	if !s.on[docID] {
		s.on[docID] = true
		s.ids = append(s.ids, docID)
	}
	s.w[docID] += w
}

// set inserts docID with weight w (replacing any previous weight).
func (s *scoreSet) set(docID uint32, w float64) {
	s.grow(docID)
	if !s.on[docID] {
		s.on[docID] = true
		s.ids = append(s.ids, docID)
	}
	s.w[docID] = w
}

// compact removes deleted ids from the member list.  Deleting is O(1) and only
// clears the mark, so callers that delete must compact before iterating ids.
func (s *scoreSet) compact() {
	k := 0
	for _, id := range s.ids {
		if s.on[id] {
			s.ids[k] = id
			k++
		}
	}
	s.ids = s.ids[:k]
}

func (s *scoreSet) has(docID uint32) bool {
	return int(docID) < len(s.on) && s.on[docID]
}

func (s *scoreSet) get(docID uint32) float64 {
	if int(docID) >= len(s.w) {
		return 0
	}
	return s.w[docID]
}

func (s *scoreSet) del(docID uint32) {
	if s.has(docID) {
		s.on[docID] = false
		s.w[docID] = 0
	}
}

// evaluator computes weighted document sets for a query AST.
type evaluator struct {
	st storage
	// docLens caches per-document lengths indexed by docID for the lifetime of
	// one evaluation.  It is a slice (not a map) because docids are dense.
	docLens []uint32
	// docLenTable is the storage's complete length table (docLenTableProvider).
	docLenTable []uint32
	// capacity is the docid range of the storage, used to size score sets.
	capacity int
	// BM25 parameters (Xapian defaults k1=1, k2=0, k3=1, b=0.5, min_normlen=0.5).
	bm25K1, bm25B, bm25MinNormlen float64
	// topK > 0 enables exact upper-bound pruning for disjunctions of plain
	// terms: documents that provably cannot enter the top-K are counted but
	// not scored (their weight is left 0 and they are recorded in pruned).
	topK     int
	pruned   map[uint32]struct{}
	wdfUB    uint32
	docLenLB uint32
}

// postings fetches a term's posting list, without positions when the caller
// does not need them (skipping the per-document position lookups).
func (ev *evaluator) postings(term string, needPos bool) ([]posting, error) {
	if !needPos {
		if np, ok := ev.st.(postingsNoPosProvider); ok {
			return np.PostingsNoPos(term)
		}
	}
	return ev.st.Postings(term)
}

func newEvaluator(st storage) *evaluator {
	n := int(st.NextDocID())
	if n < 16 {
		n = 16
	}
	ev := &evaluator{st: st, capacity: n, bm25K1: 1, bm25B: 0.5, bm25MinNormlen: 0.5}
	if sp, ok := st.(statsProvider); ok {
		ev.wdfUB, ev.docLenLB = sp.WdfUpperBound(), sp.DocLengthLowerBound()
	}
	return ev
}

// maxPart is BM25Weight::get_maxpart: the largest weight a posting of a
// term with the given termweight can receive, evaluated at the wdf upper
// bound and the document-length lower bound (floored by min_normlen).
func (ev *evaluator) maxPart(termWeight float64, wdfUB uint32) float64 {
	if termWeight <= 0 || wdfUB == 0 {
		return 0
	}
	if ev.wdfUB > wdfUB {
		wdfUB = ev.wdfUB
	}
	normlenLB := float64(ev.docLenLB) / ev.st.AvgDocLen()
	if normlenLB < ev.bm25MinNormlen {
		normlenLB = ev.bm25MinNormlen
	}
	denom := ev.bm25K1*(normlenLB*ev.bm25B+(1-ev.bm25B)) + float64(wdfUB)
	return termWeight * (float64(wdfUB) / denom)
}

// disablePruning turns the exact top-K pruning off (tests/benchmarks).
var disablePruning = false

// pruneStatsHook observes the pruning outcome (tests).
var pruneStatsHook func(scored, pruned int, gaveUp bool)

// orLeaves reports whether node is an OR whose operands are all plain
// terms (the shape the exact top-K pruning handles).
func orLeaves(node *queryNode) bool {
	if node.op != OpOr || len(node.sub) < 2 {
		return false
	}
	for _, s := range node.sub {
		if s.op != opTerm || s.term == "" {
			return false
		}
	}
	return true
}

// evalOrLeavesPruned evaluates an OR of plain terms with exact top-K
// pruning (MaxScore-style upper bounds).  Every matching document is
// added to the result (so the match count stays exact); documents whose
// best possible weight cannot displace the current K-th result are left
// unscored and recorded in ev.pruned for the caller to re-check.
func (ev *evaluator) evalOrLeavesPruned(node *queryNode) (*scoreSet, error) {
	k := ev.topK
	terms := node.sub
	type termList struct {
		posts   []posting
		tw      float64
		maxPart float64
	}
	lists := make([]*termList, len(terms))
	n := ev.st.DocCount()
	avgLen := ev.st.AvgDocLen()
	for i, t := range terms {
		posts, err := ev.postings(t.term, false)
		if err != nil {
			return nil, err
		}
		if len(posts) == 0 {
			lists[i] = &termList{}
			continue
		}
		var wdfMax uint32
		for _, p := range posts {
			if p.Wdf > wdfMax {
				wdfMax = p.Wdf
			}
		}
		tw := ev.termWeight(uint32(len(posts)), n)
		lists[i] = &termList{posts: posts, tw: tw, maxPart: ev.maxPart(tw, wdfMax)}
	}
	// Pruning only pays for wide disjunctions: the heap and bound checks
	// cost more than the weights they save on small unions, which the plain
	// path evaluates directly.
	total := 0
	for _, l := range lists {
		total += len(l.posts)
	}
	if total < 4096 || total < 32*k {
		return ev.evalOr(node)
	}
	// Order terms by decreasing upper bound; suffix sums give the most any
	// document can still gain from the remaining terms.
	order := make([]int, len(lists))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool { return lists[order[a]].maxPart > lists[order[b]].maxPart })
	suffix := make([]float64, len(order)+1)
	for j := len(order) - 1; j >= 0; j-- {
		suffix[j] = suffix[j+1] + lists[order[j]].maxPart
	}
	scoredCount, prunedCount, gaveUp := 0, 0, false
	// k-way merge by ascending docid over the ordered lists.  Per-term
	// contributions are computed once (contrib) and summed in the query's
	// term order, so the result is bit-for-bit identical to the unpruned
	// evaluator (floating-point addition is not associative).
	pos := make([]int, len(order))
	contrib := make([]float64, len(lists))
	res := ev.newSet()
	heap := make([]Result, 0, k)
	heapFull := false
	const eps = 1e-9
	for {
		next := uint32(0)
		for j, idx := range order {
			if pos[j] < len(lists[idx].posts) {
				d := lists[idx].posts[pos[j]].DocID
				if next == 0 || d < next {
					next = d
				}
			}
		}
		if next == 0 {
			break
		}
		accOrdered := 0.0
		scored := true
		docLen := uint32(0)
		for j, idx := range order {
			l := lists[idx]
			if pos[j] >= len(l.posts) || l.posts[pos[j]].DocID != next {
				continue
			}
			if heapFull && !gaveUp {
				// Best this document can still reach after the remaining terms.
				best := accOrdered + suffix[j]*(1+eps)
				worst := heap[0]
				if best < worst.Weight || (best == worst.Weight && next > uint32(worst.DocID)) {
					scored = false
					break
				}
			}
			if docLen == 0 {
				var err error
				if docLen, err = ev.docLen(next); err != nil {
					res.release()
					return nil, err
				}
			}
			w := bm25WeightK(l.tw, l.posts[pos[j]].Wdf, docLen, avgLen, ev.bm25K1, ev.bm25B, ev.bm25MinNormlen)
			contrib[idx] = w
			accOrdered += w
			pos[j]++
		}
		if !scored {
			// Consume the remaining memberships without scoring.
			for j, idx := range order {
				l := lists[idx]
				if pos[j] < len(l.posts) && l.posts[pos[j]].DocID == next {
					pos[j]++
				}
			}
			if ev.pruned == nil {
				ev.pruned = map[uint32]struct{}{}
			}
			ev.pruned[next] = struct{}{}
			res.set(next, 0)
			prunedCount++
			continue
		}
		scoredCount++
		// Pruning costs a bound check and a heap update per scored document
		// and only pays off when most documents are pruned; with in-memory
		// posting lists weights are cheap.  Give up (score everything from
		// here on, no heap) when the hit rate is poor.  Earlier pruning
		// decisions stay valid because the threshold only ever rises.
		if heapFull && !gaveUp && scoredCount >= 512 && prunedCount*2 < scoredCount {
			gaveUp = true
		}
		acc := 0.0
		for idx := range lists {
			if c := contrib[idx]; c != 0 {
				acc += c
				contrib[idx] = 0
			}
		}
		res.set(next, acc)
		if k > 0 && !gaveUp {
			cand := Result{DocID: uint(next), Weight: acc}
			if !heapFull {
				heap = append(heap, cand)
				if len(heap) == k {
					heapFull = true
					// Bounded max-heap on "worse" (the root is the worst kept).
					for i := k/2 - 1; i >= 0; i-- {
						siftDownWorst(heap, i)
					}
				}
			} else if lessByRelevance(cand, heap[0]) {
				heap[0] = cand
				siftDownWorst(heap, 0)
			}
		}
	}
	if pruneStatsHook != nil {
		pruneStatsHook(scoredCount, prunedCount, gaveUp)
	}
	return res, nil
}

// newSet allocates a score set sized to the storage's docid range.
func (ev *evaluator) newSet() *scoreSet { return newScoreSet(ev.capacity) }

// lessByRelevance orders by descending weight, then ascending docid — Xapian's
// default (ASCENDING) relevance ordering.
// percentOf converts a weight to Xapian's percentage score
// (MSet::Internal::convert_to_percent).
func percentOf(weight, greatest float64) int {
	if greatest <= 0 {
		return 100
	}
	if weight <= 0 {
		return 0
	}
	p := int(weight*(100.0/greatest) + 100.0*2.220446049250313e-16)
	if p <= 0 {
		return 1
	}
	if p > 100 {
		return 100
	}
	return p
}

func lessByRelevance(a, b Result) bool {
	if a.Weight != b.Weight {
		return a.Weight > b.Weight
	}
	return a.DocID < b.DocID
}

// selectTopK keeps the k best elements under less using a bounded max-heap in
// O(n log k).  The returned slice is unordered; callers sort the much smaller
// result.  The input slice is reused, so no extra allocation is needed.
func selectTopK(hits []Result, k int, less func(a, b Result) bool) []Result {
	if k <= 0 || len(hits) <= k {
		return hits
	}
	h := hits[:k]
	// "greater" means worse (the heap root is the worst kept element).
	greater := func(i, j int) bool { return less(h[j], h[i]) }
	for i := k/2 - 1; i >= 0; i-- {
		siftDown(h, i, greater)
	}
	for i := k; i < len(hits); i++ {
		if less(hits[i], h[0]) {
			h[0] = hits[i]
			siftDown(h, 0, greater)
		}
	}
	return h
}

func siftDown(h []Result, i int, greater func(i, j int) bool) {
	siftDownG(h, i, greater)
}

// siftDownWorst is an allocation-free variant of siftDown for relevance heaps whose root is
// the worst kept result (no closure, so no allocation per update).
func siftDownWorst(h []Result, i int) {
	n := len(h)
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && lessByRelevance(h[m], h[l]) {
			m = l
		}
		if r < n && lessByRelevance(h[m], h[r]) {
			m = r
		}
		if m == i {
			return
		}
		h[i], h[m] = h[m], h[i]
		i = m
	}
}

// siftDownG is the binary-heap sift used by Xapian's Heap:: helpers
// (common/heap.h): the left child is preferred when both compare equal.
func siftDownG[T any](h []T, i int, greater func(i, j int) bool) {
	n := len(h)
	for {
		l, r, m := 2*i+1, 2*i+2, i
		if l < n && greater(l, m) {
			m = l
		}
		if r < n && greater(r, m) {
			m = r
		}
		if m == i {
			return
		}
		h[i], h[m] = h[m], h[i]
		i = m
	}
}

// docLen returns a document's length, caching it for the lifetime of one query
// evaluation so several query terms hitting the same documents do not repeat
// storage reads.
func (ev *evaluator) docLen(docID uint32) (uint32, error) {
	if t := ev.docLenTable; t != nil {
		if int(docID) < len(t) {
			return t[docID], nil
		}
		return 0, nil
	}
	if tp, ok := ev.st.(docLenTableProvider); ok {
		// One locked call per query instead of one per posting.
		if t := tp.DocLenTable(); t != nil {
			ev.docLenTable = t
			return ev.docLen(docID)
		}
	}
	if p, ok := ev.st.(docLenProvider); ok {
		// Fast path: the provider answers from a compact table without I/O.
		return p.DocLen(docID), nil
	}
	if int(docID) < len(ev.docLens) && ev.docLens[docID] != 0 {
		return ev.docLens[docID], nil
	}
	rec, err := ev.st.GetDoc(docID)
	if err != nil {
		return 0, err
	}
	var l uint32
	if rec != nil {
		l = rec.DocLen
	}
	if need := int(docID) + 1; need > len(ev.docLens) {
		size := need
		if n := ev.capacity; n > size {
			size = n
		}
		grown := make([]uint32, size)
		copy(grown, ev.docLens)
		ev.docLens = grown
	}
	ev.docLens[docID] = l
	return l, nil
}

// bm25TermWeight returns the query-independent part of Xapian's default
// BM25Weight (k1=1, k2=0, k3=1, b=0.5): (k3+1)*wqf/(k3+wqf) * (k1+1) * log(tw)
// with wqf=1.  It depends only on the term's document frequency and the
// collection size, so it is computed once per term rather than per posting.
func bm25TermWeight(df, n uint32) float64 { return bm25TermWeightK(df, n, 1) }

// bm25TermWeightK is bm25TermWeight with an explicit k1 ((k1+1) factor).
func bm25TermWeightK(df, n uint32, k1 float64) float64 {
	if n == 0 || df == 0 {
		return 0
	}
	tw := (float64(n) - float64(df) + 0.5) / (float64(df) + 0.5)
	if tw < 2 {
		tw = tw*0.5 + 1
	}
	return math.Log(tw) * (k1 + 1)
}

// termWeight returns the query-independent BM25 weight of a term with the
// evaluator's parameters.
func (ev *evaluator) termWeight(df, n uint32) float64 {
	return bm25TermWeightK(df, n, ev.bm25K1)
}

// bm25WeightFromTerm applies the document-dependent part of BM25 for a given
// precomputed term weight (default parameters).
func bm25WeightFromTerm(termWeight float64, wdf, docLen uint32, avgLen float64) float64 {
	return bm25WeightK(termWeight, wdf, docLen, avgLen, 1, 0.5, 0.5)
}

// bm25WeightK is bm25WeightFromTerm with explicit k1, b and min_normlen.
func bm25WeightK(termWeight float64, wdf, docLen uint32, avgLen, k1, b, minNormlen float64) float64 {
	if termWeight == 0 {
		return 0
	}
	lenFactor := 0.0
	if avgLen > 0 {
		lenFactor = 1 / avgLen
	}
	normLen := math.Max(float64(docLen)*lenFactor, minNormlen)
	denom := k1*(normLen*b+(1-b)) + float64(wdf)
	// BM25Weight::get_sumpart returns the plain value (0 for wdf 0).
	return termWeight * (float64(wdf) / denom)
}

// bm25Weight implements Xapian's default BM25Weight (k1=1, k2=0, k3=1,
// b=0.5, min_normlen=0.5) — see xapian-core/weight/bm25weight.cc.
func bm25Weight(df, n uint32, wdf, docLen uint32, avgLen float64) float64 {
	return bm25WeightFromTerm(bm25TermWeight(df, n), wdf, docLen, avgLen)
}

// termScoresFrom scores an already-fetched postings list with BM25.
func (ev *evaluator) termScoresFrom(posts []posting) (*scoreSet, error) {
	res := ev.newSet()
	if len(posts) == 0 {
		return res, nil
	}
	n := ev.st.DocCount()
	avgLen := ev.st.AvgDocLen()
	termWeight := ev.termWeight(uint32(len(posts)), n)
	for i := range posts {
		p := &posts[i]
		docLen, err := ev.docLen(p.DocID)
		if err != nil {
			res.release()
			return nil, err
		}
		res.set(p.DocID, bm25WeightK(termWeight, p.Wdf, docLen, avgLen, ev.bm25K1, ev.bm25B, ev.bm25MinNormlen))
	}
	return res, nil
}

func (ev *evaluator) termScores(term string) (*scoreSet, error) {
	posts, err := ev.postings(term, false)
	if err != nil {
		return nil, err
	}
	return ev.termScoresFrom(posts)
}

// allDocs returns every live document with weight 0.
func (ev *evaluator) allDocs() (*scoreSet, error) {
	res := ev.newSet()
	next := ev.st.NextDocID()
	for id := uint32(1); id < next; id++ {
		rec, err := ev.st.GetDoc(id)
		if err != nil {
			res.release()
			return nil, err
		}
		if rec != nil {
			res.set(id, 0)
		}
	}
	return res, nil
}

// eval evaluates node into a freshly allocated score set owned by the caller.
func (ev *evaluator) eval(node *queryNode) (*scoreSet, error) {
	if node == nil {
		return ev.newSet(), nil
	}
	switch node.op {
	case opTerm:
		if node.term == "" {
			// Xapian::Query::MatchAll is the empty term: every document, weight 0.
			return ev.allDocs()
		}
		return ev.termScores(node.term)
	case opMatchAll:
		return ev.allDocs()
	case OpSynonym:
		return ev.evalSynonym(node)
	case OpOr, OpEliteSet:
		if node.op == OpOr && ev.topK > 0 && orLeaves(node) {
			return ev.evalOrLeavesPruned(node)
		}
		return ev.evalOr(node)
	case OpAnd:
		return ev.evalAnd(node)
	case OpAndNot:
		return ev.evalAndNot(node)
	case OpFilter:
		return ev.evalFilter(node)
	case OpAndMaybe:
		return ev.evalAndMaybe(node)
	case OpXor:
		return ev.evalXor(node)
	case OpScaleWeight:
		res, err := ev.eval(node.sub[0])
		if err != nil {
			return nil, err
		}
		for _, id := range res.ids {
			res.w[id] *= node.scale
		}
		return res, nil
	case OpPhrase, OpNear:
		return ev.evalPositional(node)
	case OpWildcard:
		return ev.evalWildcard(node)
	case OpEditDistance:
		return ev.evalFuzzy(node)
	case OpValueRange, OpValueGe, OpValueLe:
		return ev.evalValue(node)
	default:
		return nil, newError("UnsupportedOperationError", "query operator %d is not supported", node.op)
	}
}

// evalAll evaluates every subquery, releasing all but the first result and
// returning it (or an empty set when there are no subqueries).
func (ev *evaluator) evalFirst(subs []*queryNode) (*scoreSet, []*queryNode, error) {
	if len(subs) == 0 {
		return ev.newSet(), nil, nil
	}
	res, err := ev.eval(subs[0])
	return res, subs[1:], err
}

func (ev *evaluator) evalOr(node *queryNode) (*scoreSet, error) {
	res, rest, err := ev.evalFirst(node.sub)
	if err != nil {
		return nil, err
	}
	for _, sub := range rest {
		s, err := ev.eval(sub)
		if err != nil {
			res.release()
			return nil, err
		}
		for _, id := range s.ids {
			res.add(id, s.w[id])
		}
		s.release()
	}
	return res, nil
}

// intersect keeps the members of a that are also in b, adding b's weights when
// addWeights is set.  a is modified in place.
func intersect(a, b *scoreSet, addWeights bool) {
	k := 0
	for _, id := range a.ids {
		if b.has(id) {
			if addWeights {
				a.w[id] += b.get(id)
			}
			a.ids[k] = id
			k++
		} else {
			a.on[id] = false
			a.w[id] = 0
		}
	}
	a.ids = a.ids[:k]
}

// leafTerms reports whether all operands are plain terms.
func leafTerms(subs []*queryNode) bool {
	for _, s := range subs {
		if s.op != opTerm || s.term == "" {
			return false
		}
	}
	return len(subs) >= 2
}

// evalAndLeaves intersects postings of plain terms, driven by the shortest
// list; the other lists are only binary-searched for the driving docids.
// lazyAndIterators enables the iterator path of evalAndLeaves.  Measured
// off: with posting lists already decoded in memory (glass read-only
// handles cache them) the binary-search path is faster than stepping a
// lazy cursor chunk by chunk (0.34 ms vs 0.42 ms for "rare AND common" over
// 60k glass documents; 0.07 ms vs 0.34 ms for the own format).  Only the
// writable glass handle, which has no cached lists, gained (3.0 -> 1.6 ms).
var lazyAndIterators = false

// evalAndLeaves evaluates AND over plain terms: the shortest posting list
// drives and the other terms are advanced with SkipTo (block-level skips in
// glass; binary search on materialised lists otherwise), so only the driving
// list is ever fully decoded.
func (ev *evaluator) evalAndLeaves(node *queryNode) (*scoreSet, error) {
	// Iterators hold the storage's (non-reentrant) read lock, so every
	// storage call must happen before they are open: statistics here, and
	// document lengths only through a lock-free table.  Storages without
	// such a table use the materialised lists below.
	if _, ok := ev.st.(docLenTableProvider); ok && ev.docLenTable == nil {
		ev.docLenTable = ev.st.(docLenTableProvider).DocLenTable()
	}
	_, lockFreeDocLen := ev.st.(docLenProvider)
	if ev.docLenTable != nil {
		lockFreeDocLen = true
	}
	n := ev.st.DocCount()
	avgLen := ev.st.AvgDocLen()
	var iters []postingIter
	if lockFreeDocLen && lazyAndIterators {
		iters, _ = ev.iterators(node)
	}
	if iters != nil {
		defer func() {
			for _, it := range iters {
				if it != nil {
					it.Close()
				}
			}
		}()
		drive := 0
		for i, it := range iters {
			if it.Len() < iters[drive].Len() {
				drive = i
			}
		}
		if iters[drive].Len() == 0 {
			return ev.newSet(), nil
		}
		tws := make([]float64, len(iters))
		for i, it := range iters {
			tws[i] = ev.termWeight(uint32(it.Len()), n)
		}
		res := ev.newSet()
		for {
			p, ok, err := iters[drive].Next()
			if err != nil {
				res.release()
				return nil, err
			}
			if !ok {
				return res, nil
			}
			w := 0.0
			for i, it := range iters {
				q := p
				if i != drive {
					q, ok, err = it.SkipTo(p.DocID)
					if err != nil {
						res.release()
						return nil, err
					}
					if !ok || q.DocID != p.DocID {
						ok = false
						break
					}
				}
				docLen, err := ev.docLen(p.DocID)
				if err != nil {
					res.release()
					return nil, err
				}
				w += bm25WeightK(tws[i], q.Wdf, docLen, avgLen, ev.bm25K1, ev.bm25B, ev.bm25MinNormlen)
			}
			if ok {
				res.set(p.DocID, w)
			}
		}
	}
	type termList struct {
		posts []posting
		tw    float64
	}
	lists := make([]*termList, len(node.sub))
	for i, t := range node.sub {
		posts, err := ev.postings(t.term, false)
		if err != nil {
			return nil, err
		}
		if len(posts) == 0 {
			return ev.newSet(), nil
		}
		lists[i] = &termList{posts: posts, tw: ev.termWeight(uint32(len(posts)), n)}
	}
	drive := 0
	for i, l := range lists {
		if len(l.posts) < len(lists[drive].posts) {
			drive = i
		}
	}
	res := ev.newSet()
	for _, p := range lists[drive].posts {
		id := p.DocID
		w := 0.0
		ok := true
		for i, l := range lists {
			var q posting
			if i == drive {
				q = p
			} else {
				q, ok = findPosting(l.posts, id)
				if !ok {
					break
				}
			}
			docLen, err := ev.docLen(id)
			if err != nil {
				res.release()
				return nil, err
			}
			w += bm25WeightK(l.tw, q.Wdf, docLen, avgLen, ev.bm25K1, ev.bm25B, ev.bm25MinNormlen)
		}
		if ok {
			res.set(id, w)
		}
	}
	return res, nil
}

// iterators opens lazy posting iterators for an AND of plain terms when the
// storage supports it for every term; otherwise it returns ok == false (and
// has closed anything it opened).
func (ev *evaluator) iterators(node *queryNode) ([]postingIter, bool) {
	if len(node.sub) < 2 {
		return nil, false
	}
	ip, ok := ev.st.(postingsIteratorProvider)
	if !ok {
		return nil, false
	}
	terms := make([]string, len(node.sub))
	for i, t := range node.sub {
		if t.term == "" {
			return nil, false
		}
		terms[i] = t.term
	}
	iters, err := ip.PostingsIterators(terms, false)
	if err != nil || iters == nil {
		return nil, false
	}
	return iters, true
}

// findPosting binary-searches a docid-sorted list.
func findPosting(posts []posting, id uint32) (posting, bool) {
	lo, hi := 0, len(posts)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if posts[m].DocID < id {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo < len(posts) && posts[lo].DocID == id {
		return posts[lo], true
	}
	return posting{}, false
}

func (ev *evaluator) evalAnd(node *queryNode) (*scoreSet, error) {
	if leafTerms(node.sub) {
		return ev.evalAndLeaves(node)
	}
	res, rest, err := ev.evalFirst(node.sub)
	if err != nil {
		return nil, err
	}
	for _, sub := range rest {
		if len(res.ids) == 0 {
			break
		}
		s, err := ev.eval(sub)
		if err != nil {
			res.release()
			return nil, err
		}
		intersect(res, s, true)
		s.release()
	}
	return res, nil
}

func (ev *evaluator) evalAndNot(node *queryNode) (*scoreSet, error) {
	if len(node.sub) == 0 {
		return ev.newSet(), nil
	}
	var res *scoreSet
	var err error
	if len(node.sub) == 1 {
		res, err = ev.allDocs()
	} else {
		res, err = ev.eval(node.sub[0])
	}
	if err != nil {
		return nil, err
	}
	rest := node.sub[1:]
	if len(node.sub) == 1 {
		rest = node.sub // unary: exclude the single subquery from all documents
	}
	for _, sub := range rest {
		s, err := ev.eval(sub)
		if err != nil {
			res.release()
			return nil, err
		}
		for _, id := range s.ids {
			res.del(id)
		}
		s.release()
	}
	res.compact()
	return res, nil
}

func (ev *evaluator) evalFilter(node *queryNode) (*scoreSet, error) {
	if len(node.sub) < 2 {
		return ev.newSet(), nil
	}
	left, err := ev.eval(node.sub[0])
	if err != nil {
		return nil, err
	}
	right, err := ev.eval(node.sub[1])
	if err != nil {
		left.release()
		return nil, err
	}
	intersect(left, right, false)
	right.release()
	return left, nil
}

func (ev *evaluator) evalAndMaybe(node *queryNode) (*scoreSet, error) {
	if len(node.sub) == 0 {
		return ev.newSet(), nil
	}
	left, err := ev.eval(node.sub[0])
	if err != nil {
		return nil, err
	}
	if len(node.sub) > 1 {
		right, err := ev.eval(node.sub[1])
		if err != nil {
			left.release()
			return nil, err
		}
		for _, id := range right.ids {
			if left.on[id] {
				left.w[id] += right.w[id]
			}
		}
		right.release()
	}
	return left, nil
}

func (ev *evaluator) evalXor(node *queryNode) (*scoreSet, error) {
	if len(node.sub) != 2 {
		return ev.newSet(), nil
	}
	left, err := ev.eval(node.sub[0])
	if err != nil {
		return nil, err
	}
	right, err := ev.eval(node.sub[1])
	if err != nil {
		left.release()
		return nil, err
	}
	for _, id := range right.ids {
		if left.on[id] {
			left.del(id)
		} else {
			left.set(id, right.w[id])
		}
	}
	right.release()
	left.compact()
	return left, nil
}

// flattenSynonymTerms collects the term leaves under an OP_SYNONYM subtree.
// It reports false if the subtree contains an operator whose weight cannot be
// expressed as a single combined-term weight (in which case the caller falls
// back to OR-style weighting).
func flattenSynonymTerms(n *queryNode, out map[string]struct{}) bool {
	if n == nil {
		return true
	}
	switch n.op {
	case opTerm:
		out[n.term] = struct{}{}
		return true
	case OpOr, OpSynonym, OpEliteSet:
		for _, sub := range n.sub {
			if !flattenSynonymTerms(sub, out) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// evalSynonym approximates Xapian's OP_SYNONYM weighting: documents matching
// any synonym are scored once using BM25 statistics combined across the
// synonym terms (termfreq and wdf are combined, as if the synonym group were a
// single term).  For synonym groups containing arbitrary subqueries the
// evaluator falls back to OR-style summed weights.
func (ev *evaluator) evalSynonym(node *queryNode) (*scoreSet, error) {
	terms := make(map[string]struct{})
	if flattenSynonymTerms(node, terms) && len(terms) > 0 {
		return ev.combinedTermScores(terms)
	}
	// General fallback: behave like OP_OR.
	return ev.evalOr(&queryNode{op: OpOr, sub: node.sub})
}

// combinedTermScores scores a set of alternative terms (synonyms, wildcard
// expansions or fuzzy matches) the way Xapian's OP_SYNONYM does: termfreqs are
// combined with the independence estimate, per-document wdfs are summed (and
// clamped to the document length), and the group is weighted as one BM25 term.
func (ev *evaluator) combinedTermScores(terms map[string]struct{}) (*scoreSet, error) {
	res := ev.newSet()
	n := ev.st.DocCount()
	if n == 0 || len(terms) == 0 {
		return res, nil
	}
	avgLen := ev.st.AvgDocLen()
	var pEst float64
	for term := range terms {
		pl, err := ev.postings(term, false)
		if err != nil {
			res.release()
			return nil, err
		}
		pi := float64(len(pl)) / float64(n)
		pEst = pEst + pi - pEst*pi
		for i := range pl {
			res.add(pl[i].DocID, float64(pl[i].Wdf)) // accumulate wdf for now
		}
	}
	df := uint32(pEst*float64(n) + 0.5)
	if df == 0 || df > n {
		df = n
	}
	termWeight := bm25TermWeight(df, n)
	for _, id := range res.ids {
		wdf := res.w[id]
		docLen, err := ev.docLen(id)
		if err != nil {
			res.release()
			return nil, err
		}
		if wdf > float64(docLen) {
			wdf = float64(docLen)
		}
		res.w[id] = bm25WeightFromTerm(termWeight, uint32(wdf), docLen, avgLen)
	}
	return res, nil
}

// evalPositional evaluates OP_PHRASE (in-order positions within a window) and
// OP_NEAR (any order, distinct positions within a window).  Matching documents
// get the sum of the member terms' BM25 weights, as in Xapian.
func (ev *evaluator) evalPositional(node *queryNode) (*scoreSet, error) {
	res := ev.newSet()
	if len(node.sub) == 0 {
		return res, nil
	}
	slop := uint32(node.distance)
	if node.distance == defaultPositionalWindow {
		slop = 9
	}
	window := uint64(len(node.sub)) + uint64(slop)
	// Read and score each term's postings once, then intersect the document
	// sets; only surviving candidates need their positions looked up.
	postLists := make([][]posting, len(node.sub))
	scores := make([]*scoreSet, len(node.sub))
	for i, sub := range node.sub {
		// A positional operand is normally a leaf term; a term with several
		// field prefixes becomes an OR of leaves, and any of them may satisfy
		// the position (OP_OR is supported below OP_NEAR/OP_PHRASE).
		var posts []posting
		for _, leaf := range positionalLeaves(sub) {
			lp, err := ev.st.Postings(leaf.term)
			if err != nil {
				return nil, err
			}
			posts = append(posts, lp...)
		}
		postLists[i] = mergePostings(posts)
		s, err := ev.termScoresFrom(posts)
		if err != nil {
			return nil, err
		}
		scores[i] = s
	}
	defer func() {
		for _, s := range scores {
			s.release()
		}
	}()
	// candidates = scores[0] ∩ scores[1] ∩ ...
	candidates := scores[0]
	for i := 1; i < len(scores); i++ {
		if len(candidates.ids) == 0 {
			return res, nil
		}
		intersect(candidates, scores[i], false)
	}
	var posBuf [][]uint32
	for _, id := range candidates.ids {
		posBuf = posBuf[:0]
		for i := range postLists {
			posBuf = append(posBuf, postingPositions(postLists[i], id))
		}
		if len(node.sub) == 1 || positionalMatchLists(posBuf, node.op == OpPhrase, window) {
			var w float64
			for i := range scores {
				w += scores[i].get(id)
			}
			res.set(id, w)
		}
	}
	return res, nil
}

// positionalLeaves flattens a positional operand into its leaf terms.
func positionalLeaves(n *queryNode) []*queryNode {
	if n.op == OpOr {
		var out []*queryNode
		for _, s := range n.sub {
			out = append(out, positionalLeaves(s)...)
		}
		return out
	}
	return []*queryNode{n}
}

// mergePostings combines several docid-sorted posting lists into one, adding
// wdfs and concatenating positions of the same document.
func mergePostings(lists []posting) []posting {
	if len(lists) < 2 {
		return lists
	}
	sort.Slice(lists, func(i, j int) bool { return lists[i].DocID < lists[j].DocID })
	out := lists[:1]
	for _, p := range lists[1:] {
		last := &out[len(out)-1]
		if last.DocID == p.DocID {
			last.Wdf += p.Wdf
			last.Pos = append(last.Pos, p.Pos...)
		} else {
			out = append(out, p)
		}
	}
	for i := range out {
		if !sort.SliceIsSorted(out[i].Pos, func(a, b int) bool { return out[i].Pos[a] < out[i].Pos[b] }) {
			sort.Slice(out[i].Pos, func(a, b int) bool { return out[i].Pos[a] < out[i].Pos[b] })
		}
	}
	return out
}

// positionalMatchLists checks the per-term position lists of one document.
func positionalMatchLists(posLists [][]uint32, phrase bool, window uint64) bool {
	if phrase {
		return phraseWindowMatch(posLists, window)
	}
	return nearWindowMatch(posLists, window)
}

// postingPositions returns a document's positions (ascending) from its
// docid-sorted postings list, or nil if the document is not in the list.
func postingPositions(posts []posting, id uint32) []uint32 {
	lo, hi := 0, len(posts)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if posts[m].DocID < id {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo >= len(posts) || posts[lo].DocID != id {
		return nil
	}
	pos := posts[lo].Pos
	if sort.SliceIsSorted(pos, func(i, j int) bool { return pos[i] < pos[j] }) {
		return pos
	}
	sorted := append([]uint32(nil), pos...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted
}

// phraseWindowMatch checks for positions p0 < p1 < ... < p(n-1) with
// p(n-1)-p0 < window.  Terms must be in subquery order.
func phraseWindowMatch(lists [][]uint32, window uint64) bool {
	if len(lists) == 0 || window == 0 {
		return false
	}
	for _, p0 := range lists[0] {
		pos := p0
		ok := true
		for i := 1; i < len(lists); i++ {
			list := lists[i]
			j := sort.Search(len(list), func(k int) bool { return list[k] > pos })
			if j == len(list) {
				ok = false
				break
			}
			pos = list[j]
		}
		if ok && uint64(pos)-uint64(p0) < window {
			return true
		}
	}
	return false
}

// nearWindowMatch checks for one position per term, all distinct and within a
// window of size window (max-min < window), in any order.  Xapian requires
// distinct positions (two terms at the same position do not match OP_NEAR), so
// this performs a tiny bipartite assignment over the positions available in
// each candidate window.
func nearWindowMatch(lists [][]uint32, window uint64) bool {
	if len(lists) < 2 || window < uint64(len(lists)) {
		return false
	}
	starts := make([]uint32, 0)
	seen := make(map[uint32]struct{})
	for _, l := range lists {
		if len(l) == 0 {
			return false
		}
		for _, p := range l {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				starts = append(starts, p)
			}
		}
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i] < starts[j] })

	for _, s := range starts {
		if assignDistinctPositions(lists, s, window) {
			return true
		}
	}
	return false
}

func assignDistinctPositions(lists [][]uint32, start uint32, window uint64) bool {
	limit := uint64(start) + window
	cands := make([][]uint32, len(lists))
	for i, l := range lists {
		lo := sort.Search(len(l), func(j int) bool { return uint64(l[j]) >= uint64(start) })
		hi := sort.Search(len(l), func(j int) bool { return uint64(l[j]) >= limit })
		if lo == hi {
			return false
		}
		cands[i] = l[lo:hi]
	}
	order := make([]int, len(lists))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool { return len(cands[order[i]]) < len(cands[order[j]]) })
	used := make(map[uint32]bool, len(lists))
	var rec func(k int) bool
	rec = func(k int) bool {
		if k == len(order) {
			return true
		}
		for _, p := range cands[order[k]] {
			if used[p] {
				continue
			}
			used[p] = true
			if rec(k + 1) {
				return true
			}
			delete(used, p)
		}
		return false
	}
	return rec(0)
}

// expandTerms scans the term dictionary for every term under prefix that
// passes test, applying libxapian's expansion rules: with an empty prefix
// the expansion skips terms starting with an uppercase ASCII letter (they
// are prefixed terms such as Zstems; Context::expand_wildcard), and a
// positive limit keeps only the limit most frequent terms
// (WILDCARD_LIMIT_MOST_FREQUENT).
// fixedPrefix returns the literal head of a wildcard pattern: everything
// before the first wildcard character (Xapian::QueryWildcard's fixed prefix).
func fixedPrefix(pattern string) string {
	for i, r := range pattern {
		if r == '*' || r == '?' {
			return pattern[:i]
		}
	}
	return pattern
}

// expandTerms enumerates the candidate terms of an expanded query: every term
// starting with prefix+head, in storage order.  test receives the candidate
// relative to prefix (the field prefix), so head may be re-matched by the
// pattern's glob.  head is "" when the pattern has no literal head (fuzzy
// queries, leading wildcards).
func (ev *evaluator) expandTerms(prefix, head string, limit int, test func(term string) bool) map[string]struct{} {
	terms := make(map[string]struct{})
	// A non-empty literal prefix narrows the scan to that key range when the
	// storage can seek (glass: Cursor.FindGE on the first-chunk key); every
	// term of the range is then returned already prefixed.  pack_string_
	// preserving_sort is order preserving, so a term prefix corresponds to a
	// contiguous key range and the first key outside it ends the enumeration.
	var candidates []string
	prefixed := false
	if start := prefix + head; start != "" {
		if tp, ok := ev.st.(termsPrefixProvider); ok {
			// An empty result is a real answer (no term has the prefix);
			// only a storage without the capability falls back to AllTerms.
			candidates = tp.TermsWithPrefix(start)
			prefixed = true
		}
	}
	if !prefixed {
		// AllTerms materialises the whole dictionary once per handle; only
		// pay for it when the scan really covers every term.
		candidates = ev.st.AllTerms()
	}
	// A leading wildcard (no fixed prefix at all) must not expand into
	// uppercase-prefixed terms (Xapian::Context::expand_wildcard).
	skipUcase := prefix+head == ""
	skipping := false
	for _, term := range candidates {
		if !prefixed && skipping {
			if term[0] <= 'Z' {
				continue
			}
			skipping = false
		} else if !prefixed && skipUcase && term[0] >= 'A' {
			skipUcase = false
			if term[0] <= 'Z' {
				skipping = true
				continue
			}
		}
		if prefix != "" {
			if !prefixed && !strings.HasPrefix(term, prefix) {
				continue
			}
			term = term[len(prefix):]
		}
		if !test(term) {
			continue
		}
		terms[prefix+term] = struct{}{}
	}
	if limit > 0 && len(terms) > limit {
		type tf struct {
			term string
			df   uint32
		}
		all := make([]tf, 0, len(terms))
		for t := range terms {
			info, ok := ev.st.TermInfo(t)
			all = append(all, tf{t, info.DocFreq})
			if !ok {
				all[len(all)-1].df = 0
			}
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].df != all[j].df {
				return all[i].df > all[j].df
			}
			return all[i].term < all[j].term
		})
		terms = make(map[string]struct{}, limit)
		for _, e := range all[:limit] {
			terms[e.term] = struct{}{}
		}
	}
	return terms
}

func (ev *evaluator) evalWildcard(node *queryNode) (*scoreSet, error) {
	terms := ev.expandTerms(node.prefix, fixedPrefix(node.term), node.limit, func(term string) bool {
		return globMatch(node.term, term)
	})
	return ev.combinedTermScores(terms)
}

func (ev *evaluator) evalFuzzy(node *queryNode) (*scoreSet, error) {
	maxDist := int(node.distance)
	queryRunes := []rune(node.term)
	terms := ev.expandTerms(node.prefix, "", node.limit, func(term string) bool {
		return editDistance(queryRunes, []rune(term), maxDist) <= maxDist
	})
	return ev.combinedTermScores(terms)
}

func (ev *evaluator) evalValue(node *queryNode) (*scoreSet, error) {
	res := ev.newSet()
	next := ev.st.NextDocID()
	for id := uint32(1); id < next; id++ {
		rec, err := ev.st.GetDoc(id)
		if err != nil {
			res.release()
			return nil, err
		}
		if rec == nil {
			continue
		}
		v := rec.Values[node.slot]
		match := false
		switch node.op {
		case OpValueGe:
			match = v >= node.value
		case OpValueLe:
			match = v <= node.value
		case OpValueRange:
			lo, hi := node.value, node.value2
			if hi == "" && strings.Contains(lo, "..") {
				lo, hi, _ = strings.Cut(lo, "..")
			}
			match = v >= lo && v <= hi
		}
		if match {
			res.set(id, 0)
		}
	}
	return res, nil
}

// globMatch matches a Xapian wildcard pattern where '*' matches any sequence
// of runes and '?' matches exactly one rune.
func globMatch(pattern, s string) bool {
	pr := []rune(pattern)
	sr := []rune(s)
	pi, si := 0, 0
	star, match := -1, 0
	for si < len(sr) {
		switch {
		case pi < len(pr) && (pr[pi] == '?' || pr[pi] == sr[si]):
			pi++
			si++
		case pi < len(pr) && pr[pi] == '*':
			star = pi
			match = si
			pi++
		case star != -1:
			pi = star + 1
			match++
			si = match
		default:
			return false
		}
	}
	for pi < len(pr) && pr[pi] == '*' {
		pi++
	}
	return pi == len(pr)
}

func levenshtein(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}
