// Copyright (C) 2008,2009,2011 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_values.h and
// glass_values.cc, write side — GlassValueManager::add_value,
// remove_value, add_document, delete_document, replace_document,
// merge_changes, set_value_stats, and Glass::ValueUpdater.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_values.h 与
// glass_values.cc 的写侧——GlassValueManager::add_value、remove_value、
// add_document、delete_document、replace_document、merge_changes、
// set_value_stats，以及 Glass::ValueUpdater。

package glass

import "sort"

// chunkSizeThreshold is CHUNK_SIZE_THRESHOLD: a value chunk is written
// once its tag reaches this size.
// chunkSizeThreshold 即 CHUNK_SIZE_THRESHOLD：一旦值块的 tag
// 达到这个大小就写出。
const chunkSizeThreshold = 2000

// valueUpdater is Glass::ValueUpdater: rewrites a slot's value stream
// chunk by chunk as documents' values change.
// valueUpdater 即 Glass::ValueUpdater：随着文档值的变化，
// 逐块重写某个 slot 的值流。
type valueUpdater struct {
	table          *Writer
	slot           uint32
	ctag           []byte
	reader         *ValueChunkReader
	tag            []byte
	prevDid        uint32
	firstDid       uint32
	newFirstDid    uint32
	lastAllowedDid uint32
}

func newValueUpdater(table *Writer, slot uint32) *valueUpdater {
	return &valueUpdater{table: table, slot: slot}
}

// appendToStream is ValueUpdater::append_to_stream.
// appendToStream 即 ValueUpdater::append_to_stream。
func (u *valueUpdater) appendToStream(did uint32, value string) error {
	if len(u.tag) == 0 {
		u.newFirstDid = did
	} else {
		u.tag = AppendUint(u.tag, uint64(did-u.prevDid-1))
	}
	u.prevDid = did
	u.tag = AppendString(u.tag, value)
	if len(u.tag) >= chunkSizeThreshold {
		return u.writeTag()
	}
	return nil
}

// writeTag is ValueUpdater::write_tag.
// writeTag 即 ValueUpdater::write_tag。
func (u *valueUpdater) writeTag() error {
	if u.firstDid != 0 && u.newFirstDid != u.firstDid {
		if err := u.table.Delete(ValueChunkKey(u.slot, u.firstDid)); err != nil {
			return err
		}
	}
	if len(u.tag) != 0 {
		if err := u.table.Set(ValueChunkKey(u.slot, u.newFirstDid), u.tag); err != nil {
			return err
		}
	}
	u.firstDid = 0
	u.tag = u.tag[:0]
	return nil
}

// finish is ValueUpdater::~ValueUpdater.
// finish 即 ValueUpdater::~ValueUpdater。
func (u *valueUpdater) finish() error {
	for u.reader != nil && !u.reader.AtEnd() {
		if err := u.appendToStream(u.reader.GetDocID(), u.reader.GetValue()); err != nil {
			return err
		}
		if err := u.reader.Next(); err != nil {
			return err
		}
	}
	return u.writeTag()
}

// update is ValueUpdater::update.
// update 即 ValueUpdater::update。
func (u *valueUpdater) update(did uint32, value string) error {
	if u.lastAllowedDid != 0 && did > u.lastAllowedDid {
		if err := u.finish(); err != nil {
			return err
		}
		u.lastAllowedDid = 0
	}
	if u.lastAllowedDid == 0 {
		u.lastAllowedDid = GlassMaxDocID
		u.newFirstDid = 0
		found, err := u.table.findEntry(ValueChunkKey(u.slot, did), 1)
		if err != nil {
			return err
		}
		if found {
			u.firstDid = did
		} else {
			key := u.table.Key()
			u.firstDid, err = docidFromKey(u.slot, key)
			if err != nil {
				return err
			}
		}
		if u.firstDid != 0 {
			ctag, err := u.table.tagAtCursor()
			if err != nil {
				return err
			}
			u.ctag = ctag
			r, err := NewValueChunkReader(u.ctag, u.firstDid)
			if err != nil {
				return err
			}
			u.reader = r
		}
		nextKey, err := u.table.nextKey()
		if err != nil {
			return err
		}
		if nextKey != nil {
			nextFirstDid, err := docidFromKey(u.slot, nextKey)
			if err != nil {
				return err
			}
			if nextFirstDid != 0 {
				u.lastAllowedDid = nextFirstDid - 1
			}
		}
	}
	for u.reader != nil && !u.reader.AtEnd() && u.reader.GetDocID() < did {
		if err := u.appendToStream(u.reader.GetDocID(), u.reader.GetValue()); err != nil {
			return err
		}
		if err := u.reader.Next(); err != nil {
			return err
		}
	}
	if u.reader != nil && !u.reader.AtEnd() && u.reader.GetDocID() == did {
		if err := u.reader.Next(); err != nil {
			return err
		}
	}
	if value != "" {
		return u.appendToStream(did, value)
	}
	return nil
}

// ValueWriter is the write side of GlassValueManager over the writable
// postlist and termlist tables: the pending per-slot changes, the pending
// used-slot lists and the value statistics a commit applies.
// ValueWriter 是 GlassValueManager 基于可写倒排表和词表的写侧：
// 按 slot 暂存的待处理改动、待处理的已用 slot 列表，
// 以及提交时要应用的值统计。
type ValueWriter struct {
	postlist *Writer
	termlist *Writer
	// slots is GlassValueManager::slots: did → packed used-slot list.
	// slots 即 GlassValueManager::slots：did → 打包的已用 slot 列表。
	slots map[uint32]string
	// changes is GlassValueManager::changes: slot → did → value ("" =
	// removed).
	// changes 即 GlassValueManager::changes：slot → did → 值
	// （"" 表示删除）。
	changes map[uint32]map[uint32]string
	// valueStats is the caller's map<valueno, ValueStats>.
	// valueStats 是调用方的 map<valueno, ValueStats>。
	valueStats map[uint32]ValueStats
}

// NewValueWriter is GlassValueManager(postlist_table, termlist_table).
// NewValueWriter 即 GlassValueManager(postlist_table, termlist_table)。
func NewValueWriter(postlist, termlist *Writer) *ValueWriter {
	return &ValueWriter{postlist: postlist, termlist: termlist, slots: map[uint32]string{},
		changes: map[uint32]map[uint32]string{}, valueStats: map[uint32]ValueStats{}}
}

// AddValue is GlassValueManager::add_value.
// AddValue 即 GlassValueManager::add_value。
func (v *ValueWriter) AddValue(did, slot uint32, val string) {
	m, ok := v.changes[slot]
	if !ok {
		m = map[uint32]string{}
		v.changes[slot] = m
	}
	m[did] = val
}

// RemoveValue is GlassValueManager::remove_value.
// RemoveValue 即 GlassValueManager::remove_value。
func (v *ValueWriter) RemoveValue(did, slot uint32) {
	v.AddValue(did, slot, "")
}

// getValueStatsInto is GlassValueManager::get_value_stats(slot, stats).
// getValueStatsInto 即 GlassValueManager::get_value_stats(slot, stats)。
func (v *ValueWriter) getValueStatsInto(slot uint32, stats *ValueStats) error {
	tag, found, err := v.postlist.Get(ValueStatsKey(slot))
	if err != nil {
		return err
	}
	if !found {
		stats.Freq, stats.LowerBound, stats.UpperBound = 0, "", ""
		return nil
	}
	r := NewReader(tag)
	stats.Freq = uint32(r.Uint())
	stats.LowerBound = r.Str()
	if stats.LowerBound == "" && stats.Freq != 0 {
		stats.LowerBound = "\x00"
	}
	if r.Pos() == r.Len() {
		stats.UpperBound = stats.LowerBound
	} else {
		stats.UpperBound = string(r.Rest())
	}
	return nil
}

// SlotValue is one (slot, value) pair of a document, in ascending slot
// order (doc.values_begin()..values_end()).
// SlotValue 是文档的一个 (slot, 值) 对，按 slot 升序排列
// （doc.values_begin()..values_end()）。
type SlotValue struct {
	Slot  uint32
	Value string
}

// AddDocument is GlassValueManager::add_document.
// AddDocument 即 GlassValueManager::add_document。
func (v *ValueWriter) AddDocument(did uint32, values []SlotValue) error {
	var slotsUsed []byte
	prevSlot := ^uint32(0)
	for _, e := range values {
		slot, value := e.Slot, e.Value
		stats, seen := v.valueStats[slot]
		if !seen {
			if err := v.getValueStatsInto(slot, &stats); err != nil {
				return err
			}
		}
		if stats.Freq == 0 {
			stats.LowerBound = value
			stats.UpperBound = value
		} else if value < stats.LowerBound {
			stats.LowerBound = value
		} else if value > stats.UpperBound {
			stats.UpperBound = value
		}
		stats.Freq++
		v.valueStats[slot] = stats
		v.AddValue(did, slot, value)
		slotsUsed = AppendUint(slotsUsed, uint64(slot-(prevSlot+1)))
		prevSlot = slot
	}
	if len(slotsUsed) == 0 {
		if _, ok := v.slots[did]; !ok {
			return nil
		}
	}
	v.slots[did] = string(slotsUsed)
	return nil
}

// DeleteDocument is GlassValueManager::delete_document.
// DeleteDocument 即 GlassValueManager::delete_document。
func (v *ValueWriter) DeleteDocument(did uint32) error {
	var s string
	if cur, ok := v.slots[did]; ok {
		s = cur
	} else {
		tag, found, err := v.termlist.Get(UsedSlotsKey(did))
		if err != nil {
			return err
		}
		if !found {
			return nil
		}
		s = string(tag)
		v.slots[did] = ""
	}
	r := NewReader([]byte(s))
	prevSlot := ^uint32(0)
	for r.Pos() != r.Len() {
		slot := uint32(r.Uint())
		slot += prevSlot + 1
		prevSlot = slot
		stats, seen := v.valueStats[slot]
		if !seen {
			if err := v.getValueStatsInto(slot, &stats); err != nil {
				return err
			}
		}
		stats.Freq--
		if stats.Freq == 0 {
			stats.LowerBound = ""
			stats.UpperBound = ""
		}
		v.valueStats[slot] = stats
		v.RemoveValue(did, slot)
	}
	return nil
}

// ReplaceDocument is GlassValueManager::replace_document.
// ReplaceDocument 即 GlassValueManager::replace_document。
func (v *ValueWriter) ReplaceDocument(did uint32, values []SlotValue) error {
	if err := v.DeleteDocument(did); err != nil {
		return err
	}
	return v.AddDocument(did, values)
}

// MergeChanges is GlassValueManager::merge_changes.
// MergeChanges 即 GlassValueManager::merge_changes。
func (v *ValueWriter) MergeChanges() error {
	dids := make([]uint32, 0, len(v.slots))
	for did := range v.slots {
		dids = append(dids, did)
	}
	sort.Slice(dids, func(i, j int) bool { return dids[i] < dids[j] })
	for _, did := range dids {
		key := UsedSlotsKey(did)
		enc := v.slots[did]
		if enc != "" {
			if err := v.termlist.Set(key, []byte(enc)); err != nil {
				return err
			}
		} else if err := v.termlist.Delete(key); err != nil {
			return err
		}
	}
	v.slots = map[uint32]string{}
	slots := make([]uint32, 0, len(v.changes))
	for slot := range v.changes {
		slots = append(slots, slot)
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i] < slots[j] })
	for _, slot := range slots {
		updater := newValueUpdater(v.postlist, slot)
		m := v.changes[slot]
		changed := make([]uint32, 0, len(m))
		for did := range m {
			changed = append(changed, did)
		}
		sort.Slice(changed, func(i, j int) bool { return changed[i] < changed[j] })
		for _, did := range changed {
			if err := updater.update(did, m[did]); err != nil {
				return err
			}
		}
		if err := updater.finish(); err != nil {
			return err
		}
	}
	v.changes = map[uint32]map[uint32]string{}
	return nil
}

// SetValueStats is GlassValueManager::set_value_stats.
// SetValueStats 即 GlassValueManager::set_value_stats。
func (v *ValueWriter) SetValueStats() error {
	slots := make([]uint32, 0, len(v.valueStats))
	for slot := range v.valueStats {
		slots = append(slots, slot)
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i] < slots[j] })
	for _, slot := range slots {
		key := ValueStatsKey(slot)
		stats := v.valueStats[slot]
		if stats.Freq != 0 {
			var newValue []byte
			newValue = AppendUint(newValue, uint64(stats.Freq))
			newValue = AppendString(newValue, stats.LowerBound)
			if stats.LowerBound != stats.UpperBound {
				newValue = append(newValue, stats.UpperBound...)
			}
			if err := v.postlist.Set(key, newValue); err != nil {
				return err
			}
		} else if err := v.postlist.Delete(key); err != nil {
			return err
		}
	}
	v.valueStats = map[uint32]ValueStats{}
	return nil
}
