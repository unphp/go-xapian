// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_postlist.cc, glass_termlist.cc, glass_positionlist.cc, glass_valuemanager.cc, glass_spelling.cc, glass_synonym.cc.
// key spaces and tag encodings
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"errors"
	"fmt"
	"sort"
)

// This file implements the per-table key and value encodings:
//
//	postlist  term                       -> first posting-list chunk
//	          term '\0' did              -> continuation chunks
//	          00 e0 did?                 -> document length list (chunked alike)
//	          00 c0 <metadata key>       -> metadata value
//	          00 d0 <slot>               -> value statistics
//	          00 d8 <slot> did           -> value stream chunk
//	docdata   did                        -> document data
//	termlist  did                        -> document term list
//	          did 00                      -> slots used by the document
//	position  term '\0' did              -> position list
//	spelling  'W' word                   -> pack_uint_last(word frequency)
//	          fragment key               -> prefix-compressed word list
//	synonym   term                       -> length-prefixed synonym list

// PostlistKey builds the key of a term's first chunk.
func PostlistKey(term string) []byte {
	if term == "" {
		return []byte{0, 0xe0}
	}
	return appendStringPreservingSort(nil, term, true)
}

// PostlistChunkKey builds the key of a continuation chunk.
func PostlistChunkKey(term string, did uint32) []byte {
	if term == "" {
		b := []byte{0, 0xe0}
		return AppendUintPreservingSort(b, uint64(did))
	}
	b := appendStringPreservingSort(nil, term, false)
	return AppendUintPreservingSort(b, uint64(did))
}

// appendStringPreservingSort implements pack_string_preserving_sort: each
// '\0' in the value becomes "\0\xff" so a '\0' terminates the string unless
// last is set (then no terminator is appended).
func appendStringPreservingSort(b []byte, s string, last bool) []byte {
	for i := 0; i < len(s); i++ {
		b = append(b, s[i])
		if s[i] == 0 {
			b = append(b, 0xff)
		}
	}
	if !last {
		b = append(b, 0)
	}
	return b
}

// readStringPreservingSort reads a pack_string_preserving_sort string from b.
func readStringPreservingSort(b []byte) (string, int) {
	var out []byte
	i := 0
	for i < len(b) {
		ch := b[i]
		i++
		if ch == 0 {
			if i == len(b) || b[i] != 0xff {
				break
			}
			i++
		}
		out = append(out, ch)
	}
	return string(out), i
}

// PostlistEntry is one posting.
type PostlistEntry struct {
	DocID uint32
	Wdf   uint32
}

// PostingList is a decoded posting list.
type PostingList struct {
	TermFreq       uint32 // number of documents
	CollectionFreq uint64 // sum of wdf
	Entries        []PostlistEntry
}

// ErrCorruptData is returned for malformed table contents.
var ErrCorruptData = errors.New("glass: corrupt table data")

// decodePostlistChunk decodes the entries of one chunk whose first document
// id is firstDid.  isLast reports whether the chunk is marked final.
func decodePostlistChunk(r *Reader, firstDid uint32, out []PostlistEntry) ([]PostlistEntry, bool) {
	isLast := r.Bool()
	_ = r.Uint() // last did in chunk minus first did
	did := firstDid
	wdf := r.Uint()
	out = append(out, PostlistEntry{DocID: did, Wdf: uint32(wdf)})
	for r.Pos() < r.Len() {
		inc := r.Uint()
		wdf = r.Uint()
		did += uint32(inc) + 1
		out = append(out, PostlistEntry{DocID: did, Wdf: uint32(wdf)})
	}
	return out, isLast
}

// ReadPostingList reads the whole posting list of term.  For term == "" it
// returns the document length list (wdf = document length, TermFreq 0).
func ReadPostingList(t *Table, term string) (*PostingList, error) {
	pl := &PostingList{}
	if t.Empty() {
		return pl, nil
	}
	c := t.Cursor()
	found, err := c.findGE(PostlistKey(term))
	if err != nil {
		return nil, err
	}
	if !found {
		return pl, nil
	}
	tag, err := c.Tag()
	if err != nil {
		return nil, err
	}
	r := NewReader(tag)
	if len(tag) == 5 && tag[0] == 0 && tag[1] == 0 && tag[2] == 0 {
		// libxapian's placeholder for a database that has never had a
		// document length entry ("\0\0\0\x31\0"): an empty list.
		return pl, nil
	}
	pl.TermFreq = uint32(r.Uint())
	pl.CollectionFreq = r.Uint()
	firstDid := uint32(r.Uint()) + 1
	var isLast bool
	pl.Entries, isLast = decodePostlistChunk(r, firstDid, nil)
	if r.Err() != nil {
		return nil, r.Err()
	}
	for !isLast {
		if err := c.Next(); err != nil {
			return nil, err
		}
		if !c.Valid() {
			break
		}
		chunkTerm, chunkDid, ok := parsePostlistChunkKey(c.Key(), term == "")
		if !ok || chunkTerm != term {
			break
		}
		tag, err := c.Tag()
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

// parsePostlistChunkKey splits a continuation chunk key into its term and
// first docid.
func parsePostlistChunkKey(key []byte, doclenList bool) (string, uint32, bool) {
	if doclenList {
		if len(key) < 3 || key[0] != 0 || key[1] != 0xe0 {
			return "", 0, false
		}
		r := NewReader(key)
		r.i = 2
		did := r.UintPreservingSort()
		return "", uint32(did), r.Err() == nil
	}
	term, n := readStringPreservingSort(key)
	if n >= len(key) {
		return "", 0, false
	}
	r := NewReader(key[n:])
	did := r.UintPreservingSort()
	return term, uint32(did), r.Err() == nil
}

// EncodePostingList encodes a posting list into chunk tags using
// libxapian's chunking (GlassPostListTable / PostlistChunkWriter): the first
// chunk carries the frequencies and lives under the term key; a chunk is
// flushed once its entry data reaches chunkBytes bytes; continuations live
// under term+first-did keys.  It returns the first chunk and the continuation
// chunks in key order.
func EncodePostingList(term string, pl *PostingList, chunkBytes int) (firstKey, firstTag []byte, keys, tags [][]byte) {
	if chunkBytes <= 0 {
		chunkBytes = plChunkSize
	}
	entries := pl.Entries
	if len(entries) == 0 {
		return nil, nil, nil, nil
	}
	pieces := reflowChunk(entries, chunkBytes)
	firstKey = PostlistKey(term)
	firstTag = encodePLChunkTag(true, pl.TermFreq, pl.CollectionFreq, len(pieces) == 1,
		pieces[0].firstDid, pieces[0].lastDid, pieces[0].data)
	for i := 1; i < len(pieces); i++ {
		keys = append(keys, PostlistChunkKey(term, pieces[i].firstDid))
		tags = append(tags, encodePLChunkTag(false, 0, 0, i == len(pieces)-1,
			pieces[i].firstDid, pieces[i].lastDid, pieces[i].data))
	}
	return firstKey, firstTag, keys, tags
}

// TermListEntry is one term of a document's term list.
type TermListEntry struct {
	Term string
	Wdf  uint32
}

// TermList is a decoded document term list.
type TermList struct {
	DocLen  uint32
	Entries []TermListEntry
}

// DecodeTermList decodes a termlist tag (GlassTermList::next).
func DecodeTermList(tag []byte) (*TermList, error) {
	tl := &TermList{}
	if len(tag) == 0 {
		return tl, nil
	}
	r := NewReader(tag)
	tl.DocLen = uint32(r.Uint())
	size := int(r.Uint())
	cur := ""
	for n := 0; n < size && r.Err() == nil; n++ {
		wdfInReuse := false
		if cur != "" {
			l := int(r.Byte())
			if l > len(cur) {
				wdfInReuse = true
				divisor := len(cur) + 1
				wdf := uint32(l/divisor - 1)
				l %= divisor
				cur = cur[:l]
				tl.Entries = append(tl.Entries, TermListEntry{Term: "", Wdf: wdf})
			} else {
				cur = cur[:l]
				tl.Entries = append(tl.Entries, TermListEntry{})
			}
		} else {
			tl.Entries = append(tl.Entries, TermListEntry{})
		}
		appendLen := int(r.Byte())
		cur += string(r.Bytes(appendLen))
		e := &tl.Entries[len(tl.Entries)-1]
		e.Term = cur
		if !wdfInReuse {
			e.Wdf = uint32(r.Uint())
		}
	}
	return tl, r.Err()
}

// EncodeTermList encodes a document term list (GlassTermListTable::set_termlist).
func EncodeTermList(docLen uint32, entries []TermListEntry) []byte {
	if len(entries) == 0 {
		return nil
	}
	var b []byte
	b = AppendUint(b, uint64(docLen))
	b = AppendUint(b, uint64(len(entries)))
	prev := ""
	for i, e := range entries {
		if i == 0 {
			b = append(b, byte(len(e.Term)))
			b = append(b, e.Term...)
			b = AppendUint(b, uint64(e.Wdf))
			prev = e.Term
			continue
		}
		reuse := commonPrefixLen(prev, e.Term)
		packed := 0
		if e.Wdf < 127 {
			packed = int(e.Wdf+1)*(len(prev)+1) + reuse
		}
		if packed != 0 && packed < 256 {
			b = append(b, byte(packed))
		} else {
			b = append(b, byte(reuse))
		}
		b = append(b, byte(len(e.Term)-reuse))
		b = append(b, e.Term[reuse:]...)
		if packed == 0 || packed >= 256 {
			b = AppendUint(b, uint64(e.Wdf))
		}
		prev = e.Term
	}
	return b
}

// DecodePositions decodes a position list tag.
func DecodePositions(tag []byte) ([]uint32, error) {
	if len(tag) == 0 {
		return nil, nil
	}
	r := NewReader(tag)
	last := uint32(r.Uint())
	if r.Pos() == r.Len() {
		return []uint32{last}, nil
	}
	br := NewBitReader(r.Rest())
	first := br.Decode(last)
	size := br.Decode(last-first) + 2
	positions := make([]uint32, size)
	positions[0] = first
	positions[size-1] = last
	interior := br.DecodeInterpolative(0, int(size)-1, first, last)
	copy(positions[1:], interior)
	return positions, nil
}

// EncodePositions encodes a sorted position list.
func EncodePositions(pos []uint32) []byte {
	if len(pos) == 0 {
		return nil
	}
	b := AppendUint(nil, uint64(pos[len(pos)-1]))
	if len(pos) == 1 {
		return b
	}
	w := NewBitWriter(nil)
	w.Encode(pos[0], pos[len(pos)-1])
	w.Encode(uint32(len(pos)-2), pos[len(pos)-1]-pos[0])
	w.EncodeInterpolative(pos, 0, len(pos)-1)
	return append(b, w.Bytes()...)
}

// ValueChunk is a run of (docid, value) pairs of one value slot.
type ValueChunk struct {
	FirstDocID uint32
	Entries    []ValueEntry
}

// ValueEntry is one stored value.
type ValueEntry struct {
	DocID uint32
	Value string
}

// DecodeValueChunk decodes a value stream chunk.
func DecodeValueChunk(tag []byte, firstDid uint32) (*ValueChunk, error) {
	r := NewReader(tag)
	vc := &ValueChunk{FirstDocID: firstDid}
	v := r.Str()
	vc.Entries = append(vc.Entries, ValueEntry{DocID: firstDid, Value: v})
	prev := firstDid
	for r.Pos() < r.Len() {
		delta := r.Uint()
		v = r.Str()
		// Docids are delta coded as did - prev - 1.
		prev += uint32(delta) + 1
		vc.Entries = append(vc.Entries, ValueEntry{DocID: prev, Value: v})
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	return vc, nil
}

// ValueStats are a slot's value statistics.
type ValueStats struct {
	Freq       uint32
	LowerBound string
	UpperBound string
}

// DecodeValueStats decodes the value statistics tag.
func DecodeValueStats(tag []byte) (ValueStats, error) {
	r := NewReader(tag)
	vs := ValueStats{Freq: uint32(r.Uint()), LowerBound: r.Str()}
	if r.Pos() == r.Len() {
		vs.UpperBound = vs.LowerBound
	} else {
		vs.UpperBound = string(r.Rest())
	}
	return vs, r.Err()
}

// EncodeValueStats encodes value statistics.
func EncodeValueStats(vs ValueStats) []byte {
	b := AppendUint(nil, uint64(vs.Freq))
	b = AppendString(b, vs.LowerBound)
	if vs.UpperBound != vs.LowerBound {
		b = append(b, vs.UpperBound...)
	}
	return b
}

// DecodeSynonyms decodes a synonym tag: [len^96][bytes] repeated.
func DecodeSynonyms(tag []byte) []string {
	var out []string
	for i := 0; i < len(tag); {
		l := int(tag[i]) ^ 96
		i++
		if l > len(tag)-i {
			l = len(tag) - i
		}
		out = append(out, string(tag[i:i+l]))
		i += l
	}
	sort.Strings(out)
	return out
}

// EncodeSynonyms encodes a sorted synonym list.
func EncodeSynonyms(syns []string) []byte {
	var b []byte
	for _, s := range syns {
		b = append(b, byte(len(s))^96)
		b = append(b, s...)
	}
	return b
}

// DecodeSpellingWords decodes a prefix-compressed word list (spelling
// fragment tags).
func DecodeSpellingWords(tag []byte) ([]string, error) {
	var out []string
	cur := ""
	i := 0
	for i < len(tag) {
		keep := 0
		if cur != "" {
			keep = int(tag[i]) ^ 96
			i++
		}
		if i >= len(tag) {
			return nil, fmt.Errorf("%w: bad spelling data", ErrCorruptData)
		}
		add := int(tag[i]) ^ 96
		i++
		if add > len(tag)-i {
			return nil, fmt.Errorf("%w: bad spelling data", ErrCorruptData)
		}
		if keep > len(cur) {
			return nil, fmt.Errorf("%w: bad spelling data", ErrCorruptData)
		}
		cur = cur[:keep] + string(tag[i:i+add])
		i += add
		out = append(out, cur)
	}
	return out, nil
}

// EncodeSpellingWords encodes a sorted word list with front compression.
func EncodeSpellingWords(words []string) []byte {
	var b []byte
	prev := ""
	for _, w := range words {
		keep := commonPrefixLen(prev, w)
		if prev != "" {
			b = append(b, byte(keep)^96)
		}
		b = append(b, byte(len(w)-keep)^96)
		b = append(b, w[keep:]...)
		prev = w
	}
	return b
}

func commonPrefixLen(a, b string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// DocDataKey builds the docdata key of a document.
func DocDataKey(did uint32) []byte { return AppendUintPreservingSort(nil, uint64(did)) }

// TermlistKey builds the termlist key of a document.
func TermlistKey(did uint32) []byte { return AppendUintPreservingSort(nil, uint64(did)) }

// PositionKey builds the position list key of (did, term).
func PositionKey(did uint32, term string) []byte {
	b := appendStringPreservingSort(nil, term, false)
	return AppendUintPreservingSort(b, uint64(did))
}

// ValueChunkKey builds the key of a value stream chunk.
func ValueChunkKey(slot uint32, did uint32) []byte {
	b := []byte{0, 0xd8}
	b = AppendUint(b, uint64(slot))
	return AppendUintPreservingSort(b, uint64(did))
}

// ValueStatsKey builds the key of a slot's value statistics.
func ValueStatsKey(slot uint32) []byte {
	return AppendUintLast([]byte{0, 0xd0}, uint64(slot))
}

// MetadataKey builds the key of a metadata entry.
func MetadataKey(key string) []byte { return append([]byte{0, 0xc0}, key...) }

// UsedSlotsKey builds the key of a document's used-slots entry.
func UsedSlotsKey(did uint32) []byte {
	return append(AppendUintPreservingSort(nil, uint64(did)), 0)
}

// DecodeUsedSlots decodes a used-slots tag (delta-encoded slot numbers).
func DecodeUsedSlots(tag []byte) []uint32 {
	r := NewReader(tag)
	var out []uint32
	slot := int64(-1)
	for r.Pos() < r.Len() {
		slot += int64(r.Uint()) + 1
		out = append(out, uint32(slot))
	}
	return out
}

// EncodeUsedSlots encodes a sorted slot list.
func EncodeUsedSlots(slots []uint32) []byte {
	var b []byte
	prev := -1
	for _, s := range slots {
		b = AppendUint(b, uint64(int64(s)-int64(prev)-1))
		prev = int(s)
	}
	return b
}
