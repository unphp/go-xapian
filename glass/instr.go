// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Operation counters and timers for comparing this package's B-tree work
// with an instrumented libxapian (xapian-verify/instr).  Disabled by
// default: with InstrOn false every probe costs one predicted branch.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
//
// 操作计数器与计时器，用于把本包的 B 树工作量与打过插桩的 libxapian
// （xapian-verify/instr）进行对比。默认关闭：InstrOn 为 false 时，
// 每次探测只花费一次可预测的分支。

package glass

import "time"

// InstrOn enables the probes (tests set it).
// InstrOn 启用探测（测试中会设置它）。
var InstrOn bool

// The probes; the numbering matches xapian-verify/instr/counters.h where
// the operations exist there.
// 各探测点；这些编号与 xapian-verify/instr/counters.h 中相应操作的编号一致。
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
// InstrTime 对一次操作计数，并在启用时累计其实际耗时。
func InstrTime(i int) func() {
	if !InstrOn {
		return instrNoop
	}
	InstrCount[i]++
	t0 := time.Now()
	return func() { InstrNS[i] += float64(time.Since(t0).Nanoseconds()) }
}

// InstrReset clears the counters.
// InstrReset 清空计数器。
func InstrReset() {
	InstrCount = [InstrN]uint64{}
	InstrNS = [InstrN]float64{}
}

// InstrBlocks records the distinct block numbers read (tests only).
// InstrBlocks 记录读取过的不同块号（仅测试使用）。
var InstrBlocks = map[string]map[uint32]uint64{}

func instrBlock(name string, n uint32) {
	m := InstrBlocks[name]
	if m == nil {
		m = map[uint32]uint64{}
		InstrBlocks[name] = m
	}
	m[n]++
}
