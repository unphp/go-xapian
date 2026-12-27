// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_postlist.cc (PostlistChunkWriter), glass_inverter.cc.
// posting-list chunk merge
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"fmt"
	"sort"
)

// plChunkSize is libxapian's CHUNKSIZE: a posting list chunk is flushed once
// its entry data reaches this many bytes (glass_postlist.cc).  The check
// happens before appending the next entry, so a non-final chunk holds at
// least plChunkSize bytes of entries and the final chunk may hold fewer.
const plChunkSize = 2000

// plChangeSet collects the posting-list changes of one commit the way
// libxapian's Inverter does: for each term the final wdf of every changed
// document (or -1 for a removed posting), plus the net term-frequency and
// collection-frequency deltas used to update the first chunk's header.
type plChangeSet struct {
	terms map[string]*plTermChanges
}

type plTermChanges struct {
	changes map[uint32]int64 // final wdf, or -1 when the posting goes away
	tfDelta int64
	cfDelta int64
}

func newPLChangeSet() *plChangeSet {
	return &plChangeSet{terms: map[string]*plTermChanges{}}
}

func (s *plChangeSet) term(name string) *plTermChanges {
	t := s.terms[name]
	if t == nil {
		t = &plTermChanges{changes: map[uint32]int64{}}
		s.terms[name] = t
	}
	return t
}

// add records a posting added by this commit (Inverter::add_posting).
func (t *plTermChanges) add(did uint32, wdf uint32) {
	t.changes[did] = int64(wdf)
	t.tfDelta++
	t.cfDelta += int64(wdf)
}

// remove records a posting removed by this commit (Inverter::remove_posting).
func (t *plTermChanges) remove(did uint32, wdf uint32) {
	t.changes[did] = -1
	t.tfDelta--
	t.cfDelta -= int64(wdf)
}

// update records a posting whose wdf changed (Inverter::update_posting).
func (t *plTermChanges) update(did uint32, oldWdf, newWdf uint32) {
	t.changes[did] = int64(newWdf)
	t.cfDelta += int64(newWdf) - int64(oldWdf)
}

// plChunk is one existing chunk of a posting list: its key, its decompressed
// tag, and the header fields (GlassPostListTable's chunk layout).
type plChunk struct {
	key      []byte
	isFirst  bool
	isDummy  bool // synthetic first chunk for a list that does not exist yet
	tf       uint32
	cf       uint64
	firstDid uint32
	lastDid  uint32
	isLast   bool
	dataOff  int    // offset of the entry data in tag
	tag      []byte // loaded lazily for continuation chunks
	loaded   bool
}

// plPiece is one output chunk of a re-flowed run of entries.
type plPiece struct {
	firstDid uint32
	lastDid  uint32
	data     []byte
}

// parseFirstChunkHeader decodes the first chunk's header: termfreq,
// collectionfreq, first did, the generic chunk header, and locates the entry
// data.
func parseFirstChunkHeader(c *plChunk) error {
	r := NewReader(c.tag)
	c.tf = uint32(r.Uint())
	c.cf = r.Uint()
	c.firstDid = uint32(r.Uint()) + 1
	c.isLast = r.Bool()
	c.lastDid = c.firstDid + uint32(r.Uint())
	if r.Err() != nil {
		return r.Err()
	}
	c.dataOff = r.Pos()
	return nil
}

// parseChunkHeader decodes the header of a continuation chunk (firstDid comes
// from the key).
func parseChunkHeader(c *plChunk) error {
	r := NewReader(c.tag)
	c.isLast = r.Bool()
	c.lastDid = c.firstDid + uint32(r.Uint())
	if r.Err() != nil {
		return r.Err()
	}
	c.dataOff = r.Pos()
	return nil
}

// readPLChunks reads the layout of term's posting list (term == "" is the
// document length list): the first chunk's tag and header, plus the keys and
// first docids of the continuation chunks.  Continuation chunk tags are read
// lazily (ensurePLChunk) only when a chunk is rewritten, so untouched chunks
// cost nothing beyond their key, as with libxapian's cursor.
func readPLChunks(w *Writer, term string, arena *[]byte) ([]plChunk, error) {
	firstKey := PostlistKey(term)
	found, err := w.find(firstKey, 1)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	tag, buf, err := w.tagAtCursorInto(*arena)
	*arena = buf
	if err != nil {
		return nil, err
	}
	first := plChunk{
		key:     append([]byte(nil), firstKey...),
		tag:     tag,
		isFirst: true,
		loaded:  true,
	}
	if err := parseFirstChunkHeader(&first); err != nil {
		return nil, err
	}
	chunks := []plChunk{first}
	for {
		nk, err := w.nextKey()
		if err != nil {
			return nil, err
		}
		if nk == nil {
			break
		}
		chunkTerm, chunkDid, ok := parsePostlistChunkKey(nk, term == "")
		if !ok || chunkTerm != term {
			break
		}
		chunks = append(chunks, plChunk{
			key:      append([]byte(nil), nk...),
			firstDid: chunkDid,
		})
	}
	return chunks, nil
}

// ensurePLChunk reads a continuation chunk's tag and header on demand.
func ensurePLChunk(w *Writer, c *plChunk, arena *[]byte) error {
	if c.loaded || c.isDummy {
		return nil
	}
	found, err := w.find(c.key, 1)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("glass: %s: posting list chunk disappeared: %x", w.name, c.key)
	}
	tag, buf, err := w.tagAtCursorInto(*arena)
	*arena = buf
	if err != nil {
		return err
	}
	c.tag = tag
	if c.isFirst {
		if err := parseFirstChunkHeader(c); err != nil {
			return err
		}
	} else {
		if err := parseChunkHeader(c); err != nil {
			return err
		}
	}
	c.loaded = true
	return nil
}

// mergeChunkStream copies a chunk's entries through the changes that belong
// to it into pieces, without decoding the chunk into memory first.  The
// chunk's entry data starts at tag[off:]; dids is the sorted list of changed
// docids for this chunk and vals[i] is the matching final wdf (-1 removes the
// posting).  New chunk data is appended to scratch, so all pieces of one
// posting-list merge share a reusable arena.  This is the streaming
// equivalent of libxapian's PostlistChunkReader + PostlistChunkWriter, with
// the varint decode inlined because it runs over every entry of every
// rewritten chunk.
func mergeChunkStream(tag []byte, off int, firstDid, lastDid uint32, dids []uint32, vals []int64, pieces []plPiece, scratch []byte) ([]plPiece, []byte, error) {
	// Fast path matching PostlistChunkWriter's raw_append shortcut: when all
	// changes append after the chunk's last entry, the existing entry data
	// is copied verbatim (no decoding) and only the new entries are encoded.
	// This is the common case while indexing.
	if off < len(tag) && len(dids) > 0 && dids[0] > lastDid {
		oldData := tag[off:]
		pieceStart := len(scratch)
		var firstOut, curOut uint32
		started := false
		if len(oldData) >= plChunkSize {
			// The old chunk is full: it is flushed unchanged, and the new
			// entries start a fresh chunk.
			pieces = append(pieces, plPiece{firstDid: firstDid, lastDid: lastDid, data: oldData})
		} else {
			scratch = append(scratch, oldData...)
			firstOut = firstDid
			curOut = lastDid
			started = true
		}
		for i := range dids {
			wdf := vals[i]
			if wdf < 0 {
				continue
			}
			did := dids[i]
			if !started {
				started = true
				firstOut = did
				pieceStart = len(scratch)
			} else if len(scratch)-pieceStart >= plChunkSize {
				pieces = append(pieces, plPiece{firstDid: firstOut, lastDid: curOut, data: scratch[pieceStart:len(scratch)]})
				pieceStart = len(scratch)
				firstOut = did
			} else {
				scratch = AppendUint(scratch, uint64(did-curOut-1))
			}
			curOut = did
			scratch = AppendUint(scratch, uint64(wdf))
		}
		if started {
			pieces = append(pieces, plPiece{firstDid: firstOut, lastDid: curOut, data: scratch[pieceStart:len(scratch)]})
		}
		return pieces, scratch, nil
	}

	// General path: walk the old entries and the changes together, emitting
	// the merged entries into scratch with libxapian's chunking rule.
	pieceStart := len(scratch)
	var firstOut, curOut uint32
	started := false

	pos := off
	end := len(tag)
	oldOK := pos < end
	var oldDid, oldWdf uint32
	if oldOK {
		oldDid = firstDid
		// First entry: wdf only (no did delta).
		c := tag[pos]
		pos++
		v := uint64(c & 0x7f)
		shift := uint(7)
		for c >= 0x80 {
			if pos >= end {
				return pieces, scratch, fmt.Errorf("%w: truncated chunk", ErrCorruptData)
			}
			c = tag[pos]
			pos++
			v |= uint64(c&0x7f) << shift
			shift += 7
		}
		oldWdf = uint32(v)
	}

	// emit appends one (did, wdf) to the current piece in scratch.
	emit := func(did, wdf uint32) {
		if !started {
			started = true
			firstOut = did
			pieceStart = len(scratch)
		} else if len(scratch)-pieceStart >= plChunkSize {
			pieces = append(pieces, plPiece{firstDid: firstOut, lastDid: curOut, data: scratch[pieceStart:len(scratch)]})
			pieceStart = len(scratch)
			firstOut = did
		} else {
			scratch = AppendUint(scratch, uint64(did-curOut-1))
		}
		curOut = did
		scratch = AppendUint(scratch, uint64(wdf))
	}

	j := 0
	nd := len(dids)
	for oldOK {
		// Changes that sort before this old entry.
		for j < nd && dids[j] < oldDid {
			if w := vals[j]; w >= 0 {
				emit(dids[j], uint32(w))
			}
			j++
		}
		if j < nd && dids[j] == oldDid {
			// Replace (or remove) this entry.
			if w := vals[j]; w >= 0 {
				emit(oldDid, uint32(w))
			}
			j++
		} else {
			emit(oldDid, oldWdf)
		}
		if pos >= end {
			break
		}
		// Next old entry: did delta then wdf.
		c := tag[pos]
		pos++
		inc := uint64(c & 0x7f)
		shift := uint(7)
		for c >= 0x80 {
			if pos >= end {
				return pieces, scratch, fmt.Errorf("%w: truncated chunk", ErrCorruptData)
			}
			c = tag[pos]
			pos++
			inc |= uint64(c&0x7f) << shift
			shift += 7
		}
		oldDid += uint32(inc) + 1
		if pos >= end {
			return pieces, scratch, fmt.Errorf("%w: truncated chunk", ErrCorruptData)
		}
		c = tag[pos]
		pos++
		v := uint64(c & 0x7f)
		shift = 7
		for c >= 0x80 {
			if pos >= end {
				return pieces, scratch, fmt.Errorf("%w: truncated chunk", ErrCorruptData)
			}
			c = tag[pos]
			pos++
			v |= uint64(c&0x7f) << shift
			shift += 7
		}
		oldWdf = uint32(v)
	}
	for ; j < nd; j++ {
		if w := vals[j]; w >= 0 {
			emit(dids[j], uint32(w))
		}
	}
	if started {
		pieces = append(pieces, plPiece{firstDid: firstOut, lastDid: curOut, data: scratch[pieceStart:len(scratch)]})
	}
	return pieces, scratch, nil
}

// reflowChunk splits entries into chunks with libxapian's rule
// (PostlistChunkWriter::append): a chunk is flushed once its entry data has
// reached limit bytes, immediately before the next entry.  limit is normally
// plChunkSize; EncodePostingList passes its own value for re-encoding tests.
func reflowChunk(entries []PostlistEntry, limit int) []plPiece {
	var pieces []plPiece
	var data []byte
	var firstDid, curDid uint32
	started := false
	for _, e := range entries {
		if !started {
			started = true
			firstDid = e.DocID
		} else if len(data) >= limit {
			pieces = append(pieces, plPiece{firstDid: firstDid, lastDid: curDid, data: data})
			data = nil
			firstDid = e.DocID
		} else {
			data = AppendUint(data, uint64(e.DocID-curDid-1))
		}
		curDid = e.DocID
		data = AppendUint(data, uint64(e.Wdf))
	}
	if started {
		pieces = append(pieces, plPiece{firstDid: firstDid, lastDid: curDid, data: data})
	}
	return pieces
}

// encodePLChunkTag builds a chunk's on-disk tag.  First chunks carry the
// termfreq/collectionfreq (zero for the document length list) and first did;
// continuation chunks carry only the generic chunk header.
func encodePLChunkTag(isFirst bool, tf uint32, cf uint64, isLast bool, firstDid, lastDid uint32, data []byte) []byte {
	var tag []byte
	if isFirst {
		tag = AppendUint(tag, uint64(tf))
		tag = AppendUint(tag, cf)
		tag = AppendUint(tag, uint64(firstDid)-1)
	}
	tag = AppendBool(tag, isLast)
	tag = AppendUint(tag, uint64(lastDid-firstDid))
	tag = append(tag, data...)
	return tag
}

// mergePostlist applies tc's changes to term's posting list (term == "" is
// the document length list), rewriting only the chunks that contain changes
// and leaving every other chunk's bytes untouched, as
// GlassPostListTable::merge_changes / merge_doclen_changes do.
func (db *DB) mergePostlist(term string, tc *plTermChanges) error {
	w := db.writers[Postlist]
	arena := w.tagArena[:0]
	chunks, err := readPLChunks(w, term, &arena)
	if err != nil {
		return err
	}

	var oldTF uint32
	var oldCF uint64
	if len(chunks) > 0 {
		oldTF, oldCF = chunks[0].tf, chunks[0].cf
	}
	newTF := int64(oldTF) + tc.tfDelta
	newCF := int64(oldCF) + tc.cfDelta
	if term != "" {
		if newTF < 0 || newCF < 0 {
			return fmt.Errorf("glass: posting list %q: corrupt frequencies", term)
		}
		if newTF == 0 {
			// All postings removed: drop the whole posting list.
			for i := range chunks {
				if chunks[i].isDummy {
					continue
				}
				if err := w.Delete(chunks[i].key); err != nil {
					return err
				}
			}
			return nil
		}
	}
	if len(chunks) == 0 {
		if tc.tfDelta == 0 && term != "" {
			return nil // nothing to do for a list that never existed
		}
		// libxapian adds a dummy first chunk (first_did = last_did = 1,
		// last-chunk flag set) before merging into a new posting list.
		chunks = []plChunk{{
			key:      PostlistKey(term),
			isFirst:  true,
			isDummy:  true,
			firstDid: 1,
			lastDid:  1,
			isLast:   true,
		}}
	}

	// Map the sorted changed docids onto the chunks: a change belongs to the
	// chunk whose range contains it (the last chunk starts at or before it).
	changes := tc.changes
	dids := make([]uint32, 0, len(changes))
	for did := range changes {
		dids = append(dids, did)
	}
	sort.Slice(dids, func(i, j int) bool { return dids[i] < dids[j] })
	vals := make([]int64, len(dids))
	for i, did := range dids {
		vals[i] = changes[did]
	}

	touched := make([]bool, len(chunks))
	segStart := make([]int, len(chunks))
	segEnd := make([]int, len(chunks))
	idx := 0
	for ci := range chunks {
		var limit uint32 = ^uint32(0)
		if ci+1 < len(chunks) {
			limit = chunks[ci+1].firstDid - 1
		}
		segStart[ci] = idx
		for idx < len(dids) && dids[idx] <= limit {
			idx++
		}
		segEnd[ci] = idx
		touched[ci] = idx > segStart[ci]
	}
	// A touched chunk's entries are needed: load its tag before any table
	// mutation invalidates the cursor/key lookups.
	for ci := range chunks {
		if touched[ci] && !chunks[ci].isDummy && !chunks[ci].loaded {
			if err := ensurePLChunk(w, &chunks[ci], &arena); err != nil {
				return err
			}
		}
	}

	// Build the final chunk list: untouched chunks are references (their
	// tags are loaded only if they must be rewritten), a touched chunk's
	// merged entries are re-flowed with the native rule.  New entry data
	// goes into the Writer's reusable scratch arena.
	type finalChunk struct {
		firstDid uint32
		lastDid  uint32
		data     []byte
		orig     int // index into chunks, or -1 when re-flowed
	}
	bound := 32
	for ci := range chunks {
		if !touched[ci] && !chunks[ci].isDummy && chunks[ci].loaded {
			continue
		}
		segLen := segEnd[ci] - segStart[ci]
		if chunks[ci].isDummy {
			bound += 16*segLen + 32
		} else if touched[ci] {
			bound += len(chunks[ci].tag) - chunks[ci].dataOff + 16*segLen + 64
		}
	}
	scratch := w.plScratch[:0]
	if cap(scratch) < bound {
		scratch = make([]byte, 0, bound)
	}
	var finals []finalChunk
	for ci := range chunks {
		if !touched[ci] {
			if !chunks[ci].isDummy {
				finals = append(finals, finalChunk{firstDid: chunks[ci].firstDid, orig: ci})
			}
			continue
		}
		segD := dids[segStart[ci]:segEnd[ci]]
		segV := vals[segStart[ci]:segEnd[ci]]
		var pieces []plPiece
		if chunks[ci].isDummy {
			// No old entries: append the changes with the same split rule.
			pieceStart := len(scratch)
			var firstOut, curOut uint32
			started := false
			for i, did := range segD {
				wdf := segV[i]
				if wdf < 0 {
					continue
				}
				if !started {
					started = true
					firstOut = did
					pieceStart = len(scratch)
				} else if len(scratch)-pieceStart >= plChunkSize {
					pieces = append(pieces, plPiece{firstDid: firstOut, lastDid: curOut, data: scratch[pieceStart:len(scratch)]})
					pieceStart = len(scratch)
					firstOut = did
				} else {
					scratch = AppendUint(scratch, uint64(did-curOut-1))
				}
				curOut = did
				scratch = AppendUint(scratch, uint64(wdf))
			}
			if started {
				pieces = append(pieces, plPiece{firstDid: firstOut, lastDid: curOut, data: scratch[pieceStart:len(scratch)]})
			}
		} else {
			pieces, scratch, err = mergeChunkStream(chunks[ci].tag, chunks[ci].dataOff, chunks[ci].firstDid, chunks[ci].lastDid, segD, segV, pieces, scratch)
			if err != nil {
				return err
			}
		}
		for _, p := range pieces {
			finals = append(finals, finalChunk{
				firstDid: p.firstDid,
				lastDid:  p.lastDid,
				data:     p.data,
				orig:     -1,
			})
		}
	}
	w.plScratch = scratch

	if len(finals) == 0 {
		for i := range chunks {
			if chunks[i].isDummy {
				continue
			}
			if err := w.Delete(chunks[i].key); err != nil {
				return err
			}
		}
		return nil
	}

	// Untouched chunks that become the first or last chunk need their tag
	// (first chunk: frequency header; last chunk: is_last flag).  Load them
	// before any old key is deleted.
	nFinal := len(finals)
	for j := range finals {
		f := &finals[j]
		if f.orig < 0 {
			continue
		}
		isLast := j == nFinal-1
		if j == 0 || (isLast && f.orig != len(chunks)-1) {
			if err := ensurePLChunk(w, &chunks[f.orig], &arena); err != nil {
				return err
			}
		}
	}

	// All chunk tags have been read; keep the arena capacity for reuse.
	w.tagArena = arena

	// Remove old chunk keys that no longer exist.
	newKeySet := make(map[string]bool, nFinal)
	for j := range finals {
		if j == 0 {
			newKeySet[string(PostlistKey(term))] = true
		} else {
			newKeySet[string(PostlistChunkKey(term, finals[j].firstDid))] = true
		}
	}
	for i := range chunks {
		if chunks[i].isDummy {
			continue
		}
		if !newKeySet[string(chunks[i].key)] {
			if err := w.Delete(chunks[i].key); err != nil {
				return err
			}
		}
	}

	// Write the new or changed chunks.  The tag is assembled in the Writer's
	// scratch buffer because Writer.Set copies it into the B-tree block.
	buildTag := func(isFirst, isLast bool, firstDid, lastDid uint32, data []byte) []byte {
		b := w.tagBuf[:0]
		if isFirst {
			tf := uint32(0)
			var cf uint64
			if term != "" {
				tf = uint32(newTF)
				cf = uint64(newCF)
			}
			b = AppendUint(b, uint64(tf))
			b = AppendUint(b, cf)
			b = AppendUint(b, uint64(firstDid)-1)
		}
		b = AppendBool(b, isLast)
		b = AppendUint(b, uint64(lastDid-firstDid))
		b = append(b, data...)
		w.tagBuf = b
		return b
	}
	for j := range finals {
		f := &finals[j]
		isLast := j == nFinal-1
		if f.orig >= 0 {
			ci := f.orig
			if j > 0 {
				if isLast == (ci == len(chunks)-1) {
					// Untouched middle chunk (or last chunk staying last):
					// its key, header and data are already on disk.
					continue
				}
				c := &chunks[ci]
				tag := buildTag(false, true, c.firstDid, c.lastDid, c.tag[c.dataOff:])
				if err := w.Set(c.key, tag); err != nil {
					return err
				}
				continue
			}
			c := &chunks[ci]
			tag := buildTag(true, isLast, c.firstDid, c.lastDid, c.tag[c.dataOff:])
			if err := w.Set(PostlistKey(term), tag); err != nil {
				return err
			}
			continue
		}
		key := PostlistChunkKey(term, f.firstDid)
		if j == 0 {
			key = PostlistKey(term)
		}
		tag := buildTag(j == 0, isLast, f.firstDid, f.lastDid, f.data)
		if err := w.Set(key, tag); err != nil {
			return err
		}
	}
	return nil
}
