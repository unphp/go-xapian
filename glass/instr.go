// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Operation counters and timers for comparing this package's B-tree work
// with an instrumented libxapian (xapian-verify/instr).  Disabled by
// default: with InstrOn false every probe costs one predicted branch.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import "time"

// InstrOn enables the probes (tests set it).
var InstrOn bool

// The probes; the numbering matches xapian-verify/instr/counters.h where
// the operations exist there.
const (
	InstrReadBlock = iota
	InstrTableFind
	InstrCursorNext
	InstrFindEntry
	InstrReadTag
	InstrNextInChunk
	InstrPLNext
	InstrSkipTo
	InstrMoveToChunk
	InstrOpenNearby
	InstrProtoProcess
	InstrStepBack
	InstrFindInLeaf
	InstrBlockFor
	InstrPoolGet
	InstrPoolMiss
	InstrPread
	InstrN
)

var (
	InstrCount [InstrN]uint64
	InstrNS    [InstrN]float64
)

var instrNoop = func() {}

// InstrTime counts one operation and, when enabled, its wall time.
func InstrTime(i int) func() {
	if !InstrOn {
		return instrNoop
	}
	InstrCount[i]++
	t0 := time.Now()
	return func() { InstrNS[i] += float64(time.Since(t0).Nanoseconds()) }
}

// InstrReset clears the counters.
func InstrReset() {
	InstrCount = [InstrN]uint64{}
	InstrNS = [InstrN]float64{}
}

// InstrBlocks records the distinct block numbers read (tests only).
var InstrBlocks = map[string]map[uint32]uint64{}

func instrBlock(name string, n uint32) {
	m := InstrBlocks[name]
	if m == nil {
		m = map[uint32]uint64{}
		InstrBlocks[name] = m
	}
	m[n]++
}
