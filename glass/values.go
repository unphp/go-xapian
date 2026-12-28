// Copyright (C) 2007,2008,2009,2011 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_values.h,
// backends/glass/glass_values.cc (Glass::make_valuechunk_key,
// docid_from_key, Glass::ValueChunkReader, GlassValueManager::
// get_chunk_containing_did / get_value / get_all_values / get_value_stats and
// the bound accessors), backends/glass/glass_valuelist.{h,cc}
// (GlassValueList).  The write side (add_value, merge_changes, ValueUpdater)
// is ported in writer.go.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_values.h、
// backends/glass/glass_values.cc（Glass::make_valuechunk_key、
// docid_from_key、Glass::ValueChunkReader、GlassValueManager::
// get_chunk_containing_did / get_value / get_all_values / get_value_stats 及
// 各边界访问器），backends/glass/glass_valuelist.{h,cc}
// （GlassValueList）。写侧（add_value、merge_changes、ValueUpdater）在
// writer.go 中移植。

package glass

import "errors"

// ErrBadValueKey is "Bad value key".
// ErrBadValueKey 即 "Bad value key"。
var ErrBadValueKey = errors.New("glass: Bad value key")

// BadValueNo is Xapian::BAD_VALUENO.
// BadValueNo 即 Xapian::BAD_VALUENO。
const BadValueNo = ^uint32(0)

// docidFromKey reads the first docid of a value chunk key
// (Glass::docid_from_key): 0 when the key is not a value chunk of
// requiredSlot.
// docidFromKey 读取值块键中的第一个 docid（Glass::docid_from_key）：当该键
// 不是 requiredSlot 的值块时返回 0。
func docidFromKey(requiredSlot uint32, key []byte) (uint32, error) {
	r := NewReader(key)
	if len(key) < 2 || key[0] != 0 || key[1] != 0xd8 {
		return 0, nil
	}
	r.Skip(2)
	slot := uint32(r.Uint())
	if r.Err() != nil {
		return 0, ErrBadValueKey
	}
	if slot != requiredSlot {
		return 0, nil
	}
	did := r.UintPreservingSort()
	if r.Err() != nil || did > uint64(GlassMaxDocID) {
		return 0, ErrBadValueKey
	}
	return uint32(did), nil
}

// ValueChunkReader iterates the (docid, value) pairs of one value-stream
// chunk (Glass::ValueChunkReader).  A chunk holds the first docid in its key
// and, in its tag, the first value followed by (docid delta, value) pairs.
// ValueChunkReader 遍历一个值流块中的 (docid, value) 对
// （Glass::ValueChunkReader）。一个块的键中保存第一个 docid，其 tag 中保存
// 第一个值，随后是 (docid 增量, value) 对。
type ValueChunkReader struct {
	tag   []byte
	pos   int // p; -1 when the reader is at_end (p == nullptr)（中文：p；读取器处于 at_end（p == nullptr）时为 -1）
	did   uint32
	value string
}

// NewValueChunkReader is ValueChunkReader(p, len, did).
// NewValueChunkReader 即 ValueChunkReader(p, len, did)。
func NewValueChunkReader(tag []byte, did uint32) (*ValueChunkReader, error) {
	r := &ValueChunkReader{}
	if err := r.Assign(tag, did); err != nil {
		return nil, err
	}
	return r, nil
}

// Assign resets the reader to the start of a chunk
// (ValueChunkReader::assign).
// Assign 将读取器重置到块的起始处（ValueChunkReader::assign）。
func (r *ValueChunkReader) Assign(tag []byte, did uint32) error {
	r.tag = tag
	r.pos = 0
	r.did = did
	rd := NewReader(tag)
	r.value = rd.Str()
	if rd.Err() != nil {
		return errors.New("glass: Failed to unpack first value")
	}
	r.pos = rd.Pos()
	return nil
}

// AtEnd reports whether the reader has run out (p == nullptr).
// AtEnd 报告读取器是否已耗尽（p == nullptr）。
func (r *ValueChunkReader) AtEnd() bool { return r.pos < 0 }

// GetDocID returns the current docid.
// GetDocID 返回当前 docid。
func (r *ValueChunkReader) GetDocID() uint32 { return r.did }

// GetValue returns the current value.
// GetValue 返回当前值。
func (r *ValueChunkReader) GetValue() string { return r.value }

// Next advances to the next pair (ValueChunkReader::next).
// Next 前进到下一对（ValueChunkReader::next）。
func (r *ValueChunkReader) Next() error {
	if r.pos == len(r.tag) {
		r.pos = -1
		return nil
	}
	rd := NewReader(r.tag[r.pos:])
	delta := uint32(rd.Uint())
	if rd.Err() != nil {
		return errors.New("glass: Failed to unpack streamed value docid")
	}
	r.did += delta + 1
	r.value = rd.Str()
	if rd.Err() != nil {
		return errors.New("glass: Failed to unpack streamed value")
	}
	r.pos += rd.Pos()
	return nil
}

// SkipTo advances to the first pair with docid >= target, skipping over the
// values without copying them (ValueChunkReader::skip_to).
// SkipTo 前进到第一个 docid >= target 的对，跳过途中值而不复制它们
// （ValueChunkReader::skip_to）。
func (r *ValueChunkReader) SkipTo(target uint32) error {
	if r.AtEnd() || target <= r.did {
		return nil
	}
	for r.pos != len(r.tag) {
		rd := NewReader(r.tag[r.pos:])
		// Get the next docid
		// 读取下一个 docid。
		delta := uint32(rd.Uint())
		if rd.Err() != nil {
			return errors.New("glass: Failed to unpack streamed value docid")
		}
		r.did += delta + 1
		// Get the length of the string
		// 读取字符串的长度。
		valueLen := int(rd.Uint())
		if rd.Err() != nil {
			return errors.New("glass: Failed to unpack streamed value length")
		}
		// Check that it's not too long
		// 检查它没有过长。
		if valueLen > len(r.tag)-r.pos-rd.Pos() {
			return errors.New("glass: Failed to unpack streamed value")
		}
		start := r.pos + rd.Pos()
		r.pos = start + valueLen
		// Assign the value and return only if we've reached the target
		// 只有到达目标后才赋值并返回。
		if r.did >= target {
			r.value = string(r.tag[start:r.pos])
			return nil
		}
	}
	r.pos = -1
	return nil
}

// ValueStats (a slot's statistics, struct ValueStats in
// backends/valuestats.h) is declared in tables.go.
// ValueStats（值槽的统计信息，结构体 ValueStats 定义于
// backends/valuestats.h）声明在 tables.go 中。

func (s *ValueStats) clear() {
	s.Freq = 0
	s.LowerBound = ""
	s.UpperBound = ""
}

// ValueManager owns the value streams of a database
// (class GlassValueManager).  Values live in the postlist table as chunks
// keyed (slot, first docid); the used-slot list of a document lives in the
// termlist table.
// ValueManager 拥有数据库的所有值流（class GlassValueManager）。值以按
// (slot, first docid) 为键的块形式存放在倒排表中；文档的已用值槽列表存放在
// 词表中。
type ValueManager struct {
	// mru_slot / mru_valstats cache the last slot's statistics.
	// mru_slot / mru_valstats 缓存最近一个值槽的统计信息。
	mruSlot     uint32
	mruValstats ValueStats
	postlist    *Table
	termlist    *Table
	// cursor is reused by get_chunk_containing_did.
	// cursor 由 get_chunk_containing_did 复用。
	cursor *Cursor
}

// NewValueManager is GlassValueManager(postlist_table, termlist_table).
// NewValueManager 即 GlassValueManager(postlist_table, termlist_table)。
func NewValueManager(postlist, termlist *Table) *ValueManager {
	return &ValueManager{mruSlot: BadValueNo, postlist: postlist, termlist: termlist}
}

// Reset clears the statistics cache (GlassValueManager::reset).
// Reset 清除统计信息缓存（GlassValueManager::reset）。
func (m *ValueManager) Reset() { m.mruSlot = BadValueNo }

// getChunkContainingDid reads the chunk of slot covering did into chunk and
// returns its first docid, or 0 when there is none
// (GlassValueManager::get_chunk_containing_did).
// getChunkContainingDid 将 slot 中覆盖 did 的块读入 chunk 并返回它的第一个
// docid，不存在时返回 0（GlassValueManager::get_chunk_containing_did）。
func (m *ValueManager) getChunkContainingDid(slot, did uint32) (chunk []byte, firstDid uint32, err error) {
	if m.cursor == nil {
		m.cursor = m.postlist.Cursor()
	}
	exact, err := m.cursor.FindGE(ValueChunkKey(slot, did))
	if err != nil {
		return nil, 0, err
	}
	if !exact {
		// If we didn't find a chunk starting with docid did, then we need
		// to check if the chunk contains did.
		// 如果没有找到以 docid did 开头的块，则需要检查该块是否包含 did。
		if !m.cursor.Valid() {
			return nil, 0, nil
		}
		// Check that it is a value stream chunk, for the right value slot,
		// and get the first docid for the chunk so we can return it.
		// 检查它是值流块且属于正确的值槽，并取得该块的第一个 docid 以便返回。
		first, err := docidFromKey(slot, m.cursor.Key())
		if err != nil || first == 0 {
			return nil, 0, err
		}
		did = first
	}
	tag, err := m.cursor.Tag()
	if err != nil {
		return nil, 0, err
	}
	return tag, did, nil
}

// GetValue returns the value stored in slot for did, "" when there is none
// (GlassValueManager::get_value).
// GetValue 返回 did 在 slot 中存储的值，不存在时返回 ""
// （GlassValueManager::get_value）。
func (m *ValueManager) GetValue(did, slot uint32) (string, error) {
	chunk, firstDid, err := m.getChunkContainingDid(slot, did)
	if err != nil || firstDid == 0 {
		return "", err
	}
	reader, err := NewValueChunkReader(chunk, firstDid)
	if err != nil {
		return "", err
	}
	if err := reader.SkipTo(did); err != nil {
		return "", err
	}
	if reader.AtEnd() || reader.GetDocID() != did {
		return "", nil
	}
	return reader.GetValue(), nil
}

// GetAllValues returns every value of a document
// (GlassValueManager::get_all_values).
// GetAllValues 返回文档的所有值（GlassValueManager::get_all_values）。
func (m *ValueManager) GetAllValues(did uint32) (map[uint32]string, error) {
	if m.termlist == nil || m.termlist.Empty() {
		return map[uint32]string{}, nil
	}
	s, found, err := m.termlist.Get(UsedSlotsKey(did))
	if err != nil {
		return nil, err
	}
	if !found {
		return map[uint32]string{}, nil
	}
	values := make(map[uint32]string)
	r := NewReader(s)
	prevSlot := BadValueNo
	for r.Pos() != r.Len() {
		slot := uint32(r.Uint())
		if r.Err() != nil {
			return nil, errors.New("glass: Value slot encoding corrupt")
		}
		// prev_slot starts as Xapian::valueno(-1).
		// prev_slot 初始为 Xapian::valueno(-1)。
		slot += prevSlot + 1
		prevSlot = slot
		v, err := m.GetValue(did, slot)
		if err != nil {
			return nil, err
		}
		values[slot] = v
	}
	return values, nil
}

// getValueStatsInto reads a slot's statistics from the postlist table
// (GlassValueManager::get_value_stats(slot, stats)).
// getValueStatsInto 从倒排表中读取某个值槽的统计信息
// （GlassValueManager::get_value_stats(slot, stats)）。
func (m *ValueManager) getValueStatsInto(slot uint32, stats *ValueStats) error {
	tag, found, err := m.postlist.Get(ValueStatsKey(slot))
	if err != nil {
		return err
	}
	if !found {
		stats.clear()
		return nil
	}
	r := NewReader(tag)
	stats.Freq = uint32(r.Uint())
	if r.Err() != nil {
		return errors.New("glass: Incomplete stats item in value table")
	}
	stats.LowerBound = r.Str()
	if r.Err() != nil {
		return errors.New("glass: Incomplete stats item in value table")
	}
	if stats.LowerBound == "" && stats.Freq != 0 {
		// This shouldn't happen, but let's code defensively and set the
		// smallest valid lower bound (a single zero byte) if it somehow
		// does (it's been reported by a notmuch user).
		// 这不应发生，但为了防御性编程，如果真的发生了就把下界设为最小有效值
		// （单个零字节）（曾有 notmuch 用户报告过）。
		stats.LowerBound = "\x00"
	}
	if r.Pos() == r.Len() {
		stats.UpperBound = stats.LowerBound
	} else {
		stats.UpperBound = string(r.Rest())
	}
	return nil
}

// getValueStats refreshes the most-recently-used statistics cache
// (GlassValueManager::get_value_stats(slot)).
// getValueStats 刷新最近使用值槽的统计信息缓存
// （GlassValueManager::get_value_stats(slot)）。
func (m *ValueManager) getValueStats(slot uint32) error {
	if m.mruSlot != slot {
		// Invalidate the cache first in case an exception is thrown.
		// 先使缓存失效，以防抛出异常。
		m.mruSlot = BadValueNo
		if err := m.getValueStatsInto(slot, &m.mruValstats); err != nil {
			return err
		}
		m.mruSlot = slot
	}
	return nil
}

// GetValueFreq is GlassValueManager::get_value_freq.
// GetValueFreq 即 GlassValueManager::get_value_freq。
func (m *ValueManager) GetValueFreq(slot uint32) (uint32, error) {
	if err := m.getValueStats(slot); err != nil {
		return 0, err
	}
	return m.mruValstats.Freq, nil
}

// GetValueLowerBound is GlassValueManager::get_value_lower_bound.
// GetValueLowerBound 即 GlassValueManager::get_value_lower_bound。
func (m *ValueManager) GetValueLowerBound(slot uint32) (string, error) {
	if err := m.getValueStats(slot); err != nil {
		return "", err
	}
	return m.mruValstats.LowerBound, nil
}

// GetValueUpperBound is GlassValueManager::get_value_upper_bound.
// GetValueUpperBound 即 GlassValueManager::get_value_upper_bound。
func (m *ValueManager) GetValueUpperBound(slot uint32) (string, error) {
	if err := m.getValueStats(slot); err != nil {
		return "", err
	}
	return m.mruValstats.UpperBound, nil
}

// ValueList is the value stream of one slot: the (docid, value) pairs of
// every document that has a value in the slot, in docid order
// (class GlassValueList).
// ValueList 是某个值槽的值流：按 docid 顺序给出该值槽中有值的每个文档的
// (docid, value) 对（class GlassValueList）。
type ValueList struct {
	cursor *Cursor
	reader ValueChunkReader
	slot   uint32
	table  *Table
	// exact records whether findEntry found a chunk starting at the key.
	// exact 记录 findEntry 是否找到了从该键开始的块。
	exact bool
}

// findEntry is cursor->find_entry(make_valuechunk_key(slot, did)).  When the
// key precedes every entry the cursor is rewound so that the following
// cursor->next() reaches the first chunk, as GlassCursor does.
// findEntry 即 cursor->find_entry(make_valuechunk_key(slot, did))。当该键
// 位于所有条目之前时，游标会被回退，使后续的 cursor->next() 到达第一个块，
// 与 GlassCursor 的行为一致。
func (vl *ValueList) findEntry(did uint32) error {
	exact, err := vl.cursor.FindGE(ValueChunkKey(vl.slot, did))
	if err != nil {
		return err
	}
	if !exact && !vl.cursor.Valid() {
		if err := vl.cursor.Rewind(); err != nil {
			return err
		}
		if err := vl.cursor.Next(); err != nil {
			return err
		}
	}
	vl.exact = exact
	return nil
}

// NewValueList is GlassValueList(slot, db).
// NewValueList 即 GlassValueList(slot, db)。
func NewValueList(postlist *Table, slot uint32) *ValueList {
	return &ValueList{slot: slot, table: postlist}
}

// updateReader points the chunk reader at the cursor's current key
// (GlassValueList::update_reader).
// updateReader 将块读取器指向游标的当前键
// （GlassValueList::update_reader）。
func (vl *ValueList) updateReader() (bool, error) {
	if !vl.cursor.Valid() {
		return false, nil
	}
	firstDid, err := docidFromKey(vl.slot, vl.cursor.Key())
	if err != nil || firstDid == 0 {
		return false, err
	}
	tag, err := vl.cursor.Tag()
	if err != nil {
		return false, err
	}
	if err := vl.reader.Assign(tag, firstDid); err != nil {
		return false, err
	}
	return true, nil
}

// AtEnd reports whether the stream is exhausted (cursor == nullptr).
// AtEnd 报告值流是否已耗尽（cursor == nullptr）。
func (vl *ValueList) AtEnd() bool { return vl.cursor == nil }

// GetDocID returns the current docid; AtEnd must be false.
// GetDocID 返回当前 docid；AtEnd 必须为 false。
func (vl *ValueList) GetDocID() uint32 { return vl.reader.GetDocID() }

// GetValueNo returns the slot (GlassValueList::get_valueno).
// GetValueNo 返回值槽（GlassValueList::get_valueno）。
func (vl *ValueList) GetValueNo() uint32 { return vl.slot }

// GetValue returns the current value; AtEnd must be false.
// GetValue 返回当前值；AtEnd 必须为 false。
func (vl *ValueList) GetValue() string { return vl.reader.GetValue() }

// Next advances to the next document with a value (GlassValueList::next).
// The first call positions on the first one.
// Next 前进到下一个有值的文档（GlassValueList::next）。首次调用会定位到第一个。
func (vl *ValueList) Next() error {
	if vl.cursor == nil {
		vl.cursor = vl.table.Cursor()
		if _, err := vl.cursor.FindEntryGE(ValueChunkKey(vl.slot, 1)); err != nil {
			return err
		}
	} else if !vl.reader.AtEnd() {
		if err := vl.reader.Next(); err != nil {
			return err
		}
		if !vl.reader.AtEnd() {
			return nil
		}
		if err := vl.cursor.Next(); err != nil {
			return err
		}
	}
	if vl.cursor.Valid() {
		ok, err := vl.updateReader()
		if err != nil {
			return err
		}
		if ok && !vl.reader.AtEnd() {
			return nil
		}
	}
	vl.cursor = nil
	return nil
}

// SkipTo advances to the first document with a value and docid >= did
// (GlassValueList::skip_to).
// SkipTo 前进到第一个有值且 docid >= did 的文档
// （GlassValueList::skip_to）。
func (vl *ValueList) SkipTo(did uint32) error {
	if vl.cursor == nil {
		vl.cursor = vl.table.Cursor()
	} else if !vl.reader.AtEnd() {
		if err := vl.reader.SkipTo(did); err != nil {
			return err
		}
		if !vl.reader.AtEnd() {
			return nil
		}
	}
	if err := vl.findEntry(did); err != nil {
		return err
	}
	if !vl.exact {
		if ok, err := vl.updateReader(); err != nil {
			return err
		} else if ok {
			if err := vl.reader.SkipTo(did); err != nil {
				return err
			}
			if !vl.reader.AtEnd() {
				return nil
			}
		}
		if err := vl.cursor.Next(); err != nil {
			return err
		}
	}
	if vl.cursor.Valid() {
		ok, err := vl.updateReader()
		if err != nil {
			return err
		}
		if ok && !vl.reader.AtEnd() {
			return nil
		}
	}
	vl.cursor = nil
	return nil
}

// Check is GlassValueList::check: like SkipTo but without reading the chunk
// when did is certainly present (the cursor is left for a following Next or
// SkipTo).  It returns true when a document >= did may exist.
// Check 即 GlassValueList::check：类似 SkipTo，但在确定 did 存在时不读取
// 块（游标留给后续的 Next 或 SkipTo 使用）。当可能存在 docid >= did 的
// 文档时返回 true。
func (vl *ValueList) Check(did uint32) (bool, error) {
	if vl.cursor == nil {
		vl.cursor = vl.table.Cursor()
	} else if !vl.reader.AtEnd() {
		if err := vl.reader.SkipTo(did); err != nil {
			return false, err
		}
		if !vl.reader.AtEnd() {
			return true, nil
		}
	}
	if err := vl.findEntry(did); err != nil {
		return false, err
	}
	if !vl.exact {
		if ok, err := vl.updateReader(); err != nil {
			return false, err
		} else if ok {
			if err := vl.reader.SkipTo(did); err != nil {
				return false, err
			}
			if !vl.reader.AtEnd() {
				return true, nil
			}
		}
		return false, nil
	}
	// The chunk starts exactly at did; the key alone proves the value exists.
	// The reader is still positioned on it so the caller can read the value.
	// 块恰好从 did 开始；仅凭键即可证明该值存在。读取器仍定位在它上面，以便
	// 调用方读取该值。
	if ok, err := vl.updateReader(); err != nil {
		return false, err
	} else if !ok {
		return false, ErrBadValueKey
	}
	return true, nil
}

// Release is ~GlassValueList: the cursor's block buffer goes back to the
// pool; the list is at end afterwards.
// Release 即 ~GlassValueList：游标的块缓冲归还缓冲池；此后列表处于结束状态。
func (vl *ValueList) Release() {
	if vl.cursor != nil {
		vl.cursor.release()
		vl.cursor = nil
	}
}
