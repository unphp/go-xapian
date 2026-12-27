// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_inverter.cc, glass_docdata.cc, glass_termlist.cc, glass_valuemanager.cc.
// commit path: inverter, termlist/docdata/value writes
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
)

// Commit applies every staged change and writes a new revision atomically.
//
// Index maintenance follows GlassWritableDatabase: each affected posting
// list is updated in place (only the chunks that contain changed documents
// are rewritten, with libxapian's chunk layout and 2000-byte chunk rule);
// the document length list (the posting list of the empty term) is maintained
// the same way; termlists, positions, document data and value streams are
// replaced per document; value statistics and the version statistics are
// updated.
// Commit atomically applies the staged changes (GlassDatabase::apply).
func (db *DB) Commit() (err error) {
	if db.closed {
		return ErrClosed
	}
	defer func() {
		if err != nil {
			// modifications_failed(): cancel every table and the version
			// file so a failed commit leaves no partial state behind.
			db.rollback()
		}
	}()
	return db.commit()
}

func (db *DB) commit() error {
	if db.closed {
		return ErrClosed
	}
	if !db.HasChanges() {
		// GlassDatabase::apply(): a commit with no modifications does nothing
		// — no new revision, no changeset.
		return nil
	}
	newRev := db.baseRev + 1
	for id := range db.writers {
		db.writers[id].newRev = newRev
	}
	if err := db.startChangeset(); err != nil {
		return err
	}

	// 1. Posting-list changes per term (libxapian's Inverter): for each
	// changed document its final wdf (or removal) and the net term- and
	// collection-frequency deltas for the first chunk's header.
	plChanges := newPLChangeSet()
	docLens := map[uint32]int64{} // -1 = delete
	valuesChanged := map[uint32]bool{}
	// valuesRemoved records, per slot, the documents that had a value in it
	// before this commit (deleted or replaced documents whose used slots
	// were read from the termlist table); their value may go away.
	valuesRemoved := map[uint32]map[uint32]bool{}

	// Deleted documents: their postings go.
	deletedOldLen := map[uint32]uint64{}
	replacedOldLen := map[uint32]uint64{}
	for did := range db.deleted {
		old, err := db.readDoc(did)
		if err != nil {
			continue
		}
		for _, tp := range old.terms {
			plChanges.term(tp.Term).remove(did, tp.Wdf)
		}
		deletedOldLen[did] = uint64(old.rec.DocLen)
		docLens[did] = -1
	}
	// Replaced documents: subtract old, add new.
	ids := make([]uint32, 0, len(db.docs))
	for did := range db.docs {
		ids = append(ids, did)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	// Per-document merge scratch (reused across documents).
	var tpBuf []termPosting
	var tlBuf []TermListEntry
	var posBuf []uint32
	var slotsBuf []uint32
	maxWdfByID := make([]uint32, len(ids))
	for idi, did := range ids {
		sd := db.docs[did]
		var oldTerms map[string]uint32
		if old, err := db.readDoc(did); err == nil {
			replacedOldLen[did] = uint64(old.rec.DocLen)
			if len(old.terms) > 0 {
				oldTerms = make(map[string]uint32, len(old.terms))
				for _, tp := range old.terms {
					oldTerms[tp.Term] += tp.Wdf
				}
			}
			// Old positions and values must go.
			for _, tp := range old.terms {
				if err := db.writers[Position].Delete(PositionKey(did, tp.Term)); err != nil {
					return err
				}
			}
			if tag, found, _ := db.writers[Termlist].Get(UsedSlotsKey(did)); found {
				for _, slot := range DecodeUsedSlots(tag) {
					valuesChanged[slot] = true
					if valuesRemoved[slot] == nil {
						valuesRemoved[slot] = map[uint32]bool{}
					}
					valuesRemoved[slot][did] = true
				}
			}
		}
		// Terms are merged like Xapian::Document does: a term listed twice
		// has its wdfs added and its positions concatenated.  The document's
		// term list is copied into tpBuf, sorted once, and walked group by
		// group; the scratch slices are reused between documents.
		tpBuf = append(tpBuf[:0], sd.terms...)
		sort.Slice(tpBuf, func(i, j int) bool { return tpBuf[i].Term < tpBuf[j].Term })
		tl := tlBuf[:0]
		var newLen uint32
		var maxWdf uint32
		for i := 0; i < len(tpBuf); {
			j := i + 1
			term := tpBuf[i].Term
			wdf := tpBuf[i].Wdf
			for j < len(tpBuf) && tpBuf[j].Term == term {
				wdf += tpBuf[j].Wdf
				j++
			}
			tl = append(tl, TermListEntry{Term: term, Wdf: wdf})
			newLen += wdf
			if wdf > maxWdf {
				maxWdf = wdf
			}
			pos := posBuf[:0]
			for k := i; k < j; k++ {
				pos = append(pos, tpBuf[k].Pos...)
			}
			if len(pos) > 1 {
				sort.Slice(pos, func(a, b int) bool { return pos[a] < pos[b] })
				// Drop duplicate positions.
				k := 1
				for a := 1; a < len(pos); a++ {
					if pos[a] != pos[k-1] {
						pos[k] = pos[a]
						k++
					}
				}
				pos = pos[:k]
			}
			if len(pos) > 0 {
				if err := db.writers[Position].Set(PositionKey(did, term), EncodePositions(pos)); err != nil {
					return err
				}
			}
			posBuf = pos[:0]
			i = j
		}
		maxWdfByID[idi] = maxWdf
		// Posting-list changes for this document (Inverter::replace_document):
		// terms present before and after with the same wdf are untouched;
		// a changed wdf updates the posting; old-only terms are removed and
		// new-only terms added.
		for term, oldWdf := range oldTerms {
			i := sort.Search(len(tl), func(k int) bool { return tl[k].Term >= term })
			if i < len(tl) && tl[i].Term == term {
				if tl[i].Wdf != oldWdf {
					plChanges.term(term).update(did, oldWdf, tl[i].Wdf)
				}
			} else {
				plChanges.term(term).remove(did, oldWdf)
			}
		}
		for _, e := range tl {
			if oldTerms != nil {
				if _, ok := oldTerms[e.Term]; ok {
					continue
				}
			}
			plChanges.term(e.Term).add(did, e.Wdf)
		}
		docLens[did] = int64(newLen)
		sd.rec.DocLen = newLen
		// Like GlassDocDataTable, empty document data is not stored at all
		// (a replacement with empty data deletes the entry).
		if sd.rec.Data != "" {
			if err := db.writers[Docdata].Set(DocDataKey(did), []byte(sd.rec.Data)); err != nil {
				return err
			}
		} else if err := db.writers[Docdata].Delete(DocDataKey(did)); err != nil {
			return err
		}
		if err := db.writers[Termlist].Set(TermlistKey(did), EncodeTermList(newLen, tl)); err != nil {
			return err
		}
		tlBuf = tl[:0]
		slots := slotsBuf[:0]
		for slot := range sd.rec.Values {
			slots = append(slots, slot)
			valuesChanged[slot] = true
		}
		sort.Slice(slots, func(i, j int) bool { return slots[i] < slots[j] })
		if len(slots) > 0 {
			if err := db.writers[Termlist].Set(UsedSlotsKey(did), EncodeUsedSlots(slots)); err != nil {
				return err
			}
		} else if err := db.writers[Termlist].Delete(UsedSlotsKey(did)); err != nil {
			return err
		}
		slotsBuf = slots[:0]
	}
	// Deleted documents: remove their termlist, data, used slots and
	// position lists (positions are keyed by term, so take the term list
	// from the document as it was before deletion).
	for did := range db.deleted {
		if err := db.writers[Docdata].Delete(DocDataKey(did)); err != nil {
			return err
		}
		if old, err := db.readDoc(did); err == nil {
			for _, tp := range old.terms {
				if err := db.writers[Position].Delete(PositionKey(did, tp.Term)); err != nil {
					return err
				}
			}
			for slot := range old.rec.Values {
				valuesChanged[slot] = true
				if valuesRemoved[slot] == nil {
					valuesRemoved[slot] = map[uint32]bool{}
				}
				valuesRemoved[slot][did] = true
			}
		}
		if err := db.writers[Termlist].Delete(TermlistKey(did)); err != nil {
			return err
		}
		if err := db.writers[Termlist].Delete(UsedSlotsKey(did)); err != nil {
			return err
		}
	}

	// 2. Update every affected posting list in place, rewriting only the
	// chunks that contain changed documents (GlassPostListTable::merge_changes).
	terms := make([]string, 0, len(plChanges.terms))
	for t := range plChanges.terms {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	for _, term := range terms {
		if err := db.mergePostlist(term, plChanges.terms[term]); err != nil {
			return err
		}
	}

	// 3. Document length list (GlassPostListTable::merge_doclen_changes).
	if len(docLens) > 0 {
		if err := db.mergePostlist("", &plTermChanges{changes: docLens}); err != nil {
			return err
		}
	}

	// 4. Value streams and statistics for every touched slot: a deleted or
	// replaced document's value goes (""), a staged document's value is
	// written (ValueUpdater::update, merge_changes).
	for slot := range valuesChanged {
		changes := map[uint32]string{}
		for did := range db.deleted {
			changes[did] = ""
		}
		for _, did := range ids {
			// A replaced document is updated in place (old value out, new
			// value in); a fresh one is just added.
			changes[did] = db.docs[did].rec.Values[slot]
		}
		if err := db.rebuildValueStream(slot, changes, valuesRemoved[slot]); err != nil {
			return err
		}
	}

	// 5. Spelling and synonyms.
	if len(db.spellings) > 0 {
		if err := db.applySpellings(); err != nil {
			return err
		}
	}
	if len(db.synOps) > 0 {
		if err := db.applySynonyms(); err != nil {
			return err
		}
	}
	// 6. Metadata lives in the postlist table under 00 c0 <key>.
	for k, v := range db.meta {
		if v == "" {
			if err := db.writers[Postlist].Delete(MetadataKey(k)); err != nil {
				return err
			}
		} else if err := db.writers[Postlist].Set(MetadataKey(k), []byte(v)); err != nil {
			return err
		}
	}

	// 7. Version statistics, updated exactly like GlassVersion: bounds only
	// tighten/loosen monotonically and are reset only when the last
	// document goes (GlassVersion::add_document/delete_document/check_wdf).
	v := db.version
	// GlassVersion updates: a deletion is delete_document(oldlen); a
	// replacement is delete_document(oldlen) followed by add_document(newlen);
	// an addition is add_document(newlen).  Bounds are monotone and reset
	// only when the total length drops to zero.
	deleteDoc := func(oldLen uint64) {
		v.DocCount--
		v.TotalLen -= oldLen
		if v.TotalLen == 0 {
			v.DocLenLB, v.DocLenUB, v.WdfUB = 0, 0, 0
		}
	}
	// Deletion -> delete_document(oldlen); replacement -> delete then add;
	// addition -> add.  Derived from the staged before/after state so any
	// sequence of operations in one commit matches libxapian applying them
	// one at a time.
	for did := range deletedOldLen {
		if _, readded := db.docs[did]; !readded {
			deleteDoc(deletedOldLen[did])
		}
	}
	for idx, did := range ids {
		sd := db.docs[did]
		// Deletion first, as replace_document does.
		if old, ok := replacedOldLen[did]; ok {
			deleteDoc(old)
		} else if old, ok := deletedOldLen[did]; ok {
			deleteDoc(old)
		}
		v.addDoc(sd.rec.DocLen)
		// check_wdf applies to the wdf of every (merged) term of every
		// added/replaced document, as add_document_ sees it.
		v.checkWdf(maxWdfByID[idx])
	}
	db.Cancel()
	return db.writeRevision()
}

// rollback discards every uncommitted modification (GlassWritableDatabase's
// modifications_failed): the B-trees are reopened at the last committed
// revision, the staged documents and statistics are dropped and a partially
// written changeset is removed.
func (db *DB) rollback() {
	// The changeset is buffered until finishChangeset, so dropping it is
	// enough; a stale temporary file is removed too.
	db.changes = nil
	tmp := filepath.Join(db.dir, fmt.Sprintf("changes%dtmp", db.baseRev))
	os.Remove(tmp)
	db.closeTables()
	db.version, _ = ReadVersionFile(db.dir)
	if db.version == nil {
		return
	}
	db.baseRev = db.version.Revision
	db.oldestChangeset = db.version.OldestCS
	db.docs, db.deleted, db.spellings, db.synOps, db.meta = nil, nil, nil, nil, nil
	db.openTables(false)
}

// readPostingListWriter reads a posting list through a Writer's uncommitted
// view, following continuation chunks.
func readPostingListWriter(w *Writer, term string) (*PostingList, error) {
	pl := &PostingList{}
	found, err := w.find(PostlistKey(term), 1)
	if err != nil || !found {
		return pl, err
	}
	tag, err := w.tagAtCursor()
	if err != nil {
		return nil, err
	}
	r := NewReader(tag)
	if len(tag) == 5 && tag[0] == 0 && tag[1] == 0 && tag[2] == 0 {
		return pl, nil // libxapian's empty doclen-list placeholder
	}
	pl.TermFreq = uint32(r.Uint())
	pl.CollectionFreq = r.Uint()
	firstDid := uint32(r.Uint()) + 1
	var isLast bool
	pl.Entries, isLast = decodePostlistChunk(r, firstDid, nil)
	if r.Err() != nil {
		return nil, r.Err()
	}
	// Continuation chunks are keyed term + first did; walk the keys that
	// immediately follow the first chunk and share the term.
	for !isLast {
		key, err := w.nextKey()
		if err != nil || key == nil {
			break
		}
		chunkTerm, chunkDid, ok := parsePostlistChunkKey(key, term == "")
		if !ok || chunkTerm != term {
			break
		}
		tag, err := w.tagAtCursor()
		if err != nil {
			return nil, err
		}
		r = NewReader(tag)
		pl.Entries, isLast = decodePostlistChunk(r, chunkDid, pl.Entries)
		if r.Err() != nil {
			return nil, r.Err()
		}
	}
	return pl, nil
}

// tagAtCursor returns a copy of the full tag under the write cursor.  The
// copy keeps callers that append to or mutate the returned bytes (including
// the exported Writer.Tag) from touching a block image.
func (w *Writer) tagAtCursor() ([]byte, error) {
	tag, _, err := w.tagAtCursorInto(nil)
	if err != nil || tag == nil {
		return nil, err
	}
	return append([]byte(nil), tag...), nil
}

// tagAtCursorInto returns the full tag under the write cursor.  A
// single-component, uncompressed tag in a committed block is returned as a
// view into that block (committed blocks are immutable: every modification
// copies into the dirty map); otherwise the tag bytes are appended to buf and
// the extended buffer is returned with them.  The cursor may sit on a
// continuation component (find() stops on the last item <= the key, which
// for a multi-component tag is its last component): the key is re-found so
// the tag is read from its first component, like GlassCursor::read_tag.
func (w *Writer) tagAtCursorInto(buf []byte) (tag []byte, newBuf []byte, err error) {
	if it := leafItemAt(w.stack[0].p, w.stack[0].c); !it.firstComponent() {
		if !it.hasComponentField() {
			return nil, buf, nil // the null-key entry carries no tag
		}
		found, err := w.find(it.key, 1)
		if err != nil {
			return nil, buf, err
		}
		if !found {
			return nil, buf, fmt.Errorf("glass: %s: tag of a continuation component without a first component", w.name)
		}
	}
	if it := leafItemAt(w.stack[0].p, w.stack[0].c); it.firstComponent() && it.lastComponent() && !it.compressed() {
		if _, dirty := w.dirty[w.stack[0].n]; !dirty {
			return it.chunk(), buf, nil
		}
	}
	start := len(buf)
	for {
		it := leafItemAt(w.stack[0].p, w.stack[0].c)
		buf = append(buf, it.chunk()...)
		if it.lastComponent() {
			break
		}
		if !w.nextItem() || len(w.stack) == 0 || w.stack[0].c < dirStart || w.stack[0].c >= dirEnd(w.stack[0].p) {
			return nil, buf, fmt.Errorf("glass: %s: tag continues past its key", w.name)
		}
	}
	if leafItemAt(w.stack[0].p, w.stack[0].c).compressed() {
		out, err := rawInflate(buf[start:])
		if err != nil {
			return nil, buf, err
		}
		return out, buf, nil
	}
	return buf[start:], buf, nil
}

// valueChunkKeyDid returns the docid a value chunk key starts at, or 0
// when key is not a chunk key of slot.
func valueChunkKeyDid(key []byte, slot uint32) (uint32, bool) {
	if len(key) < 3 || key[0] != 0 || key[1] != 0xd8 {
		return 0, false
	}
	r := NewReader(key)
	r.Skip(2)
	if r.Uint() != uint64(slot) || r.Err() != nil {
		return 0, false
	}
	if r.Pos() >= r.Len() {
		// The slot key itself (00 d8 <slot>), used for the statistics.
		return 0, false
	}
	return uint32(r.UintPreservingSort()), true
}

// valueChunkThreshold is GlassValueManager's CHUNK_SIZE_THRESHOLD.
const valueChunkThreshold = 2000

// valueUpdater merges a slot's staged value changes into its stream the way
// GlassValueManager::ValueUpdater does (glass_values.cc): the existing
// chunks are walked in order; chunks that contain no changed document are
// left untouched on disk, and chunks that do are re-emitted (and split at
// 2000 bytes) from the first changed document onward up to the next
// untouched chunk.  changes maps docid -> value ("" deletes the value) and
// is applied in ascending docid order.
type valueUpdater struct {
	w    *Writer
	slot uint32
	tag  []byte // chunk being accumulated
	ctag []byte // bytes of the current on-disk chunk (view or owned copy)
	// reader state over ctag
	r              *Reader
	rFirst         uint32
	rPrev          uint32
	rAtEnd         bool
	curValue       string
	prevDid        uint32
	firstDid       uint32 // docid of the chunk being replaced (0 = none yet)
	newFirstDid    uint32
	lastAllowedDid uint32
}

func (u *valueUpdater) readerNext() {
	if u.rAtEnd {
		return
	}
	if u.r == nil || u.r.Pos() >= u.r.Len() {
		u.rAtEnd = true
		return
	}
	before := u.r.Pos()
	delta := u.r.Uint()
	u.rPrev += uint32(delta) + 1
	u.curValue = u.r.Str()
	// The reader must consume at least one byte per step; a tag that does
	// not decode cleanly ends the stream rather than looping forever.
	if u.r.Err() != nil || u.r.Pos() <= before {
		u.rAtEnd = true
	}
}

// curDid/curValue is the reader's current entry.
func (u *valueUpdater) startReader(did uint32) {
	u.rFirst = did
	u.rPrev = did
	u.rAtEnd = false
	u.r = NewReader(u.ctag)
	u.curValue = u.r.Str()
	if u.r.Err() != nil || u.r.Pos() == 0 {
		u.rAtEnd = true
	}
}

func (u *valueUpdater) appendToStream(did uint32, value string) {
	if len(u.tag) == 0 {
		u.newFirstDid = did
	} else {
		u.tag = AppendUint(u.tag, uint64(did-u.prevDid-1))
	}
	u.prevDid = did
	u.tag = AppendString(u.tag, value)
	if len(u.tag) >= valueChunkThreshold {
		u.writeTag()
	}
}

// valueTrace, when set (tests only), receives a line per chunk rewrite.
var valueTrace func(string)

func (u *valueUpdater) writeTag() {
	// If the first docid has changed, delete the old entry.
	if u.firstDid != 0 && u.newFirstDid != u.firstDid {
		if valueTrace != nil {
			valueTrace(fmt.Sprintf("slot %d: DELETE chunk first=%d", u.slot, u.firstDid))
		}
		_ = u.w.Delete(ValueChunkKey(u.slot, u.firstDid))
	}
	if len(u.tag) != 0 {
		if valueTrace != nil {
			valueTrace(fmt.Sprintf("slot %d: SET chunk first=%d len=%d", u.slot, u.newFirstDid, len(u.tag)))
		}
		_ = u.w.Set(ValueChunkKey(u.slot, u.newFirstDid), u.tag)
	}
	u.firstDid = 0
	u.tag = u.tag[:0]
}

// findChunk positions the reader on the chunk that would contain did.
func (u *valueUpdater) findChunk(did uint32) error {
	u.lastAllowedDid = math.MaxUint32
	u.newFirstDid = 0
	// GlassCursor::find_entry leaves the cursor on the last entry <= the
	// search key when there is no exact match, i.e. on the chunk that
	// contains did when did is inside an existing chunk, or on whatever
	// precedes the slot's first chunk otherwise.
	_, err := u.w.FindGE(ValueChunkKey(u.slot, did))
	if err != nil {
		return err
	}
	// ValueUpdater::update takes the first docid from the entry the cursor
	// stopped on, whatever it is: when did precedes the slot's first chunk
	// that entry is not a chunk of this slot, docid_from_key yields 0 and
	// no chunk is read (the new value starts a chunk of its own).
	first, ok := valueChunkKeyDid(u.w.Key(), u.slot)
	if ok {
		u.firstDid = first
		// Read the chunk tag without copying: a committed block is
		// immutable, so a view into it stays valid until the next chunk is
		// read, and a compressed tag comes back freshly allocated.  This is
		// the hottest tag read in the commit path.
		tag, _, err := u.w.tagAtCursorInto(nil)
		if err != nil {
			return err
		}
		u.ctag = tag
		u.startReader(first)
	} else {
		u.firstDid = 0
		u.rAtEnd = true
	}
	// The next entry (if a chunk of this slot) bounds the region the current
	// reader may copy: ValueUpdater::update does this whether or not the
	// cursor stopped on a chunk, so an update for a docid below the slot's
	// first chunk still re-finds that chunk once did passes it.
	nk, err := u.w.Next()
	if err != nil {
		return err
	}
	if nf, ok := valueChunkKeyDid(nk, u.slot); ok && nf > did {
		u.lastAllowedDid = nf - 1
	}
	if valueTrace != nil {
		valueTrace(fmt.Sprintf("slot %d: findChunk(did=%d) -> first=%d lastAllowed=%d", u.slot, did, first, u.lastAllowedDid))
	}
	return nil
}

func (u *valueUpdater) update(did uint32, value string) error {
	if u.lastAllowedDid != 0 && did > u.lastAllowedDid {
		for !u.rAtEnd {
			u.appendToStream(u.rPrev, u.curValue)
			u.readerNext()
		}
		u.writeTag()
		u.lastAllowedDid = 0
	}
	if u.lastAllowedDid == 0 {
		if err := u.findChunk(did); err != nil {
			return err
		}
	}
	for !u.rAtEnd && u.rPrev < did {
		u.appendToStream(u.rPrev, u.curValue)
		u.readerNext()
	}
	if !u.rAtEnd && u.rPrev == did {
		u.readerNext()
	}
	if value != "" {
		u.appendToStream(did, value)
	}
	return nil
}

func (u *valueUpdater) finish() error {
	for !u.rAtEnd {
		u.appendToStream(u.rPrev, u.curValue)
		u.readerNext()
	}
	u.writeTag()
	return nil
}

// rebuildValueStream merges slot's staged value changes into its stream
// (GlassValueManager::merge_changes) and updates the slot's statistics.
// touched holds the docids whose value in this slot may have changed, with
// their new value ("" when the document no longer has a value in the slot).
func (db *DB) rebuildValueStream(slot uint32, changes map[uint32]string, removed map[uint32]bool) error {
	w := db.writers[Postlist]
	u := &valueUpdater{w: w, slot: slot, rAtEnd: true}
	dids := make([]uint32, 0, len(changes))
	for did := range changes {
		dids = append(dids, did)
	}
	sort.Slice(dids, func(i, j int) bool { return dids[i] < dids[j] })
	if valueTrace != nil {
		valueTrace(fmt.Sprintf("slot %d: rebuild over %d changed docs %v", slot, len(dids), dids))
	}
	for _, did := range dids {
		if err := u.update(did, changes[did]); err != nil {
			return err
		}
	}
	if err := u.finish(); err != nil {
		return err
	}
	// Statistics evolve like GlassValueManager's (add_value/remove_value):
	// the stored bounds only widen as values are added (the first value of a
	// slot that was empty sets both), removals never tighten them, and the
	// frequency follows the stream.  The frequency is maintained
	// incrementally from the changes rather than by walking the stream.
	freq := uint32(0)
	var lower, upper string
	if tag, found, _ := w.Get(ValueStatsKey(slot)); found {
		if vs, err := DecodeValueStats(tag); err == nil {
			freq, lower, upper = vs.Freq, vs.LowerBound, vs.UpperBound
		}
	}
	for _, did := range dids {
		v := changes[did]
		hadValue := removed != nil && removed[did]
		if v == "" {
			// Only a document that had a value in this slot before loses
			// one (remove_value); a document that never had one is a no-op.
			if hadValue && freq > 0 {
				freq--
			}
			continue
		}
		// A replaced document's value is removed and re-added: the bounds
		// still widen for the new value, the frequency does not change.
		if !hadValue {
			if freq == 0 {
				lower, upper = v, v
			} else {
				if v < lower {
					lower = v
				}
				if v > upper {
					upper = v
				}
			}
			freq++
		} else {
			if v < lower {
				lower = v
			}
			if v > upper {
				upper = v
			}
		}
	}
	if freq == 0 {
		return w.Delete(ValueStatsKey(slot))
	}
	return w.Set(ValueStatsKey(slot), EncodeValueStats(ValueStats{Freq: freq, LowerBound: lower, UpperBound: upper}))
}

// walkValueStream calls fn for every (docid, value) in slot's stream, in
// docid order, reading through the write view.
func (db *DB) walkValueStream(slot uint32, fn func(uint32, string)) error {
	w := db.writers[Postlist]
	exact, err := w.FindGE(ValueChunkKey(slot, 0))
	if err != nil {
		return err
	}
	if !exact {
		if _, err := w.Next(); err != nil {
			return err
		}
	}
	for {
		key := w.Key()
		if key == nil {
			return nil
		}
		first, ok := valueChunkKeyDid(key, slot)
		if !ok {
			return nil
		}
		tag, err := w.Tag()
		if err != nil {
			return err
		}
		vc, err := DecodeValueChunk(tag, first)
		if err != nil {
			return err
		}
		for _, e := range vc.Entries {
			fn(e.DocID, e.Value)
		}
		next, err := w.Next()
		if err != nil {
			return err
		}
		if next == nil {
			return nil
		}
	}
}

// applySpellings updates the spelling dictionary: the 'W' word-frequency
// entries and the prefix-compressed fragment word lists.
func (db *DB) applySpellings() error {
	w := db.writers[Spelling]
	words := map[string]uint32{}
	var oldFrags [][]byte
	// Scan the current (uncommitted) table through the write view.
	if _, err := w.FindGE(nil); err != nil {
		return err
	}
	for {
		key, err := w.Next()
		if err != nil {
			return err
		}
		if key == nil {
			break
		}
		if len(key) > 1 && key[0] == 'W' {
			tag, err := w.Tag()
			if err != nil {
				return err
			}
			words[string(key[1:])] = uint32(NewReader(tag).UintLast())
		} else if len(key) > 0 && key[0] != 'W' {
			oldFrags = append(oldFrags, append([]byte(nil), key...))
		}
	}
	var maxFreq uint32
	for word, d := range db.spellings {
		if len(word) <= 1 {
			// GlassSpellingTable::add_word/remove_word ignore words of
			// at most one character.
			continue
		}
		nf := int64(words[word]) + d
		if nf <= 0 {
			delete(words, word)
			if err := w.Delete([]byte("W" + word)); err != nil {
				return err
			}
			continue
		}
		words[word] = uint32(nf)
	}
	for _, f := range words {
		if f > maxFreq {
			maxFreq = f
		}
	}
	sorted := make([]string, 0, len(words))
	for word := range words {
		sorted = append(sorted, word)
	}
	sort.Strings(sorted)
	for _, word := range sorted {
		if err := w.Set([]byte("W"+word), AppendUintLast(nil, uint64(words[word]))); err != nil {
			return err
		}
	}
	frags := map[string][]string{}
	for _, word := range sorted {
		if len(word) <= 1 {
			continue
		}
		for frag := range spellingWordFragments(word) {
			frags[frag] = append(frags[frag], word)
		}
	}
	for _, k := range oldFrags {
		if _, keep := frags[string(k)]; !keep {
			if err := w.Delete(k); err != nil {
				return err
			}
		}
	}
	for frag, ws := range frags {
		if err := w.Set([]byte(frag), EncodeSpellingWords(ws)); err != nil {
			return err
		}
	}
	db.version.SpellUB = maxFreq
	return nil
}

// spellingWordFragments returns the glass spelling-table fragment keys of a
// word (glass_spelling.cc toggle_word).
func spellingWordFragments(word string) map[string]struct{} {
	out := map[string]struct{}{}
	n := len(word)
	out["H"+word[:2]] = struct{}{}
	out["T"+word[n-2:]] = struct{}{}
	if n <= 4 {
		out["B"+word[:1]+word[n-1:]] = struct{}{}
	}
	if n > 2 {
		for s := 0; s <= n-3; s++ {
			out["M"+word[s:s+3]] = struct{}{}
		}
	}
	return out
}

// applySynonyms applies staged synonym operations.
func (db *DB) applySynonyms() error {
	w := db.writers[Synonym]
	sets := map[string]map[string]bool{}
	load := func(term string) map[string]bool {
		if s, ok := sets[term]; ok {
			return s
		}
		s := map[string]bool{}
		if tag, found, _ := w.Get([]byte(term)); found {
			for _, syn := range DecodeSynonyms(tag) {
				s[syn] = true
			}
		}
		sets[term] = s
		return s
	}
	for _, op := range db.synOps {
		s := load(op.term)
		switch op.kind {
		case 'a':
			s[op.syn] = true
		case 'r':
			delete(s, op.syn)
		case 'c':
			for k := range s {
				delete(s, k)
			}
		}
	}
	for term, s := range sets {
		if len(s) == 0 {
			if err := w.Delete([]byte(term)); err != nil {
				return err
			}
			continue
		}
		list := make([]string, 0, len(s))
		for syn := range s {
			list = append(list, syn)
		}
		sort.Strings(list)
		if err := w.Set([]byte(term), EncodeSynonyms(list)); err != nil {
			return err
		}
	}
	return nil
}

// nonLazyTables are the tables libxapian creates eagerly: their files exist
// even while the table is empty.  The other four are created on first use.
var nonLazyTables = [...]int{Postlist, Termlist}

// ensureTableFile makes sure a table's file exists when the table is empty
// (the non-lazy tables always have a file, even a zero-byte one).
func ensureTableFile(dir string, id int) error {
	path := filepath.Join(dir, TableFiles[id]+".glass")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// writeInitialVersion writes the revision-0 version file and the files of
// the tables libxapian creates eagerly, so DB_CREATE leaves a database that
// libxapian can open before the first commit.
func (db *DB) writeInitialVersion() error {
	for _, id := range nonLazyTables {
		if err := ensureTableFile(db.dir, id); err != nil {
			return err
		}
	}
	data := db.version.Serialise()
	tmp := filepath.Join(db.dir, "v.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if f, err := os.Open(tmp); err == nil {
		f.Sync()
		f.Close()
	}
	if err := os.Rename(tmp, filepath.Join(db.dir, "iamglass")); err != nil {
		return err
	}
	if d, err := os.Open(db.dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// writeRevision commits the tables and installs the new version file.
func (db *DB) writeRevision() error {
	newRev := db.baseRev + 1
	for id := range db.writers {
		db.writers[id].newRev = newRev
	}
	roots := [NumTables]RootInfo{}
	for id, w := range db.writers {
		r, written, err := w.Commit(newRev)
		if err != nil {
			return fmt.Errorf("commit %s: %w", TableFiles[id], err)
		}
		roots[id] = r
		for _, wb := range written {
			db.recordBlock(id, wb.n, wb.data)
		}
	}
	v := db.version
	v.Revision = newRev
	v.Roots = roots
	data := v.Serialise()
	// Write table files durably, then the version file atomically.
	for _, w := range db.writers {
		if w.f == nil {
			continue // empty table, no file yet
		}
		if err := w.f.Sync(); err != nil {
			return err
		}
	}
	// libxapian creates a table file only once a lazy table has content,
	// but the non-lazy tables (postlist, termlist) always have a file, even
	// when empty; make sure one exists for databases created before this was
	// enforced on creation.
	for _, id := range nonLazyTables {
		if roots[id].FakeRoot {
			if err := ensureTableFile(db.dir, id); err != nil {
				return err
			}
		}
	}
	tmp := filepath.Join(db.dir, "v.tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if f, err := os.Open(tmp); err == nil {
		f.Sync()
		f.Close()
	}
	if err := os.Rename(tmp, filepath.Join(db.dir, "iamglass")); err != nil {
		return err
	}
	db.recordVersion(newRev, data)
	if err := db.finishChangeset(); err != nil {
		return err
	}
	if d, err := os.Open(db.dir); err == nil {
		d.Sync()
		d.Close()
	}
	db.baseRev = newRev
	return nil
}

// SetValueTrace installs a diagnostic hook for the value-stream updater
// (tests and verification tools only; nil disables it).
func SetValueTrace(fn func(string)) { valueTrace = fn }
