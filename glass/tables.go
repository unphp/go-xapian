// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_postlist.cc, glass_termlist.cc, glass_positionlist.cc, glass_valuemanager.cc, glass_spelling.cc, glass_synonym.cc.
// key spaces and tag encodings
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_postlist.cc、glass_termlist.cc、
// glass_positionlist.cc、glass_valuemanager.cc、glass_spelling.cc、glass_synonym.cc。
// 键空间与 tag 编码。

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
// 本文件实现各表的键与值编码：
//
//	postlist  词项                       -> 首个倒排表块
//	          词项 '\0' did              -> 后续块
//	          00 e0 did?                 -> 文档长度表（同样分块）
//	          00 c0 <metadata key>       -> metadata 值
//	          00 d0 <slot>               -> value 统计信息
//	          00 d8 <slot> did           -> 值流块
//	docdata   did                        -> 文档数据
//	termlist  did                        -> 文档词表
//	          did 00                      -> 文档使用的槽位
//	position  词项 '\0' did              -> 位置表
//	spelling  'W' word                   -> pack_uint_last(word frequency)
//	          fragment key               -> 前缀压缩词表
//	synonym   词项                       -> 带长度前缀的同义词表

// PostlistKey builds the key of a term's first chunk.
// PostlistKey 构建词项首个块的键。
func PostlistKey(term string) []byte {
	if term == "" {
		return []byte{0, 0xe0}
	}
	return appendStringPreservingSort(nil, term, true)
}

// PostlistChunkKey builds the key of a continuation chunk.
// PostlistChunkKey 构建后续块的键。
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
// appendStringPreservingSort 实现 pack_string_preserving_sort：值中的每个 '\0'
// 变成 "\0\xff"，因此 '\0' 会结束字符串，除非 last 已设置（此时不追加终止符）。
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
// readStringPreservingSort 从 b 读取 pack_string_preserving_sort 字符串。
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
// PostlistEntry 表示一条倒排记录（posting）。
type PostlistEntry struct {
	DocID uint32
	Wdf   uint32
}

// PostingList is a decoded posting list.
// PostingList 是解码后的倒排表。
type PostingList struct {
	TermFreq       uint32 // number of documents（中文：文档数）
	CollectionFreq uint64 // sum of wdf（中文：wdf 之和）
	Entries        []PostlistEntry
}

// ErrCorruptData is returned for malformed table contents.
// 表内容格式错误时返回 ErrCorruptData。
var ErrCorruptData = errors.New("glass: corrupt table data")

// decodePostlistChunk decodes the entries of one chunk whose first document
// id is firstDid.  isLast reports whether the chunk is marked final.
// decodePostlistChunk 解码一个块的条目，该块的首个文档 ID 为 firstDid。
// isLast 报告该块是否被标记为最后一块。
func decodePostlistChunk(r *Reader, firstDid uint32, out []PostlistEntry) ([]PostlistEntry, bool) {
	isLast := r.Bool()
	_ = r.Uint() // last did in chunk minus first did（中文：块内最后一个 did 减去首个 did）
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
// ReadPostingList 读取词项的完整倒排表。当 term == "" 时返回文档长度表
// （wdf 为文档长度，TermFreq 为 0）。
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
		// libxapian 为从未有过文档长度条目的数据库留下的占位值
		// ("\0\0\0\x31\0")：空表。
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
// parsePostlistChunkKey 将后续块的键拆分为词项和首个文档 ID。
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

// EncodePostingList encodes a posting list into chunk tags the way
// GlassPostListTable::merge_changes writes a new term's list: the first
// chunk carries the frequencies and lives under the term key, a chunk is
// closed once its entry data reaches ChunkSize bytes, and continuations
// live under term+first-did keys.  It returns the first chunk and the
// continuation chunks in key order (a test and tool helper).
// EncodePostingList 按 GlassPostListTable::merge_changes 写入新词项列表的方式，
// 将倒排表编码为块 tag：首块携带频次并位于词项键下；当块内条目数据达到
// ChunkSize 字节时关闭该块；后续块位于“词项+首个 did”键下。它按键顺序返回首块
// 和后续块（供测试和工具使用）。
func EncodePostingList(term string, pl *PostingList, chunkBytes int) (firstKey, firstTag []byte, keys, tags [][]byte) {
	mem := newMemTable()
	changes := &PostingChanges{tfDelta: int64(pl.TermFreq), cfDelta: int64(pl.CollectionFreq), plChanges: map[uint32]uint32{}}
	for _, e := range pl.Entries {
		changes.plChanges[e.DocID] = e.Wdf
	}
	if err := mergeChanges(mem, term, changes); err != nil {
		panic(err)
	}
	return mem.entries()
}

// TermListEntry is one term of a document's term list.
// TermListEntry 表示文档词表中的一个词项。
type TermListEntry struct {
	Term string
	Wdf  uint32
}

// TermList is a decoded document term list.
// TermList 是解码后的文档词表。
type TermList struct {
	DocLen  uint32
	Entries []TermListEntry
}

// DecodeTermList decodes a termlist tag (GlassTermList::next).
// DecodeTermList 解码词表 tag（GlassTermList::next）。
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
// EncodeTermList 编码文档词表（GlassTermListTable::set_termlist）。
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
// DecodePositions 解码位置表 tag。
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
// EncodePositions 编码有序位置表。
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
// ValueChunk 是某个 value 槽位的一段 (docid, value) 对。
type ValueChunk struct {
	FirstDocID uint32
	Entries    []ValueEntry
}

// ValueEntry is one stored value.
// ValueEntry 表示一个已存储的 value。
type ValueEntry struct {
	DocID uint32
	Value string
}

// DecodeValueChunk decodes a value stream chunk.
// DecodeValueChunk 解码一个值流块。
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
		// docid 按 did - prev - 1 做差值编码。
		prev += uint32(delta) + 1
		vc.Entries = append(vc.Entries, ValueEntry{DocID: prev, Value: v})
	}
	if r.Err() != nil {
		return nil, r.Err()
	}
	return vc, nil
}

// ValueStats are a slot's value statistics.
// ValueStats 表示某个槽位的 value 统计信息。
type ValueStats struct {
	Freq       uint32
	LowerBound string
	UpperBound string
}

// DecodeValueStats decodes the value statistics tag.
// DecodeValueStats 解码 value 统计信息 tag。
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
// EncodeValueStats 编码 value 统计信息。
func EncodeValueStats(vs ValueStats) []byte {
	b := AppendUint(nil, uint64(vs.Freq))
	b = AppendString(b, vs.LowerBound)
	if vs.UpperBound != vs.LowerBound {
		b = append(b, vs.UpperBound...)
	}
	return b
}

// DecodeSynonyms decodes a synonym tag: [len^96][bytes] repeated.
// DecodeSynonyms 解码同义词 tag：重复的 [len^96][bytes]。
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
// EncodeSynonyms 编码有序同义词表。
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
// DecodeSpellingWords 解码前缀压缩的词表（spelling 片段 tag）。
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
// EncodeSpellingWords 以前端压缩方式编码有序词表。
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
// DocDataKey 构建文档的 docdata 键。
func DocDataKey(did uint32) []byte { return AppendUintPreservingSort(nil, uint64(did)) }

// TermlistKey builds the termlist key of a document.
// TermlistKey 构建文档的 termlist 键。
func TermlistKey(did uint32) []byte { return AppendUintPreservingSort(nil, uint64(did)) }

// PositionKey builds the position list key of (did, term).
// PositionKey 构建 (did, term) 的位置表键。
func PositionKey(did uint32, term string) []byte {
	b := appendStringPreservingSort(nil, term, false)
	return AppendUintPreservingSort(b, uint64(did))
}

// ValueChunkKey builds the key of a value stream chunk.
// ValueChunkKey 构建值流块的键。
func ValueChunkKey(slot uint32, did uint32) []byte {
	b := []byte{0, 0xd8}
	b = AppendUint(b, uint64(slot))
	return AppendUintPreservingSort(b, uint64(did))
}

// ValueStatsKey builds the key of a slot's value statistics.
// ValueStatsKey 构建槽位 value 统计信息的键。
func ValueStatsKey(slot uint32) []byte {
	return AppendUintLast([]byte{0, 0xd0}, uint64(slot))
}

// MetadataKey builds the key of a metadata entry.
// MetadataKey 构建 metadata 条目的键。
func MetadataKey(key string) []byte { return append([]byte{0, 0xc0}, key...) }

// UsedSlotsKey builds the key of a document's used-slots entry.
// UsedSlotsKey 构建文档 used-slots 条目的键。
func UsedSlotsKey(did uint32) []byte {
	return append(AppendUintPreservingSort(nil, uint64(did)), 0)
}

// DecodeUsedSlots decodes a used-slots tag (delta-encoded slot numbers).
// DecodeUsedSlots 解码 used-slots tag（差值编码的槽位号）。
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
// EncodeUsedSlots 编码有序槽位表。
func EncodeUsedSlots(slots []uint32) []byte {
	var b []byte
	prev := -1
	for _, s := range slots {
		b = AppendUint(b, uint64(int64(s)-int64(prev)-1))
		prev = int(s)
	}
	return b
}
