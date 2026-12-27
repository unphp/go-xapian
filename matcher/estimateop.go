// Copyright (C) 2022,2026 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/estimateop.h, matcher/estimateop.cc
// (struct Estimates, class EstimateOp: how the lower bound, estimate and
// upper bound of a match are computed from the query tree and reported back
// by the postlists as they run).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

// Estimates are the bounds of one operator's result (struct Estimates).
type Estimates struct {
	Min, Est, Max uint32
	First, Last   uint32
}

// EstimateOpType is EstimateOp::op_type.
type EstimateOpType int

// EstimateOp::op_type values.
const (
	EstKnown EstimateOpType = iota
	EstDecider
	EstNear
	EstPhrase
	EstExactPhrase
	EstPostingSource
	EstAnd
	EstAndNot
	EstOr
	EstXor
)

// EstimateOp is class EstimateOp: one node of the estimate tree.
type EstimateOp struct {
	typ          EstimateOpType
	estimates    Estimates
	subEstimates []*EstimateOp
}

// NewEstimateOpRange is EstimateOp(tf, first, last).
func NewEstimateOpRange(tf, first, last uint32) *EstimateOp {
	return &EstimateOp{typ: EstKnown, estimates: Estimates{tf, tf, tf, first, last}}
}

// NewEstimateOpPostingSource is EstimateOp() (type POSTING_SOURCE).
func NewEstimateOpPostingSource() *EstimateOp {
	return &EstimateOp{typ: EstPostingSource, estimates: Estimates{First: 1, Last: ^uint32(0)}}
}

// NewEstimateOp is EstimateOp(tf) / EstimateOp(Estimates).
func NewEstimateOp(est Estimates) *EstimateOp {
	return &EstimateOp{typ: EstKnown, estimates: est}
}

// NewEstimateOpN is EstimateOp(type, first, last, sub_estimates).
func NewEstimateOpN(typ EstimateOpType, first, last uint32, subs []*EstimateOp) *EstimateOp {
	return &EstimateOp{typ: typ, subEstimates: subs, estimates: Estimates{First: first, Last: last}}
}

// NewEstimateOp2 is EstimateOp(type, first, last, est1, est2).
func NewEstimateOp2(typ EstimateOpType, first, last uint32, est1, est2 *EstimateOp) *EstimateOp {
	return NewEstimateOpN(typ, first, last, []*EstimateOp{est1, est2})
}

// NewEstimateOp1 is EstimateOp(type, sub_estimate): a selection operator.
func NewEstimateOp1(typ EstimateOpType, sub *EstimateOp) *EstimateOp {
	// EstimateOp(op_type, EstimateOp*): estimates(0, 0, 0) with the default
	// first/last docids.
	return &EstimateOp{typ: typ, subEstimates: []*EstimateOp{sub}, estimates: Estimates{First: 1, Last: ^uint32(0)}}
}

// ReportFirst is EstimateOp::report_first.
func (e *EstimateOp) ReportFirst(first uint32) { e.estimates.First = first }

// ReportRatio is EstimateOp::report_ratio for a selection operator.
func (e *EstimateOp) ReportRatio(accepted, rejected uint32) {
	e.estimates.Min = accepted
	e.estimates.Max = rejected
}

// ReportRangeRatio is EstimateOp::report_range_ratio for a value range
// over a slot whose statistics are known.
func (e *EstimateOp) ReportRangeRatio(accepted, rejected uint32) {
	if e.estimates.Min == e.estimates.Max {
		return
	}
	e.estimates.Min = accepted
	est := float64(e.estimates.Max - accepted - rejected)
	est = est / float64(e.estimates.Max) * float64(e.estimates.Est)
	e.estimates.Est = accepted + uint32(est+0.5)
	e.estimates.Max -= rejected
}

// ReportTermfreqs is EstimateOp::report_termfreqs for a PostingSource.
func (e *EstimateOp) ReportTermfreqs(min, est, max uint32) {
	e.estimates.Min = min
	e.estimates.Est = est
	e.estimates.Max = max
	e.estimates.First = 1
	e.estimates.Last = ^uint32(0)
}

// subOverflows computes a - b, reporting an underflow.
func subOverflows(a, b uint32, out *uint32) bool {
	if b > a {
		return true
	}
	*out = a - b
	return false
}

// addOverflows computes a + b, reporting an overflow (out is left alone).
func addOverflows(a, b uint32, out *uint32) bool {
	s := uint64(a) + uint64(b)
	if s > uint64(^uint32(0)) {
		return true
	}
	*out = uint32(s)
	return false
}

func clampU32(v, lo, hi uint32) uint32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// Resolve is EstimateOp::resolve.
func (e *EstimateOp) Resolve(dbSize, dbFirst, dbLast uint32) Estimates {
	if dbFirst > e.estimates.First {
		e.estimates.First = dbFirst
	}
	if dbLast < e.estimates.Last {
		e.estimates.Last = dbLast
	}
	maxRange := e.estimates.Last - e.estimates.First + 1
	var result Estimates
	switch e.typ {
	case EstKnown, EstPostingSource:
		result = e.estimates

	case EstAnd:
		result.Min = maxRange
		result.Max = maxRange
		est := float64(maxRange)
		for _, sub := range e.subEstimates {
			r := sub.Resolve(dbSize, dbFirst, dbLast)
			rangeI := r.Last - r.First + 1
			var minOverlap uint32
			if !subOverflows(r.Min, rangeI-maxRange, &minOverlap) {
				if !addOverflows(result.Min, minOverlap, &result.Min) && result.Min <= maxRange {
					result.Min = 0
				} else {
					result.Min -= maxRange
				}
			} else {
				result.Min = 0
			}
			if r.Max < result.Max {
				result.Max = r.Max
			}
			if rangeI > 0 {
				est = est * float64(r.Est) / float64(rangeI)
			}
		}
		result.Est = uint32(est + 0.5)
		result.Est = clampU32(result.Est, result.Min, result.Max)

	case EstAndNot:
		result = e.subEstimates[0].Resolve(dbSize, dbFirst, dbLast)
		r := e.subEstimates[1].Resolve(dbSize, dbFirst, dbLast)
		// overlap = min(result.last, r.last) - max(result.first, r.first) + 1
		overlapLast := result.Last
		if r.Last < overlapLast {
			overlapLast = r.Last
		}
		overlapFirst := result.First
		if r.First > overlapFirst {
			overlapFirst = r.First
		}
		overlap := overlapLast - overlapFirst + 1
		maxActualOverlap := overlap
		if r.Max < maxActualOverlap {
			maxActualOverlap = r.Max
		}
		if subOverflows(result.Min, maxActualOverlap, &result.Min) {
			result.Min = 0
		}
		rangeL := result.Last - result.First + 1
		rangeR := r.Last - r.First + 1
		if m := rangeL - overlap + rangeR - r.Min; m < result.Max {
			result.Max = m
		}
		est := float64(result.Est) * (1.0 - float64(overlap)*float64(r.Est)/(float64(rangeL)*float64(rangeR)))
		result.Est = uint32(est + 0.5)

	case EstOr:
		result = e.subEstimates[0].Resolve(dbSize, dbFirst, dbLast)
		scale := 1.0
		if maxRange != 0 {
			scale = 1.0 / float64(maxRange)
		}
		pEst := float64(result.Est) * scale
		for _, sub := range e.subEstimates[1:] {
			r := sub.Resolve(dbSize, dbFirst, dbLast)
			if r.Min > result.Min {
				result.Min = r.Min
			}
			if maxRange-result.Max <= r.Max {
				result.Max = maxRange
			} else {
				result.Max += r.Max
			}
			pI := float64(r.Est) * scale
			pEst += pI - pEst*pI
		}
		result.Est = uint32(pEst*float64(maxRange) + 0.5)

	case EstXor:
		scale := 1.0
		if maxRange != 0 {
			scale = 1.0 / float64(maxRange)
		}
		allExact := true
		invert := false
		maxOverflow := 0
		var maxSum uint32
		pEst := 0.0
		j := 0
		minAndMax := make([]Estimates, len(e.subEstimates))
		for _, sub := range e.subEstimates {
			minAndMax[j] = sub.Resolve(dbSize, dbFirst, dbLast)
			r := minAndMax[j]
			if r.Min == dbSize {
				invert = !invert
			} else {
				maxI := r.Max
				if addOverflows(maxSum, maxI, &maxSum) {
					maxOverflow++
				}
				allExact = allExact && maxI == r.Min
				pI := float64(r.Est) * scale
				pEst += pI - 2.0*pEst*pI
				j++
			}
		}
		if maxOverflow > 0 || maxSum > dbSize {
			if allExact {
				result.Max = dbSize - uint32(b2i((maxSum&1) != (dbSize&1)))
			} else {
				result.Max = dbSize
			}
		} else {
			result.Max = maxSum
		}
		result.Est = uint32(pEst*float64(maxRange) + 0.5)
		var min uint32
		if maxOverflow <= 1 {
			for i := 0; i < j; i++ {
				r := minAndMax[i]
				allTheRest := maxSum - r.Max
				if maxOverflow == 0 || allTheRest > maxSum {
					if r.Min > allTheRest {
						if r.Min-allTheRest > min {
							min = r.Min - allTheRest
						}
					}
				}
			}
		}
		if allExact && min == 0 {
			result.Min = maxSum & 1
		} else {
			result.Min = min
		}
		if invert {
			oldMin := result.Min
			result.Min = dbSize - result.Max
			result.Est = dbSize - result.Est
			result.Max = dbSize - oldMin
		}

	case EstDecider, EstNear, EstPhrase, EstExactPhrase:
		result = e.subEstimates[0].Resolve(dbSize, dbFirst, dbLast)
		if e.estimates.Min == 0 && e.estimates.Max == 0 {
			result.Min = 0
			result.Est /= uint32(e.typ)
			break
		}
		result.Min = e.estimates.Min
		result.Max -= e.estimates.Max
		scale := float64(e.estimates.Min) / float64(e.estimates.Min+e.estimates.Max)
		result.Est = uint32(float64(result.Est)*scale + 0.5)
		result.Est = clampU32(result.Est, result.Min, result.Max)
	}
	result.First = e.estimates.First
	result.Last = e.estimates.Last
	if maxRange < result.Max {
		result.Max = maxRange
		if maxRange < result.Est {
			result.Est = maxRange
		}
	}
	return result
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// PostListAndEstimate is Xapian::Internal::PostListAndEstimate.
type PostListAndEstimate struct {
	Pl  PostList
	Est *EstimateOp
}
