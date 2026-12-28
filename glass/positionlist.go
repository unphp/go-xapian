// Copyright (C) 2005-2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_positionlist.h,
// backends/glass/glass_positionlist.cc (GlassBasePositionList,
// GlassPositionList, GlassRePositionList, GlassPositionListTable::
// open_position_list / positionlist_count / make_key).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_positionlist.h、
// backends/glass/glass_positionlist.cc（GlassBasePositionList、
// GlassPositionList、GlassRePositionList、GlassPositionListTable 的
// open_position_list / positionlist_count / make_key）。

package glass

import "errors"

// ErrPositionListCorrupt is "Position list data corrupt".
// ErrPositionListCorrupt 即 "Position list data corrupt"。
var ErrPositionListCorrupt = errors.New("glass: Position list data corrupt")

// PositionList is the position list of a term in one document
// (class PositionList, backends/positionlist.h): an iterator that yields the
// term's positions in ascending order.
// PositionList 是某个词的某个文档中的位置列表（class PositionList，
// backends/positionlist.h）：一个按升序产出该词位置的迭代器。
type PositionList interface {
	// GetApproxSize returns the number of positions (an estimate).
	// GetApproxSize 返回位置数量（一个估计值）。
	GetApproxSize() uint32
	// Back returns the last position.
	// Back 返回最后一个位置。
	Back() uint32
	// GetPosition returns the current position; Next/SkipTo must have
	// returned true.
	// GetPosition 返回当前位置；调用前 Next/SkipTo 必须已返回 true。
	GetPosition() uint32
	// Next advances to the first (or next) position, false at the end.
	// Next 前进到第一个（或下一个）位置，到达末尾时返回 false。
	Next() bool
	// SkipTo advances to the first position >= termpos, false if none.
	// SkipTo 前进到第一个 >= termpos 的位置，不存在时返回 false。
	SkipTo(termpos uint32) bool
}

// basePositionList is GlassBasePositionList: the decoding state shared by
// the owned-data and the cursor-backed position lists.
// basePositionList 即 GlassBasePositionList：拥有数据与游标支撑的位置列表
// 共享的解码状态。
type basePositionList struct {
	rd          *BitReader
	currentPos  uint32
	last        uint32
	size        uint32
	haveStarted bool
}

// setData decodes the header of a packed position list
// (GlassBasePositionList::set_data): the last position as pack_uint, then
// the first position and the count, then the on-demand interpolative coding
// of the interior positions.
// setData 解码压缩位置列表的头部（GlassBasePositionList::set_data）：以
// pack_uint 形式存放的最后一个位置，接着是第一个位置和数量，然后是内部位置
// 的按需插值编码。
func (pl *basePositionList) setData(data []byte) error {
	pl.haveStarted = false
	if len(data) == 0 {
		pl.size = 0
		pl.last = 0
		pl.currentPos = 1
		return nil
	}
	r := NewReader(data)
	posLast := uint32(r.Uint())
	if r.Err() != nil {
		return ErrPositionListCorrupt
	}
	if r.Pos() == r.Len() {
		pl.size = 1
		pl.currentPos = posLast
		pl.last = posLast
		return nil
	}
	if pl.rd == nil {
		pl.rd = NewBitReader(nil)
	}
	rest := r.Rest()
	pl.rd = NewBitReader(rest)
	posFirst := pl.rd.Decode(posLast)
	posSize := pl.rd.Decode(posLast-posFirst) + 2
	pl.rd.StartInterpolative(0, int(posSize)-1, posFirst, posLast)
	pl.size = posSize
	pl.last = posLast
	pl.currentPos = posFirst
	return nil
}

// GetApproxSize is GlassBasePositionList::get_approx_size.
// GetApproxSize 即 GlassBasePositionList::get_approx_size。
func (pl *basePositionList) GetApproxSize() uint32 { return pl.size }

// Back is GlassBasePositionList::back.
// Back 即 GlassBasePositionList::back。
func (pl *basePositionList) Back() uint32 { return pl.last }

// GetPosition is GlassBasePositionList::get_position.
// GetPosition 即 GlassBasePositionList::get_position。
func (pl *basePositionList) GetPosition() uint32 { return pl.currentPos }

// Next is GlassBasePositionList::next.
// Next 即 GlassBasePositionList::next。
func (pl *basePositionList) Next() bool {
	if !pl.haveStarted {
		pl.haveStarted = true
		return pl.currentPos <= pl.last
	}
	if pl.currentPos == pl.last {
		return false
	}
	pl.currentPos = pl.rd.InterpolativeNext()
	return true
}

// SkipTo is GlassBasePositionList::skip_to.
// SkipTo 即 GlassBasePositionList::skip_to。
func (pl *basePositionList) SkipTo(termpos uint32) bool {
	pl.haveStarted = true
	if termpos >= pl.last {
		if termpos == pl.last {
			pl.currentPos = pl.last
			return true
		}
		return false
	}
	for pl.currentPos < termpos {
		if pl.currentPos == pl.last {
			return false
		}
		pl.currentPos = pl.rd.InterpolativeNext()
	}
	return true
}

// OwnedPositionList is GlassPositionList: a position list holding its own
// copy of the packed data.
// OwnedPositionList 即 GlassPositionList：持有压缩数据自身副本的位置列表。
type OwnedPositionList struct {
	basePositionList
	posData []byte
}

// NewOwnedPositionList is GlassPositionList(std::string&& data).
// NewOwnedPositionList 即 GlassPositionList(std::string&& data)。
func NewOwnedPositionList(data []byte) (*OwnedPositionList, error) {
	pl := &OwnedPositionList{posData: data}
	if err := pl.setData(pl.posData); err != nil {
		return nil, err
	}
	return pl, nil
}

// RePositionList is GlassRePositionList: a position list whose data is read
// through a reusable cursor, so consecutive reads for adjacent documents do
// not descend the B-tree from the root.
// RePositionList 即 GlassRePositionList：通过可复用游标读取数据的位置列表，
// 因此连续读取相邻文档时不必从根再次向下遍历 B 树。
type RePositionList struct {
	basePositionList
	cursor *Cursor
	tag    []byte
}

// NewRePositionList is GlassRePositionList(const GlassTable*).
// NewRePositionList 即 GlassRePositionList(const GlassTable*)。
func NewRePositionList(table *Table) *RePositionList {
	return &RePositionList{cursor: table.Cursor()}
}

// AssignData is GlassRePositionList::assign_data.
// AssignData 即 GlassRePositionList::assign_data。
func (pl *RePositionList) AssignData(data []byte) error {
	// cursor.to_end(); cursor.current_tag = move(data)
	// C++ 中的 cursor.to_end(); cursor.current_tag = move(data)。
	pl.cursor.ToEnd()
	pl.tag = data
	return pl.setData(pl.tag)
}

// ReadData is GlassRePositionList::read_data.
// ReadData 即 GlassRePositionList::read_data。
func (pl *RePositionList) ReadData(did uint32, term string) error {
	tag, found, err := pl.cursor.Get(PositionKey(did, term))
	if err != nil {
		return err
	}
	if !found {
		tag = nil
	}
	pl.tag = tag
	return pl.setData(pl.tag)
}

// OpenPositionList is GlassPositionListTable::open_position_list: the packed
// position list of term in did, or (nil, nil) when there is none.
// OpenPositionList 即 GlassPositionListTable::open_position_list：返回 did
// 中 term 的压缩位置列表，不存在时返回 (nil, nil)。
func OpenPositionList(table *Table, did uint32, term string) (*OwnedPositionList, error) {
	data, found, err := table.Get(PositionKey(did, term))
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return NewOwnedPositionList(data)
}

// PositionListCount is GlassPositionListTable::positionlist_count over the
// packed data: the count is read from the header without decoding the
// interior positions.
// PositionListCount 即 GlassPositionListTable::positionlist_count 作用于
// 压缩数据：直接从头部读取数量，不解码内部位置。
func PositionListCount(data []byte) (uint32, error) {
	if len(data) == 0 {
		return 0, ErrPositionListCorrupt
	}
	r := NewReader(data)
	posLast := uint32(r.Uint())
	if r.Err() != nil {
		return 0, ErrPositionListCorrupt
	}
	if r.Pos() == r.Len() {
		return 1, nil
	}
	rd := NewBitReader(r.Rest())
	posFirst := rd.Decode(posLast)
	return rd.Decode(posLast-posFirst) + 2, nil
}

// PositionListCountFor is GlassPositionListTable::positionlist_count(did,
// term).
// PositionListCountFor 即 GlassPositionListTable::positionlist_count(did,
// term)。
func PositionListCountFor(table *Table, did uint32, term string) (uint32, error) {
	data, found, err := table.Get(PositionKey(did, term))
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	return PositionListCount(data)
}
