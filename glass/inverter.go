// Copyright (C) 2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2019,2021,2024 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_inverter.h and
// glass_inverter.cc (class Inverter and Inverter::PostingChanges: the
// pending changes to posting lists, position lists and document lengths
// that commit() flushes into the tables).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import "sort"

// DeletedPosting is DELETED_POSTING: a wdf marking a removed posting.
const DeletedPosting = ^uint32(0)

// PostingChanges is Inverter::PostingChanges: the changes to one term's
// posting list.  tfDelta / cfDelta are unsigned and wrap, as in the native
// code (UNSIGNED_OVERFLOW_OK); plChanges holds each changed document's new
// wdf, or DeletedPosting when its posting is removed.
type PostingChanges struct {
	tfDelta   int64
	cfDelta   int64
	plChanges map[uint32]uint32
}

func newPostingChangesAdd(did, wdf uint32) *PostingChanges {
	return &PostingChanges{tfDelta: 1, cfDelta: int64(wdf), plChanges: map[uint32]uint32{did: wdf}}
}

func newPostingChangesRemove(did, wdf uint32) *PostingChanges {
	return &PostingChanges{tfDelta: -1, cfDelta: -int64(wdf), plChanges: map[uint32]uint32{did: DeletedPosting}}
}

func newPostingChangesUpdate(did, oldWdf, newWdf uint32) *PostingChanges {
	return &PostingChanges{cfDelta: int64(newWdf) - int64(oldWdf), plChanges: map[uint32]uint32{did: newWdf}}
}

// addPosting is PostingChanges::add_posting.
func (p *PostingChanges) addPosting(did, wdf uint32) {
	p.tfDelta++
	p.cfDelta += int64(wdf)
	p.plChanges[did] = wdf
}

// removePosting is PostingChanges::remove_posting.
func (p *PostingChanges) removePosting(did, wdf uint32) {
	p.tfDelta--
	p.cfDelta -= int64(wdf)
	p.plChanges[did] = DeletedPosting
}

// updatePosting is PostingChanges::update_posting.
func (p *PostingChanges) updatePosting(did, oldWdf, newWdf uint32) {
	p.cfDelta += int64(newWdf) - int64(oldWdf)
	p.plChanges[did] = newWdf
}

// sortedDids returns the changed docids in ascending order (std::map order).
func (p *PostingChanges) sortedDids() []uint32 {
	dids := make([]uint32, 0, len(p.plChanges))
	for did := range p.plChanges {
		dids = append(dids, did)
	}
	sort.Slice(dids, func(i, j int) bool { return dids[i] < dids[j] })
	return dids
}

// Inverter is class Inverter.
type Inverter struct {
	// postlistChanges is postlist_changes (a std::map, iterated in term
	// order by sortedTerms).
	postlistChanges map[string]*PostingChanges
	// hasPositionsCache is has_positions_cache (-1 unknown, 0 no, 1 yes).
	hasPositionsCache int
	// posChanges is pos_changes: term → docid → packed position list.
	posChanges map[string]map[uint32]string
	// DoclenChanges is doclen_changes (public in the native class).
	DoclenChanges map[uint32]uint32
}

// NewInverter returns an empty inverter.
func NewInverter() *Inverter {
	return &Inverter{
		postlistChanges:   map[string]*PostingChanges{},
		hasPositionsCache: -1,
		posChanges:        map[string]map[uint32]string{},
		DoclenChanges:     map[uint32]uint32{},
	}
}

// AddPosting is Inverter::add_posting.
func (inv *Inverter) AddPosting(did uint32, term string, wdf uint32) {
	if c, ok := inv.postlistChanges[term]; ok {
		c.addPosting(did, wdf)
	} else {
		inv.postlistChanges[term] = newPostingChangesAdd(did, wdf)
	}
}

// RemovePosting is Inverter::remove_posting.
func (inv *Inverter) RemovePosting(did uint32, term string, wdf uint32) {
	if c, ok := inv.postlistChanges[term]; ok {
		c.removePosting(did, wdf)
	} else {
		inv.postlistChanges[term] = newPostingChangesRemove(did, wdf)
	}
}

// UpdatePosting is Inverter::update_posting.
func (inv *Inverter) UpdatePosting(did uint32, term string, oldWdf, newWdf uint32) {
	if c, ok := inv.postlistChanges[term]; ok {
		c.updatePosting(did, oldWdf, newWdf)
	} else {
		inv.postlistChanges[term] = newPostingChangesUpdate(did, oldWdf, newWdf)
	}
}

// storePositions is Inverter::store_positions.  positionTable is nil when
// modifying is false (a freshly added document needs no comparison).
func (inv *Inverter) storePositions(positionTable plTable, did uint32, term string, posvec []uint32, modifying bool) error {
	s := EncodePositions(posvec)
	if modifying && inv.hasPositionsCache != 0 {
		inv.hasPositionsCache = -1
		if len(s) != 0 {
			inv.hasPositionsCache = 1
		}
		if m, ok := inv.posChanges[term]; ok {
			if old, ok := m[did]; ok {
				m[did] = string(s)
				_ = old
				return nil
			}
		}
		oldTag, found, err := positionTable.Get(PositionKey(did, term))
		if err != nil {
			return err
		}
		if found && string(s) == string(oldTag) {
			return nil
		}
	} else if len(s) != 0 {
		inv.hasPositionsCache = 1
	}
	inv.setPositionlist(did, term, s)
	return nil
}

// SetPositionlist is Inverter::set_positionlist(position_table, did, term,
// term_it, modifying): the term's positions (empty = none).
func (inv *Inverter) SetPositionlist(positionTable plTable, did uint32, term string, posvec []uint32, modifying bool) error {
	if len(posvec) != 0 {
		return inv.storePositions(positionTable, did, term, posvec, modifying)
	}
	if modifying {
		inv.DeletePositionlist(did, term)
	}
	return nil
}

// setPositionlist is Inverter::set_positionlist(did, term, s).
func (inv *Inverter) setPositionlist(did uint32, term string, s []byte) {
	if len(s) == 0 {
		inv.hasPositionsCache = -1
	} else {
		inv.hasPositionsCache = 1
	}
	m, ok := inv.posChanges[term]
	if !ok {
		m = map[uint32]string{}
		inv.posChanges[term] = m
	}
	m[did] = string(s)
}

// DeletePositionlist is Inverter::delete_positionlist.
func (inv *Inverter) DeletePositionlist(did uint32, term string) {
	inv.setPositionlist(did, term, nil)
}

// GetPositionlist is Inverter::get_positionlist.
func (inv *Inverter) GetPositionlist(did uint32, term string) (string, bool) {
	if m, ok := inv.posChanges[term]; ok {
		if s, ok := m[did]; ok {
			return s, true
		}
	}
	return "", false
}

// HasPositions is Inverter::has_positions.
func (inv *Inverter) HasPositions(positionTable *Writer) (bool, error) {
	if inv.hasPositionsCache < 0 {
		changes := 0
		for _, m := range inv.posChanges {
			for _, s := range m {
				if len(s) != 0 {
					return true, nil
				}
				changes++
			}
		}
		count, err := positionTable.EntryCount()
		if err != nil {
			return false, err
		}
		inv.hasPositionsCache = b2i(uint32(changes) != count)
	}
	return inv.hasPositionsCache != 0, nil
}

// Clear is Inverter::clear.
func (inv *Inverter) Clear() {
	inv.DoclenChanges = map[uint32]uint32{}
	inv.postlistChanges = map[string]*PostingChanges{}
	inv.posChanges = map[string]map[uint32]string{}
	inv.hasPositionsCache = -1
}

// SetDoclength is Inverter::set_doclength.
func (inv *Inverter) SetDoclength(did, doclen uint32, add bool) {
	_ = add // the native assertion only
	inv.DoclenChanges[did] = doclen
}

// DeleteDoclength is Inverter::delete_doclength.
func (inv *Inverter) DeleteDoclength(did uint32) {
	inv.DoclenChanges[did] = DeletedPosting
}

// GetDoclength is Inverter::get_doclength.
func (inv *Inverter) GetDoclength(did uint32) (uint32, bool) {
	l, ok := inv.DoclenChanges[did]
	if !ok {
		return 0, false
	}
	if l == DeletedPosting {
		// Xapian::DocNotFoundError
		return 0, false
	}
	return l, true
}

// FlushDoclengths is Inverter::flush_doclengths.
func (inv *Inverter) FlushDoclengths(table plTable) error {
	if err := mergeDoclenChanges(table, inv.DoclenChanges); err != nil {
		return err
	}
	inv.DoclenChanges = map[uint32]uint32{}
	return nil
}

// FlushPostList is Inverter::flush_post_list.
func (inv *Inverter) FlushPostList(table plTable, term string) error {
	c, ok := inv.postlistChanges[term]
	if !ok {
		return nil
	}
	if err := mergeChanges(table, term, c); err != nil {
		return err
	}
	delete(inv.postlistChanges, term)
	return nil
}

// sortedTerms returns the changed terms in ascending order.
func (inv *Inverter) sortedTerms() []string {
	terms := make([]string, 0, len(inv.postlistChanges))
	for t := range inv.postlistChanges {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	return terms
}

// FlushAllPostLists is Inverter::flush_all_post_lists.
func (inv *Inverter) FlushAllPostLists(table plTable) error {
	for _, term := range inv.sortedTerms() {
		if err := mergeChanges(table, term, inv.postlistChanges[term]); err != nil {
			return err
		}
	}
	inv.postlistChanges = map[string]*PostingChanges{}
	return nil
}

// FlushPostLists is Inverter::flush_post_lists(pfx): flush the changed terms
// with the given prefix.
func (inv *Inverter) FlushPostLists(table plTable, pfx string) error {
	if pfx == "" {
		return inv.FlushAllPostLists(table)
	}
	for _, term := range inv.sortedTerms() {
		if len(term) >= len(pfx) && term[:len(pfx)] == pfx {
			if err := mergeChanges(table, term, inv.postlistChanges[term]); err != nil {
				return err
			}
			delete(inv.postlistChanges, term)
		}
	}
	return nil
}

// Flush is Inverter::flush.
func (inv *Inverter) Flush(table plTable) error {
	if err := inv.FlushDoclengths(table); err != nil {
		return err
	}
	return inv.FlushAllPostLists(table)
}

// FlushPosLists is Inverter::flush_pos_lists.
func (inv *Inverter) FlushPosLists(table plTable) error {
	terms := make([]string, 0, len(inv.posChanges))
	for term := range inv.posChanges {
		terms = append(terms, term)
	}
	sort.Strings(terms)
	for _, term := range terms {
		// std::map order: term, then docid.
		dids := make([]uint32, 0, len(inv.posChanges[term]))
		for did := range inv.posChanges[term] {
			dids = append(dids, did)
		}
		sort.Slice(dids, func(i, j int) bool { return dids[i] < dids[j] })
		for _, did := range dids {
			s := inv.posChanges[term][did]
			if len(s) != 0 {
				if err := table.Set(PositionKey(did, term), []byte(s)); err != nil {
					return err
				}
			} else if err := table.Delete(PositionKey(did, term)); err != nil {
				return err
			}
		}
	}
	inv.posChanges = map[string]map[uint32]string{}
	inv.hasPositionsCache = -1
	return nil
}

// GetDeltas is Inverter::get_deltas.
func (inv *Inverter) GetDeltas(term string) (tfDelta, cfDelta int64, ok bool) {
	c, ok := inv.postlistChanges[term]
	if !ok {
		return 0, 0, false
	}
	return c.tfDelta, c.cfDelta, true
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
