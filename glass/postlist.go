// Copyright (C) 1999,2000,2001 BrightStation PLC
// Copyright (C) 2002 Ananova Ltd
// Copyright (C) 2002-2024 Olly Betts
// Copyright (C) 2007,2009 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_postlist.h,
// backends/glass/glass_postlist.cc (read side: GlassPostList,
// GlassPostListTable::get_freqs/get_doclength/document_exists/
// get_used_docid_range).  The write side (merge_changes,
// PostlistChunkWriter, get_chunk) is ported in writer.go and postlist_merge.go.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"errors"
	"fmt"
	"sync/atomic"
)

// ErrPostlistDataRanOut is report_read_error(nullptr): the tag ended early.
var ErrPostlistDataRanOut = errors.New("glass: Data ran out unexpectedly when reading posting list")

// ErrPostlistValueTooLarge is report_read_error(pos): a varint did not fit.
var ErrPostlistValueTooLarge = errors.New("glass: Value in posting list too large")

// GlassMaxDocID is GLASS_MAX_DOCID, the largest document id glass can store.
const GlassMaxDocID = ^uint32(0)

// reportReadError mirrors report_read_error.  The Reader reports a single
// CorruptError for both native cases ("data ran out" and "value too large");
// its message says which.
func reportReadError(r *Reader) error {
	if err := r.Err(); err != nil {
		return err
	}
	return ErrPostlistDataRanOut
}

func postlistCorrupt(term string, msg string) error {
	return fmt.Errorf("glass: %w: Unexpected end of posting list for '%s' (%s)", ErrCorrupt, term, msg)
}

// getTermFromKey reads a term from a postlist key
// (get_term_from_key: unpack_string_preserving_sort).
func getTermFromKey(key []byte, pos *int) (string, bool) {
	r := NewReader(key[*pos:])
	term := r.StringPreservingSort()
	if r.Err() != nil {
		return "", false
	}
	*pos += r.Pos()
	return term, true
}

// checkTermInKeyLite reports whether the key at *pos belongs to the postlist
// of term (check_term_in_key_lite).  The empty term is the doclen list,
// keyed "\0\xe0".
func checkTermInKeyLite(key []byte, pos *int, term string) bool {
	termInKey := ""
	if len(key)-*pos >= 2 && key[*pos] == 0 && key[*pos+1] == 0xe0 {
		*pos += 2
	} else {
		var ok bool
		if termInKey, ok = getTermFromKey(key, pos); !ok {
			return false
		}
	}
	// This should only fail if the postlist doesn't exist at all.
	return termInKey == term
}

func checkTermInKey(key []byte, pos *int, term string) bool {
	if *pos == len(key) {
		return false
	}
	return checkTermInKeyLite(key, pos, term)
}

// PostList is the posting list of one term in a glass postlist table
// (class GlassPostList : public LeafPostList).
//
// The format of a postlist is:
//
//	Split into chunks.  Key for first chunk is the termname (encoded as
//	length : name).  Key for subsequent chunks is the same, followed by the
//	document ID of the first document in the chunk (encoded as length of
//	representation in first byte, and then docid).
//
//	A chunk (except for the first chunk) contains:
//
//	1)  bool - true if this is the last chunk.
//	2)  difference between final docid in chunk and first docid.
//	3)  wdf for the first item.
//	4)  increment in docid to next item, followed by wdf for the item.
//	5)  (4) repeatedly.
//
//	The first chunk begins with the number of entries, the collection
//	frequency, then the docid of the first document, then has the header of a
//	standard chunk.
//
// A PostList owns one B-tree cursor; it is not safe for concurrent use.
type PostList struct {
	// postlist is the table being read (this_db->postlist_table); positions
	// is this_db->position_table, used by ReadPositionList.
	postlist  *Table
	positions *Table

	// positionList is the reusable position list
	// (GlassPostList::positionlist), created lazily by ReadPositionList.
	positionList *RePositionList
	// allDocsMode marks the doclen list used as GlassAllDocsPostList: term
	// frequency forced to the document count, wdf 1 and no positions.
	allDocsMode bool

	term     string
	termfreq uint32
	collfreq uint32

	// haveStarted is whether we've started reading the list yet.
	haveStarted bool
	// isLastChunk is true if this is the last chunk.
	isLastChunk bool
	// isAtEnd is whether we've run off the end of the list yet.
	isAtEnd bool
	// allDocs is true for the PostList of the doc lengths (term ""), which
	// is keyed "\0\xe0" instead of by term.
	allDocs bool

	cursor *Cursor

	// tag is the current chunk's tag; pos is the position of iteration
	// through it (pos == len(tag) is the native pos == end).
	tag []byte
	// owned: opened for the match in progress (Table.BeginMatch); pooled:
	// sitting in postListPool.
	owned  bool
	pooled bool
	// gen changes each time the list is recycled to the pool (a registration
	// of it made before is stale).
	gen uint32
	// tagBuf is the storage behind tag (reused by TagAppend).
	tagBuf []byte
	pos    int

	firstDidInChunk uint32
	lastDidInChunk  uint32

	did uint32
	wdf uint32

	wdfUpperBound uint32
	// err is the first read error (native code throws DatabaseCorruptError
	// or DatabaseModifiedError from the same places); once set the list is
	// at end.
	err error
}

// newPostList is GlassPostList::GlassPostList(this_db, term, keep_reference)
// followed by init().  The cursor is created on the postlist table.
func newPostList(postlist, positions *Table, term string, cursor *Cursor, owned bool) *PostList {
	var pl *PostList
	select {
	case pl = <-postListPool:
		// Reset every field except gen and tagBuf.  gen must not be written:
		// another match's EndMatch may load it atomically to notice that the
		// list was recycled (registrations of the previous incarnation are
		// stale).
		tagBuf := pl.tagBuf[:0]
		pl.postlist = nil
		pl.positions = nil
		pl.positionList = nil
		pl.allDocsMode = false
		pl.term = ""
		pl.termfreq = 0
		pl.collfreq = 0
		pl.haveStarted = false
		pl.isLastChunk = false
		pl.isAtEnd = false
		pl.allDocs = false
		pl.cursor = nil
		pl.tag = nil
		pl.owned = false
		pl.pooled = false
		pl.tagBuf = tagBuf
		pl.pos = 0
		pl.firstDidInChunk = 0
		pl.lastDidInChunk = 0
		pl.did = 0
		pl.wdf = 0
		pl.wdfUpperBound = 0
		pl.err = nil
	default:
		pl = &PostList{}
	}
	pl.pooled = false
	pl.postlist = postlist
	pl.positions = positions
	pl.term = term
	pl.allDocs = term == ""
	pl.cursor = cursor
	if owned && postlist.matchPls != nil {
		// Owned by the match in progress (see BeginMatch).
		postlist.matchPls = append(postlist.matchPls, plRef{pl: pl, gen: pl.gen})
		pl.owned = true
	}
	pl.init()
	return pl
}

// OpenPostList opens the posting list of term (GlassDatabase::open_post_list
// for a term that exists; a missing term yields a list that is at_end with
// termfreq 0, exactly as GlassPostList::init does).
func OpenPostList(postlist, positions *Table, term string) *PostList {
	return newPostList(postlist, positions, term, postlist.Cursor(), true)
}

// OpenPostListPersistent opens a posting list that outlives the match in
// progress (the database's doclength list, GlassDatabase::doclen_pls): it is
// not owned by the match tree, so EndMatch neither releases nor recycles it.
func OpenPostListPersistent(postlist, positions *Table, term string) *PostList {
	return newPostList(postlist, positions, term, postlist.Cursor(), false)
}

// init positions the list on the first entry of the first chunk
// (GlassPostList::init).
func (pl *PostList) init() {
	key := PostlistKey(pl.term)
	exact, err := pl.cursor.FindGE(key)
	if err != nil {
		panic(err)
	}
	if !exact {
		// postlist for term not found
		pl.termfreq = 0
		pl.collfreq = 0
		pl.isAtEnd = true
		pl.tag = nil
		pl.pos = 0
		pl.firstDidInChunk = 0
		pl.lastDidInChunk = 0
		pl.wdfUpperBound = 0
		// At end from the start: the cursor's buffer is not needed
		// (~GlassPostList of an absent term).
		pl.releaseCursor()
		return
	}
	tag, err := pl.cursor.TagAppend(pl.tagBuf[:0])
	if err != nil {
		panic(err)
	}
	pl.tag = tag
	pl.tagBuf = tag
	pl.pos = 0

	pl.did = pl.readStartOfFirstChunk(&pl.termfreq, &pl.collfreq)
	pl.firstDidInChunk = pl.did
	pl.lastDidInChunk = pl.readStartOfChunk(pl.firstDidInChunk, &pl.isLastChunk)
	pl.readWDF(&pl.wdf)
	// This works even if there's only one entry (when wdf == collfreq)
	// or when collfreq is 0 (=> wdf is 0 too).  However it if this is
	// a doclen list (term.empty()) then collfreq is 0 and "wdf" is the
	// length of the first document.  We don't use wdf_upper_bound in
	// this case so just set it to 0 and avoid unsigned overflow.
	if pl.term == "" {
		pl.wdfUpperBound = 0
	} else {
		pl.wdfUpperBound = maxUint32(pl.collfreq-pl.wdf, pl.wdf)
	}
}

// readStartOfFirstChunk reads the term frequency, collection frequency and
// the first docid of the first chunk (read_start_of_first_chunk).  A nil
// pointer is not filled in.
func (pl *PostList) readStartOfFirstChunk(termfreq, collfreq *uint32) uint32 {
	ReadFreqs(pl.tag, &pl.pos, termfreq, collfreq)
	r := NewReader(pl.tag[pl.pos:])
	did := uint32(r.Uint())
	if r.Err() != nil {
		pl.readError(r)
	}
	pl.pos += r.Pos()
	return did + 1
}

// readStartOfChunk reads the is-last flag and the last docid of a chunk
// (read_start_of_chunk).
func (pl *PostList) readStartOfChunk(firstDidInChunk uint32, isLastChunk *bool) uint32 {
	r := NewReader(pl.tag[pl.pos:])
	*isLastChunk = r.Bool()
	increaseToLast := uint32(r.Uint())
	if r.Err() != nil {
		pl.readError(r)
	}
	pl.pos += r.Pos()
	return firstDidInChunk + increaseToLast
}

// unpackUint is pack_uint's decoder working in place on b[i:]: 7 bits per
// byte, little-endian, bit 7 set on all but the last byte.  It reports ok =
// false on a truncated value (the same condition Reader.Uint records).
func unpackUint(b []byte, i int) (v uint64, n int, ok bool) {
	var shift uint
	for {
		if i+n >= len(b) {
			return 0, 0, false
		}
		c := b[i+n]
		n++
		v |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return v, n, true
		}
		shift += 7
		if shift > 63 {
			// More than 10 bytes: the value does not fit (as Reader.Uint's
			// "varint too long").
			return 0, 0, false
		}
	}
}

// readDidIncrease advances did by the next delta (read_did_increase).  The
// varint is decoded in place: read_did_increase is the innermost loop of a
// posting-list scan and must not allocate.
func (pl *PostList) readDidIncrease(did *uint32) {
	inc, n, ok := unpackUint(pl.tag, pl.pos)
	if !ok {
		pl.readErrorAt(pl.pos, "truncated varint")
	}
	pl.pos += n
	*did += uint32(inc) + 1
}

// readWDF reads the wdf of the current entry (read_wdf); nil skips it.
func (pl *PostList) readWDF(wdf *uint32) {
	x, n, ok := unpackUint(pl.tag, pl.pos)
	if !ok {
		pl.readErrorAt(pl.pos, "truncated varint")
	}
	pl.pos += n
	if wdf != nil {
		*wdf = uint32(x)
	}
}

// readError mirrors report_read_error, which throws.
func (pl *PostList) readError(r *Reader) {
	panic(reportReadError(r))
}

// readErrorAt is readError for an in-place decode at tag offset pos.
func (pl *PostList) readErrorAt(pos int, msg string) {
	panic(postlistCorrupt(pl.term, msg))
}

// ReadFreqs reads the term frequency and collection frequency at the start of
// a first chunk (GlassPostList::read_freqs).  pos is advanced.
func ReadFreqs(tag []byte, pos *int, termfreq, collfreq *uint32) {
	r := NewReader(tag[*pos:])
	tf := uint32(r.Uint())
	cf := uint32(r.Uint())
	if r.Err() != nil {
		panic(reportReadError(r))
	}
	*pos += r.Pos()
	if termfreq != nil {
		*termfreq = tf
	}
	if collfreq != nil {
		*collfreq = cf
	}
}

// Term returns the term (LeafPostList::get_term).
func (pl *PostList) Term() string { return pl.term }

// GetTermfreq returns the number of documents in the list
// (PostList::get_termfreq).
func (pl *PostList) GetTermfreq() uint32 { return pl.termfreq }

// GetCollfreq returns the collection frequency (LeafPostList::get_collfreq).
func (pl *PostList) GetCollfreq() uint32 { return pl.collfreq }

// nextInChunk moves to the next item in the chunk if possible, returning
// false at the end of the chunk (GlassPostList::next_in_chunk).
func (pl *PostList) nextInChunk() bool {
	defer InstrTime(5)()
	if pl.pos == len(pl.tag) {
		return false
	}
	pl.readDidIncrease(&pl.did)
	pl.readWDF(&pl.wdf)
	// Either not at last doc in chunk, or pos == end, but not both.
	if pl.did > pl.lastDidInChunk || (pl.did == pl.lastDidInChunk && pl.pos != len(pl.tag)) ||
		(pl.pos == len(pl.tag) && pl.did != pl.lastDidInChunk) {
		panic(postlistCorrupt(pl.term, "chunk did range"))
	}
	return true
}

// nextChunk moves to the next chunk, setting isAtEnd when there is none
// (GlassPostList::next_chunk).
func (pl *PostList) nextChunk() {
	if pl.isLastChunk {
		pl.isAtEnd = true
		return
	}
	if err := pl.cursor.Next(); err != nil {
		pl.isAtEnd = true
		panic(err)
	}
	if !pl.cursor.Valid() {
		pl.isAtEnd = true
		panic(postlistCorrupt(pl.term, "no further chunk"))
	}
	key := pl.cursor.Key()
	keypos := 0
	// Check we're still in same postlist
	kterm := pl.keyTerm()
	if !checkTermInKeyLite(key, &keypos, kterm) {
		pl.isAtEnd = true
		panic(postlistCorrupt(pl.term, "next key is another postlist"))
	}
	newdid, ok := unpackUintPreservingSort(key, &keypos)
	if !ok {
		panic(ErrPostlistValueTooLarge)
	}
	if newdid <= pl.did {
		pl.isAtEnd = true
		panic(fmt.Errorf("glass: %w: Document ID in new chunk of postlist (%d) is not greater than final document ID in previous chunk (%d)",
			ErrCorrupt, newdid, pl.did))
	}
	pl.did = newdid

	tag, err := pl.cursor.TagAppend(pl.tagBuf[:0])
	if err != nil {
		pl.isAtEnd = true
		panic(err)
	}
	pl.tag = tag
	pl.tagBuf = tag
	pl.pos = 0

	pl.firstDidInChunk = pl.did
	pl.lastDidInChunk = pl.readStartOfChunk(pl.firstDidInChunk, &pl.isLastChunk)
	pl.readWDF(&pl.wdf)
}

// keyTerm is the term component of continuation keys: the doclen list is
// keyed by the empty term (all_docs ? string_view() : term).
func (pl *PostList) keyTerm() string {
	if pl.allDocs {
		return ""
	}
	return pl.term
}

// Next moves to the next document (GlassPostList::next).  The first call
// yields the first entry.  wMin is unused for leaf lists.
func (pl *PostList) Next(wMin float64) error {
	if pl.err != nil {
		return pl.err
	}
	err := pl.guard(func() {
		if pl.haveStarted {
			if !pl.nextInChunk() {
				pl.nextChunk()
			}
		} else {
			pl.haveStarted = true
		}
	})
	pl.releaseIfEnded()
	return err
}

// Release is ~GlassPostList: the list's cursor gives its leaf buffer back
// to the table's pool.  The list must not be used afterwards.
func (pl *PostList) Release() {
	pl.releaseCursor()
	if pl.positionList != nil {
		// ~GlassRePositionList: its cursor goes with the list.
		pl.positionList.cursor.release()
		pl.positionList = nil
	}
	pl.isAtEnd = true
	pl.recycle()
}

// releaseCursor returns the cursor's block buffers to the pool.  A list of a
// match does this as soon as it reaches its end: the PostListTree deletes
// an exhausted GlassPostList at once (~GlassPostList), and its block goes
// back to malloc for the next list, not to the end of the match.
func (pl *PostList) releaseCursor() {
	if pl.cursor != nil {
		pl.cursor.release()
		cursorRecycle(pl.cursor)
		pl.cursor = nil
	}
}

// postListPool is malloc's free list for posting lists (new GlassPostList /
// delete pl): a released list keeps its tag buffer for the next.
var postListPool = make(chan *PostList, 256)

// recycle puts a released list back (once: the pool drops a second copy).
func (pl *PostList) recycle() {
	if pl.pooled {
		return
	}
	pl.pooled = true
	// gen is read by another match's EndMatch when this list was still
	// registered there: the read and this increment must be atomic.
	atomic.AddUint32(&pl.gen, 1)
	pl.owned = false
	pl.tag = nil
	pl.tagBuf = pl.tagBuf[:0]
	pl.err = nil
	select {
	case postListPool <- pl:
	default:
		pl.pooled = false
	}
}

// releaseIfEnded is called by the movement methods of a match's list.
func (pl *PostList) releaseIfEnded() {
	if pl.owned && pl.isAtEnd {
		pl.releaseCursor()
	}
}

// Err reports the first read error of the list (nil otherwise).
func (pl *PostList) Err() error { return pl.err }

// guard runs fn, turning the panic a read error raises (the native code
// throws) into the list's sticky error.
func (pl *PostList) guard(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				pl.err = e
			} else {
				pl.err = fmt.Errorf("glass: %v", r)
			}
			pl.isAtEnd = true
		}
	}()
	fn()
	return nil
}

// AtEnd reports whether we're off the end of the list (GlassPostList::at_end).
func (pl *PostList) AtEnd() bool { return pl.isAtEnd }

// GetDocID returns the current docid; AtEnd must be false.
func (pl *PostList) GetDocID() uint32 { return pl.did }

// GetWDF returns the within-document frequency of the term in the current
// document (for the doclen list, the document length).
func (pl *PostList) GetWDF() uint32 { return pl.wdf }

// SetAllDocs turns the doclen list into GlassAllDocsPostList(doccount).
func (pl *PostList) SetAllDocs(doccount uint32) {
	pl.termfreq = doccount
	pl.allDocsMode = true
}

// AllDocs reports whether this is an all-documents list.
func (pl *PostList) AllDocs() bool { return pl.allDocsMode }

// currentChunkContains reports whether desiredDid lies in the range covered
// by the current chunk (GlassPostList::current_chunk_contains).
func (pl *PostList) currentChunkContains(desiredDid uint32) bool {
	return desiredDid >= pl.firstDidInChunk && desiredDid <= pl.lastDidInChunk
}

// moveToChunkContaining moves to the chunk whose starting docid is
// <= desiredDid and the next chunk's starting docid is > desiredDid
// (GlassPostList::move_to_chunk_containing).
func (pl *PostList) moveToChunkContaining(desiredDid uint32) {
	defer InstrTime(8)()
	_, err := pl.cursor.FindGE(PostlistChunkKey(pl.keyTerm(), desiredDid))
	if err != nil {
		pl.isAtEnd = true
		panic(err)
	}
	key := pl.cursor.Key()
	keypos := 0
	// Check we're still in same postlist
	if !checkTermInKeyLite(key, &keypos, pl.keyTerm()) {
		// This should only happen if the postlist doesn't exist at all.
		pl.isAtEnd = true
		pl.isLastChunk = true
		return
	}
	pl.isAtEnd = false

	tag, err := pl.cursor.TagAppend(pl.tagBuf[:0])
	if err != nil {
		pl.isAtEnd = true
		panic(err)
	}
	pl.tag = tag
	pl.tagBuf = tag
	pl.pos = 0

	if keypos == len(key) {
		// In first chunk
		pl.did = pl.readStartOfFirstChunk(nil, nil)
	} else {
		// In normal chunk
		did, ok := unpackUintPreservingSort(key, &keypos)
		if !ok {
			panic(ErrPostlistValueTooLarge)
		}
		pl.did = did
	}

	pl.firstDidInChunk = pl.did
	pl.lastDidInChunk = pl.readStartOfChunk(pl.firstDidInChunk, &pl.isLastChunk)
	pl.readWDF(&pl.wdf)

	// Possible, since desired_did might be after end of this chunk and before
	// the next.
	if desiredDid > pl.lastDidInChunk {
		pl.nextChunk()
	}
}

// moveForwardInChunkToAtLeast scans forward in the current chunk for
// desiredDid, returning false if the end of the chunk is reached
// (GlassPostList::move_forward_in_chunk_to_at_least).
func (pl *PostList) moveForwardInChunkToAtLeast(desiredDid uint32) bool {
	if pl.did >= desiredDid {
		return true
	}
	if desiredDid <= pl.lastDidInChunk {
		for pl.pos != len(pl.tag) {
			pl.readDidIncrease(&pl.did)
			if pl.did >= desiredDid {
				pl.readWDF(&pl.wdf)
				return true
			}
			// It's faster to just skip over the wdf than to decode it.
			pl.readWDF(nil)
		}
		// If we hit the end of the chunk then last_did_in_chunk must be wrong.
		panic(postlistCorrupt(pl.term, "did past last_did_in_chunk"))
	}
	pl.pos = len(pl.tag)
	return false
}

// SkipTo moves to the next document with docid >= desiredDid
// (GlassPostList::skip_to).
func (pl *PostList) SkipTo(desiredDid uint32, wMin float64) error {
	if pl.err != nil {
		return pl.err
	}
	err := pl.guard(func() { pl.skipTo(desiredDid, wMin) })
	pl.releaseIfEnded()
	return err
}

// skipTo is GlassPostList::skip_to proper.
func (pl *PostList) skipTo(desiredDid uint32, wMin float64) {
	defer InstrTime(7)()
	_ = wMin
	// We've started now - if we hadn't already, we're already positioned
	// at start so there's no need to actually do anything.
	pl.haveStarted = true

	// Don't skip back, and don't need to do anything if already there.
	if pl.isAtEnd || desiredDid <= pl.did {
		return
	}

	// Move to correct chunk
	if !pl.currentChunkContains(desiredDid) {
		pl.moveToChunkContaining(desiredDid)
		// Might be at_end now, so we need to check before trying to move
		// forward in chunk.
		if pl.isAtEnd {
			return
		}
	}

	// Move to correct position in chunk
	if !pl.moveForwardInChunkToAtLeast(desiredDid) {
		panic(postlistCorrupt(pl.term, "skip_to past end of chunk"))
	}
}

// JumpTo is used for looking up doclens: it moves to desiredDid and reports
// whether that docid has an entry (GlassPostList::jump_to).
func (pl *PostList) JumpTo(desiredDid uint32) bool {
	if pl.err != nil {
		return false
	}
	var ok bool
	_ = pl.guard(func() { ok = pl.jumpTo(desiredDid) })
	return ok
}

// jumpTo is GlassPostList::jump_to proper.
func (pl *PostList) jumpTo(desiredDid uint32) bool {
	// We've started now - if we hadn't already, we're already positioned
	// at start so there's no need to actually do anything.
	pl.haveStarted = true

	// If the list is empty, give up right away.
	if pl.tag == nil {
		return false
	}

	// Move to correct chunk, or reload the current chunk to go backwards in it
	if pl.isAtEnd || !pl.currentChunkContains(desiredDid) || desiredDid < pl.did {
		// Clear is_at_end flag since we can rewind.
		pl.isAtEnd = false

		pl.moveToChunkContaining(desiredDid)
		// Might be at_end now, so we need to check before trying to move
		// forward in chunk.
		if pl.isAtEnd {
			return false
		}
	}

	// Move to correct position in chunk.
	if !pl.moveForwardInChunkToAtLeast(desiredDid) {
		return false
	}
	return desiredDid == pl.did
}

// GetDocIDRange returns the first docid of the list and the last docid of the
// last chunk (GlassPostList::get_docid_range).  Conventions of the Go port:
// an empty list is (1, 0); an unknown last docid (the last chunk was never
// read) is ^uint32(0), the native caller-supplied default docid(-1).
func (pl *PostList) GetDocIDRange() (first, last uint32) {
	if pl.tag == nil {
		return 1, 0
	}
	first = pl.firstDidInChunk
	if pl.isLastChunk {
		last = pl.lastDidInChunk
	} else {
		last = GlassMaxDocID
	}
	return first, last
}

// GetWDFUpperBound returns an upper bound on the wdf in this list
// (GlassPostList::get_wdf_upper_bound; not meaningful for the doclen list).
func (pl *PostList) GetWDFUpperBound() uint32 { return pl.wdfUpperBound }

// ReadPositionList gets the list of positions of the term in the current
// document, reusing one GlassRePositionList across calls
// (GlassPostList::read_position_list).
func (pl *PostList) ReadPositionList() (PositionList, error) {
	if pl.allDocsMode {
		return nil, ErrAllDocsPositions
	}
	if pl.positions == nil {
		return nil, ErrClosed
	}
	// Lazily create positionlist to avoid the size cost for the common
	// case where we don't want positional data.
	if pl.positionList == nil {
		pl.positionList = NewRePositionList(pl.positions)
	}
	if err := pl.positionList.ReadData(pl.did, pl.term); err != nil {
		return nil, err
	}
	return &pl.positionList.basePositionList, nil
}

// OpenPositionList gets the list of positions of the term in the current
// document as an independent object (GlassPostList::open_position_list).
func (pl *PostList) OpenPositionList() (PositionList, error) {
	if pl.allDocsMode {
		return nil, ErrAllDocsPositions
	}
	if pl.positions == nil {
		return nil, ErrClosed
	}
	return OpenPositionList(pl.positions, pl.did, pl.term)
}

// Description is GlassPostList::get_description.
func (pl *PostList) Description() string {
	return fmt.Sprintf("%s:%d", pl.term, pl.termfreq)
}

// OpenNearbyPostList opens the postlist of term_ reusing this list's cursor
// position (GlassPostList::open_nearby_postlist): the new list starts a
// cursor at the current key, which is cheaper than a root descent when the
// terms are adjacent.  ok is false when term_ is the doclen list; pl is nil
// when term_ does not exist.
func (pl *PostList) OpenNearbyPostList(term string) (nearby *PostList, ok bool) {
	defer InstrTime(9)()
	if term == "" {
		return nil, false
	}
	// cursor->clone(): a new cursor on the current key sharing the path
	// blocks.
	nearby = newPostList(pl.postlist, pl.positions, term, pl.cursor.Clone(), true)
	if nearby.GetTermfreq() == 0 {
		return nil, true
	}
	return nearby, true
}

// PostlistFreqs are the statistics of one term (GlassPostListTable::get_freqs).
type PostlistFreqs struct {
	TermFreq uint32
	CollFreq uint32
	WdfUB    uint32
}

// GetFreqs returns the frequencies for a term
// (GlassPostListTable::get_freqs); a missing term reports zeros.
func GetFreqs(postlist *Table, term string) (PostlistFreqs, error) {
	var f PostlistFreqs
	tag, found, err := postlist.Get(PostlistKey(term))
	if err != nil {
		return f, err
	}
	if !found {
		return f, nil
	}
	pos := 0
	ReadFreqs(tag, &pos, &f.TermFreq, &f.CollFreq)
	if f.CollFreq == 0 || f.TermFreq == 1 {
		f.WdfUB = f.CollFreq
		return f, nil
	}
	r := NewReader(tag[pos:])
	did := uint32(r.Uint())
	if r.Err() != nil {
		return f, reportReadError(r)
	}
	pos += r.Pos()
	tmp := &PostList{tag: tag, pos: pos, term: term}
	startOfChunk := pos
	lastDid := tmp.readStartOfChunk(did+1, new(bool))
	_ = lastDid
	var firstWdf uint32
	tmp.readWDF(&firstWdf)
	_ = startOfChunk
	f.WdfUB = maxUint32(f.CollFreq-firstWdf, firstWdf)
	return f, nil
}

// GetDoclength returns the length of document did through the table's cached
// doclen postlist (GlassPostListTable::get_doclength, which throws on a read
// error): check the list's Err() when ok is false.
func GetDoclength(doclenPl *PostList, did uint32) (length uint32, ok bool) {
	if !doclenPl.JumpTo(did) {
		return 0, false
	}
	return doclenPl.GetWDF(), true
}

// DocumentExists checks whether document did has a length entry
// (GlassPostListTable::document_exists).
func DocumentExists(doclenPl *PostList, did uint32) bool {
	return doclenPl.JumpTo(did)
}

// GetUsedDocIDRange returns the first and last document ids in use
// (GlassPostListTable::get_used_docid_range); both are 0 for an empty
// database.
func GetUsedDocIDRange(postlist *Table) (first, last uint32, err error) {
	cur := postlist.Cursor()
	exact, err := cur.FindGE(PostlistKey(""))
	if err != nil {
		return 0, 0, err
	}
	if !exact {
		// Empty database.
		return 0, 0, nil
	}
	tag, err := cur.Tag()
	if err != nil {
		return 0, 0, err
	}
	pos := 0
	pl := &PostList{tag: tag, pos: pos}
	first = pl.readStartOfFirstChunk(nil, nil)

	if _, err = cur.FindGE(PostlistChunkKey("", GlassMaxDocID)); err != nil {
		return 0, 0, err
	}
	if !cur.Valid() {
		return 0, 0, nil
	}
	key := cur.Key()
	keypos := 0
	// Check we're still in same postlist
	if !checkTermInKeyLite(key, &keypos, "") {
		// Shouldn't happen - we already handled the empty database case above.
		return 0, 0, postlistCorrupt("", "doclen list ends before GLASS_MAX_DOCID")
	}
	if tag, err = cur.Tag(); err != nil {
		return 0, 0, err
	}
	pl = &PostList{tag: tag}
	var startOfLastChunk uint32
	if keypos == len(key) {
		startOfLastChunk = first
		first = pl.readStartOfFirstChunk(nil, nil)
	} else {
		// In normal chunk
		var ok bool
		if startOfLastChunk, ok = unpackUintPreservingSort(key, &keypos); !ok {
			return 0, 0, ErrPostlistValueTooLarge
		}
	}
	last = pl.readStartOfChunk(startOfLastChunk, new(bool))
	return first, last, nil
}

// unpackUintPreservingSort reads pack_uint_preserving_sort from key[*pos:]
// (unpack_uint_preserving_sort).
func unpackUintPreservingSort(key []byte, pos *int) (uint32, bool) {
	r := NewReader(key[*pos:])
	v := r.UintPreservingSort()
	if r.Err() != nil {
		return 0, false
	}
	*pos += r.Pos()
	if v > uint64(GlassMaxDocID) {
		return 0, false
	}
	return uint32(v), true
}

func maxUint32(a, b uint32) uint32 {
	if a > b {
		return a
	}
	return b
}

// AllDocsPostList is the posting list of every document (class
// GlassAllDocsPostList): the doclen list (term "") with the term frequency
// forced to the document count, a wdf of 1 and no positions.
type AllDocsPostList struct {
	PostList
	allDocs bool
}

// NewAllDocsPostList is GlassAllDocsPostList(db, doccount).
func NewAllDocsPostList(postlist, positions *Table, doccount uint32) *AllDocsPostList {
	/* For an all documents postlist the term frequency is the number of
	 * documents in the database (which is more efficient than adding an
	 * extra slot to store the term frequency for a dummy term).
	 */
	pl := OpenPostList(postlist, positions, "")
	pl.termfreq = doccount
	return &AllDocsPostList{PostList: *pl, allDocs: true}
}

// GetWDF is GlassAllDocsPostList::get_wdf.
func (pl *AllDocsPostList) GetWDF() uint32 { return 1 }

// ErrAllDocsPositions is GlassAllDocsPostList::read_position_list.
var ErrAllDocsPositions = errors.New("glass: InvalidOperationError: GlassAllDocsPostList::read_position_list() not meaningful")

// ReadPositionList is not meaningful for all-documents lists.
func (pl *AllDocsPostList) ReadPositionList() (PositionList, error) {
	return nil, ErrAllDocsPositions
}

// OpenPositionList is not meaningful for all-documents lists.
func (pl *AllDocsPostList) OpenPositionList() (PositionList, error) {
	return nil, ErrAllDocsPositions
}

// Description is GlassAllDocsPostList::get_description.
func (pl *AllDocsPostList) Description() string {
	return "GlassAllDocsPostList(doccount=" + uitoa(pl.termfreq) + ")"
}

// ContiguousAllDocsPostList is the posting list of documents 1..doccount
// used when every docid is in use (backends/contiguousalldocspostlist.h):
// no table access at all.
type ContiguousAllDocsPostList struct {
	did      uint32
	termfreq uint32
}

// NewContiguousAllDocsPostList is ContiguousAllDocsPostList(doccount).
func NewContiguousAllDocsPostList(doccount uint32) *ContiguousAllDocsPostList {
	return &ContiguousAllDocsPostList{termfreq: doccount}
}

// GetTermfreq is PostList::get_termfreq.
func (pl *ContiguousAllDocsPostList) GetTermfreq() uint32 { return pl.termfreq }

// GetDocID is ContiguousAllDocsPostList::get_docid.
func (pl *ContiguousAllDocsPostList) GetDocID() uint32 { return pl.did }

// GetWDF is ContiguousAllDocsPostList::get_wdf.
func (pl *ContiguousAllDocsPostList) GetWDF() uint32 { return 1 }

// Next is ContiguousAllDocsPostList::next.
func (pl *ContiguousAllDocsPostList) Next(wMin float64) error {
	if pl.did == pl.termfreq {
		pl.did = 0
	} else {
		pl.did++
	}
	return nil
}

// SkipTo is ContiguousAllDocsPostList::skip_to.
func (pl *ContiguousAllDocsPostList) SkipTo(target uint32, wMin float64) error {
	if target > pl.did {
		if target > pl.termfreq {
			pl.did = 0
		} else {
			pl.did = target
		}
	}
	return nil
}

// AtEnd is ContiguousAllDocsPostList::at_end.
func (pl *ContiguousAllDocsPostList) AtEnd() bool { return pl.did == 0 }

// GetWDFUpperBound is ContiguousAllDocsPostList::get_wdf_upper_bound.
func (pl *ContiguousAllDocsPostList) GetWDFUpperBound() uint32 { return 1 }

// Description is ContiguousAllDocsPostList::get_description.
func (pl *ContiguousAllDocsPostList) Description() string {
	return "ContiguousAllDocsPostList(1.." + uitoa(pl.termfreq) + ")"
}

func uitoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
