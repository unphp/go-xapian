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

package glass

import "errors"

// ErrBadValueKey is "Bad value key".
var ErrBadValueKey = errors.New("glass: Bad value key")

// BadValueNo is Xapian::BAD_VALUENO.
const BadValueNo = ^uint32(0)

// docidFromKey reads the first docid of a value chunk key
// (Glass::docid_from_key): 0 when the key is not a value chunk of
// requiredSlot.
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
type ValueChunkReader struct {
	tag   []byte
	pos   int // p; -1 when the reader is at_end (p == nullptr)
	did   uint32
	value string
}

// NewValueChunkReader is ValueChunkReader(p, len, did).
func NewValueChunkReader(tag []byte, did uint32) (*ValueChunkReader, error) {
	r := &ValueChunkReader{}
	if err := r.Assign(tag, did); err != nil {
		return nil, err
	}
	return r, nil
}

// Assign resets the reader to the start of a chunk
// (ValueChunkReader::assign).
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
func (r *ValueChunkReader) AtEnd() bool { return r.pos < 0 }

// GetDocID returns the current docid.
func (r *ValueChunkReader) GetDocID() uint32 { return r.did }

// GetValue returns the current value.
func (r *ValueChunkReader) GetValue() string { return r.value }

// Next advances to the next pair (ValueChunkReader::next).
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
func (r *ValueChunkReader) SkipTo(target uint32) error {
	if r.AtEnd() || target <= r.did {
		return nil
	}
	for r.pos != len(r.tag) {
		rd := NewReader(r.tag[r.pos:])
		// Get the next docid
		delta := uint32(rd.Uint())
		if rd.Err() != nil {
			return errors.New("glass: Failed to unpack streamed value docid")
		}
		r.did += delta + 1
		// Get the length of the string
		valueLen := int(rd.Uint())
		if rd.Err() != nil {
			return errors.New("glass: Failed to unpack streamed value length")
		}
		// Check that it's not too long
		if valueLen > len(r.tag)-r.pos-rd.Pos() {
			return errors.New("glass: Failed to unpack streamed value")
		}
		start := r.pos + rd.Pos()
		r.pos = start + valueLen
		// Assign the value and return only if we've reached the target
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

func (s *ValueStats) clear() {
	s.Freq = 0
	s.LowerBound = ""
	s.UpperBound = ""
}

// ValueManager owns the value streams of a database
// (class GlassValueManager).  Values live in the postlist table as chunks
// keyed (slot, first docid); the used-slot list of a document lives in the
// termlist table.
type ValueManager struct {
	// mru_slot / mru_valstats cache the last slot's statistics.
	mruSlot     uint32
	mruValstats ValueStats
	postlist    *Table
	termlist    *Table
	// cursor is reused by get_chunk_containing_did.
	cursor *Cursor
}

// NewValueManager is GlassValueManager(postlist_table, termlist_table).
func NewValueManager(postlist, termlist *Table) *ValueManager {
	return &ValueManager{mruSlot: BadValueNo, postlist: postlist, termlist: termlist}
}

// Reset clears the statistics cache (GlassValueManager::reset).
func (m *ValueManager) Reset() { m.mruSlot = BadValueNo }

// getChunkContainingDid reads the chunk of slot covering did into chunk and
// returns its first docid, or 0 when there is none
// (GlassValueManager::get_chunk_containing_did).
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
		if !m.cursor.Valid() {
			return nil, 0, nil
		}
		// Check that it is a value stream chunk, for the right value slot,
		// and get the first docid for the chunk so we can return it.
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
func (m *ValueManager) getValueStats(slot uint32) error {
	if m.mruSlot != slot {
		// Invalidate the cache first in case an exception is thrown.
		m.mruSlot = BadValueNo
		if err := m.getValueStatsInto(slot, &m.mruValstats); err != nil {
			return err
		}
		m.mruSlot = slot
	}
	return nil
}

// GetValueFreq is GlassValueManager::get_value_freq.
func (m *ValueManager) GetValueFreq(slot uint32) (uint32, error) {
	if err := m.getValueStats(slot); err != nil {
		return 0, err
	}
	return m.mruValstats.Freq, nil
}

// GetValueLowerBound is GlassValueManager::get_value_lower_bound.
func (m *ValueManager) GetValueLowerBound(slot uint32) (string, error) {
	if err := m.getValueStats(slot); err != nil {
		return "", err
	}
	return m.mruValstats.LowerBound, nil
}

// GetValueUpperBound is GlassValueManager::get_value_upper_bound.
func (m *ValueManager) GetValueUpperBound(slot uint32) (string, error) {
	if err := m.getValueStats(slot); err != nil {
		return "", err
	}
	return m.mruValstats.UpperBound, nil
}

// ValueList is the value stream of one slot: the (docid, value) pairs of
// every document that has a value in the slot, in docid order
// (class GlassValueList).
type ValueList struct {
	cursor *Cursor
	reader ValueChunkReader
	slot   uint32
	table  *Table
	// exact records whether findEntry found a chunk starting at the key.
	exact bool
}

// findEntry is cursor->find_entry(make_valuechunk_key(slot, did)).  When the
// key precedes every entry the cursor is rewound so that the following
// cursor->next() reaches the first chunk, as GlassCursor does.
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
func NewValueList(postlist *Table, slot uint32) *ValueList {
	return &ValueList{slot: slot, table: postlist}
}

// updateReader points the chunk reader at the cursor's current key
// (GlassValueList::update_reader).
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
func (vl *ValueList) AtEnd() bool { return vl.cursor == nil }

// GetDocID returns the current docid; AtEnd must be false.
func (vl *ValueList) GetDocID() uint32 { return vl.reader.GetDocID() }

// GetValueNo returns the slot (GlassValueList::get_valueno).
func (vl *ValueList) GetValueNo() uint32 { return vl.slot }

// GetValue returns the current value; AtEnd must be false.
func (vl *ValueList) GetValue() string { return vl.reader.GetValue() }

// Next advances to the next document with a value (GlassValueList::next).
// The first call positions on the first one.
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
	if ok, err := vl.updateReader(); err != nil {
		return false, err
	} else if !ok {
		return false, ErrBadValueKey
	}
	return true, nil
}

// Release is ~GlassValueList: the cursor's block buffer goes back to the
// pool; the list is at end afterwards.
func (vl *ValueList) Release() {
	if vl.cursor != nil {
		vl.cursor.release()
		vl.cursor = nil
	}
}
