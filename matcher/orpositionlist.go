// Copyright (C) 2007,2008,2009,2010,2011,2017,2018,2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: matcher/orpositionlist.{h,cc} (OrPositionList:
// the union of several position lists in ascending order) and
// matcher/orpospostlist.{h,cc} (OrPosPostList).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：matcher/orpositionlist.{h,cc}（OrPositionList：按升序给出多个位置列表的并集）以及 matcher/orpospostlist.{h,cc}（OrPosPostList）。

package matcher

// OrPositionList is class OrPositionList: a PositionList giving the union
// of the position lists gathered from a PostList.
// OrPositionList 即 OrPositionList 类：一个 PositionList，给出从某个 PostList 收集到的位置列表的并集。
type OrPositionList struct {
	pls     []PositionList
	current []uint32
	// currentPos is current_pos; termposNone stands for termpos(-1).
	// currentPos 即 current_pos；termposNone 表示 termpos(-1)。
	currentPos uint32
}

const termposNone = ^uint32(0)

// Gather is OrPositionList::gather: collect the child lists' positions.  A
// single child is returned directly instead of this list.
// Gather 即 OrPositionList::gather：收集各子列表的位置。只有一个子列表时直接返回该子列表，而不是返回本列表。
func (o *OrPositionList) Gather(pl PostList) (PositionList, error) {
	o.pls = o.pls[:0]
	o.current = o.current[:0]
	if err := pl.GatherPositionLists(o); err != nil {
		return nil, err
	}
	if len(o.pls) == 1 {
		return o.pls[0], nil
	}
	return o, nil
}

// AddPoslist is OrPositionList::add_poslist.
// AddPoslist 即 OrPositionList::add_poslist。
func (o *OrPositionList) AddPoslist(poslist PositionList) error {
	if poslist != nil {
		o.pls = append(o.pls, poslist)
	}
	return nil
}

// GetApproxSize is OrPositionList::get_approx_size.
// GetApproxSize 即 OrPositionList::get_approx_size。
func (o *OrPositionList) GetApproxSize() uint32 {
	var size uint32
	for _, pl := range o.pls {
		size += pl.GetApproxSize()
	}
	return size
}

// Back is OrPositionList::back.
// Back 即 OrPositionList::back。
func (o *OrPositionList) Back() uint32 {
	var result uint32
	for _, pl := range o.pls {
		if b := pl.Back(); b > result {
			result = b
		}
	}
	return result
}

// GetPosition is OrPositionList::get_position.
// GetPosition 即 OrPositionList::get_position。
func (o *OrPositionList) GetPosition() uint32 { return o.currentPos }

// Next is OrPositionList::next: the smallest position among the children's
// current positions, advancing those that were consumed.
// Next 即 OrPositionList::next：取各子列表当前位置中的最小值，并推进那些已被消费的子列表。
func (o *OrPositionList) Next() bool {
	first := len(o.current) == 0
	if first {
		o.current = make([]uint32, len(o.pls))
	}
	oldPos := o.currentPos
	o.currentPos = termposNone
	j := 0
	for i := 0; i < len(o.pls); i++ {
		pl := o.pls[i]
		var pos uint32
		if first || o.current[i] <= oldPos {
			if !pl.Next() {
				continue
			}
			pos = pl.GetPosition()
		} else {
			pos = o.current[i]
		}
		if pos < o.currentPos {
			o.currentPos = pos
		}
		o.current[j] = pos
		if i != j {
			o.pls[j] = o.pls[i]
		}
		j++
	}
	o.pls = o.pls[:j]
	return j != 0
}

// SkipTo is OrPositionList::skip_to.
// SkipTo 即 OrPositionList::skip_to。
func (o *OrPositionList) SkipTo(termpos uint32) bool {
	first := len(o.current) == 0
	if !first && termpos <= o.currentPos {
		return true
	}
	if first {
		o.current = make([]uint32, len(o.pls))
	}
	o.currentPos = termposNone
	j := 0
	for i := 0; i < len(o.pls); i++ {
		pl := o.pls[i]
		var pos uint32
		if first || termpos > o.current[i] {
			if !pl.SkipTo(termpos) {
				continue
			}
			pos = pl.GetPosition()
		} else {
			pos = o.current[i]
		}
		if pos < o.currentPos {
			o.currentPos = pos
		}
		o.current[j] = pos
		if i != j {
			o.pls[j] = o.pls[i]
		}
		j++
	}
	o.pls = o.pls[:j]
	return j != 0
}

// OrPosPostList is class OrPosPostList: gives an OrPositionList from the
// child's gathered position lists.
// OrPosPostList 即 OrPosPostList 类：由子列表收集到的位置列表给出一个 OrPositionList。
type OrPosPostList struct {
	WrapperPostList
	positionList OrPositionList
}

// NewOrPosPostList is OrPosPostList(pl).
// NewOrPosPostList 即 OrPosPostList(pl)。
func NewOrPosPostList(pl PostList) *OrPosPostList {
	return &OrPosPostList{WrapperPostList: WrapperPostList{Pl: pl}}
}

// ReadPositionList is OrPosPostList::read_position_list.
// ReadPositionList 即 OrPosPostList::read_position_list。
func (o *OrPosPostList) ReadPositionList() (PositionList, error) {
	return o.positionList.Gather(o.Pl)
}

// Description is OrPosPostList::get_description.
// Description 即 OrPosPostList::get_description。
func (o *OrPosPostList) Description() string {
	return "OrPosPostList(" + o.Pl.Description() + ")"
}
