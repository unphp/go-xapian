// Copyright (C) 1999,2000,2001 BrightStation PLC
// Copyright (C) 2002 Ananova Ltd
// Copyright (C) 2002-2024 Olly Betts
// Copyright (C) 2007,2009 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_postlist.cc, write
// side — Glass::PostlistChunkReader, Glass::PostlistChunkWriter (append,
// raw_append, flush with its empty-chunk cases), make_start_of_first_chunk,
// make_start_of_chunk, write_start_of_chunk, GlassPostListTable::get_chunk,
// merge_changes and merge_doclen_changes.
//
// GlassTable is the buffered table: add()/del() are Writer.Set/Delete, and
// a table's cursor (cursor_get) is the Writer itself — find_entry is
// Writer.find, current_key Writer.Key, read_tag Writer.tagAtCursor and
// next Writer.nextKey.  The Writer keeps one cursor path; the native code
// never uses two cursors at once in these functions (reads always precede
// the writes of a chunk), so one is enough.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_postlist.cc 的写入侧——
// Glass::PostlistChunkReader、Glass::PostlistChunkWriter（append、
// raw_append、含空块各情况的 flush）、make_start_of_first_chunk、
// make_start_of_chunk、write_start_of_chunk、GlassPostListTable::get_chunk、
// merge_changes 和 merge_doclen_changes。
//
// GlassTable 是带缓冲的表：add()/del() 即 Writer.Set/Delete，表的游标
// （cursor_get）就是 Writer 本身——find_entry 是 Writer.find，current_key
// 是 Writer.Key，read_tag 是 Writer.tagAtCursor，next 是 Writer.nextKey。
// Writer 只维护一条游标路径；原生代码在这些函数中从不同时使用两个游标
// （读取总是先于块的写入），因此一个就够。

package glass

import (
	"errors"
	"sort"
)

// plTable is the part of GlassTable the merge works through: the buffered
// table's add/del/get_exact_entry and its cursor's find_entry/current_key/
// read_tag/next.  *Writer implements it over a file, *memTable in memory.
// plTable 是合并过程用到的 GlassTable 部分：缓冲表的
// add/del/get_exact_entry 以及其游标的 find_entry/current_key/read_tag/next。
// *Writer 在文件之上实现它，*memTable 在内存中实现它。
type plTable interface {
	Get(key []byte) ([]byte, bool, error)
	Set(key, tag []byte) error
	Delete(key []byte) error
	find(key []byte, comp int) (bool, error)
	Key() []byte
	tagAtCursor() ([]byte, error)
	nextKey() ([]byte, error)
}

// ChunkSize is CHUNKSIZE: a postlist chunk is closed once its entry data
// reaches this many bytes.
// ChunkSize 即 CHUNKSIZE：倒排表块在其条目数据达到这么多字节后封块。
const ChunkSize = 2000

var errPostlistCorrupt = errors.New("glass: DatabaseCorruptError")

// postlistChunkReader is Glass::PostlistChunkReader: an iterator over the
// entries of one postlist chunk.
// postlistChunkReader 是 Glass::PostlistChunkReader：遍历单个倒排表块中
// 条目的迭代器。
type postlistChunkReader struct {
	data  []byte
	pos   int
	atEnd bool
	did   uint32
	wdf   uint32
}

// newPostlistChunkReader initialises the reader over a chunk's entry data
// (the tag with its header removed); firstDid is the chunk's first docid.
// newPostlistChunkReader 在块的条目数据（去掉头部后的 tag）上初始化读取器；
// firstDid 是该块的第一个 docid。
func newPostlistChunkReader(firstDid uint32, data []byte) *postlistChunkReader {
	r := &postlistChunkReader{data: data, atEnd: len(data) == 0, did: firstDid}
	if !r.atEnd {
		wdf, n := unpackUintAt(data, 0)
		r.wdf = wdf
		r.pos = n
	}
	return r
}

func (r *postlistChunkReader) getDocID() uint32 { return r.did }
func (r *postlistChunkReader) getWDF() uint32   { return r.wdf }
func (r *postlistChunkReader) isAtEnd() bool    { return r.atEnd }

// next is PostlistChunkReader::next.
// next 是 PostlistChunkReader::next。
func (r *postlistChunkReader) next() {
	if r.pos == len(r.data) {
		r.atEnd = true
		return
	}
	inc, n := unpackUintAt(r.data, r.pos)
	r.did += inc + 1
	wdf, n2 := unpackUintAt(r.data, r.pos+n)
	r.wdf = wdf
	r.pos += n + n2
}

// unpackUintAt reads a pack_uint at data[i] (little-endian 7-bit groups,
// bit 7 set on all but the last byte), returning its value and byte length.
// unpackUintAt 读取 data[i] 处的 pack_uint（小端 7 位分组，除最后一字节外
// 第 7 位均置位），返回其值与字节长度。
func unpackUintAt(data []byte, i int) (uint32, int) {
	v := uint32(0)
	shift := uint(0)
	n := 0
	for {
		b := data[i+n]
		n++
		v |= uint32(b&0x7f) << shift
		if b&0x80 == 0 {
			break
		}
		shift += 7
	}
	return v, n
}

// postlistChunkWriter is Glass::PostlistChunkWriter: an output iterator
// over a postlist chunk being rewritten.
// postlistChunkWriter 是 Glass::PostlistChunkWriter：正在重写的倒排表块上的
// 输出迭代器。
type postlistChunkWriter struct {
	origKey      []byte
	term         string
	isFirstChunk bool
	isLastChunk  bool
	started      bool
	firstDid     uint32
	currentDid   uint32
	chunk        []byte
}

func newPostlistChunkWriter(origKey []byte, isFirstChunk bool, term string, isLastChunk bool) *postlistChunkWriter {
	return &postlistChunkWriter{origKey: append([]byte(nil), origKey...), term: term, isFirstChunk: isFirstChunk, isLastChunk: isLastChunk}
}

// append is PostlistChunkWriter::append.
// append 是 PostlistChunkWriter::append。
func (c *postlistChunkWriter) append(table plTable, did, wdf uint32) error {
	if !c.started {
		c.started = true
		c.firstDid = did
	} else {
		if len(c.chunk) >= ChunkSize {
			saveIsLastChunk := c.isLastChunk
			c.isLastChunk = false
			if err := c.flush(table); err != nil {
				return err
			}
			c.isLastChunk = saveIsLastChunk
			c.isFirstChunk = false
			c.firstDid = did
			c.chunk = c.chunk[:0]
			c.origKey = PostlistChunkKey(c.term, c.firstDid)
		} else {
			c.chunk = AppendUint(c.chunk, uint64(did-c.currentDid-1))
		}
	}
	c.currentDid = did
	c.chunk = AppendUint(c.chunk, uint64(wdf))
	return nil
}

// rawAppend is PostlistChunkWriter::raw_append.
// rawAppend 是 PostlistChunkWriter::raw_append。
func (c *postlistChunkWriter) rawAppend(firstDid, currentDid uint32, s []byte) {
	c.firstDid = firstDid
	c.currentDid = currentDid
	if len(s) != 0 {
		c.chunk = append(c.chunk, s...)
		c.started = true
	}
}

// makeStartOfFirstChunk is make_start_of_first_chunk.
// makeStartOfFirstChunk 是 make_start_of_first_chunk。
func makeStartOfFirstChunk(entries uint32, collectionFreq uint64, newDid uint32) []byte {
	var chunk []byte
	chunk = AppendUint(chunk, uint64(entries))
	chunk = AppendUint(chunk, collectionFreq)
	chunk = AppendUint(chunk, uint64(newDid-1))
	return chunk
}

// makeStartOfChunk is make_start_of_chunk.
// makeStartOfChunk 是 make_start_of_chunk。
func makeStartOfChunk(newIsLastChunk bool, newFirstDid, newFinalDid uint32) []byte {
	var chunk []byte
	chunk = AppendBool(chunk, newIsLastChunk)
	chunk = AppendUint(chunk, uint64(newFinalDid-newFirstDid))
	return chunk
}

// writeStartOfChunk is write_start_of_chunk: replace the chunk header
// inside tag between the two offsets.
// writeStartOfChunk 是 write_start_of_chunk：替换 tag 中两个偏移之间的块头。
func writeStartOfChunk(tag []byte, startOfChunkHeader, endOfChunkHeader int, isLastChunk bool, firstDidInChunk, lastDidInChunk uint32) []byte {
	hdr := makeStartOfChunk(isLastChunk, firstDidInChunk, lastDidInChunk)
	out := make([]byte, 0, len(tag)-endOfChunkHeader+startOfChunkHeader+len(hdr))
	out = append(out, tag[:startOfChunkHeader]...)
	out = append(out, hdr...)
	out = append(out, tag[endOfChunkHeader:]...)
	return out
}

// flush is PostlistChunkWriter::flush.
// flush 是 PostlistChunkWriter::flush。
func (c *postlistChunkWriter) flush(table plTable) error {
	if !c.started {
		// This chunk is now empty so disappears entirely.
		// 这个块现在为空，所以完全消失。
		if c.isFirstChunk {
			if c.isLastChunk {
				// The only chunk: just delete the tag.
				// 唯一的块：直接删除 tag。
				return table.Delete(c.origKey)
			}
			// The first chunk is to be removed, and there is at least one
			// chunk after it: rewrite the next chunk as the first chunk.
			// 要移除第一个块，且其后至少还有一个块：把下一个块改写为
			// 第一个块。
			if _, err := table.find(c.origKey, 1); err != nil {
				return err
			} else if key := table.Key(); key == nil || !bytesEqual(key, c.origKey) {
				return errors.New("glass: DatabaseCorruptError: The key we're working on has disappeared")
			}
			tag, err := table.tagAtCursor()
			if err != nil {
				return err
			}
			numEnt, collFreq, n := readStartOfFirstChunkTag(tag)
			_ = n
			nextKey, err := table.nextKey()
			if err != nil {
				return err
			}
			if nextKey == nil {
				return errors.New("glass: DatabaseCorruptError: Expected another key but found none")
			}
			newFirstDid, ok := postlistKeyDid(nextKey, c.term)
			if !ok {
				return errors.New("glass: DatabaseCorruptError: Expected another key with the same term name but found a different one")
			}
			tag, err = table.tagAtCursor()
			if err != nil {
				return err
			}
			newLastDid, newIsLast, n2 := readStartOfChunkTag(tag, newFirstDid)
			chunkData := append([]byte(nil), tag[n2:]...)
			if err := table.Delete(append([]byte(nil), nextKey...)); err != nil {
				return err
			}
			newTag := makeStartOfFirstChunk(numEnt, collFreq, newFirstDid)
			newTag = append(newTag, makeStartOfChunk(newIsLast, newFirstDid, newLastDid)...)
			newTag = append(newTag, chunkData...)
			return table.Set(append([]byte(nil), c.origKey...), newTag)
		}
		// Not the first chunk.  Delete it, then if it was the last chunk
		// flag the previous chunk as the last one.
		// 不是第一个块。删除它，如果它原本是最后一个块，则把前一个块
		// 标记为最后一个块。
		if err := table.Delete(c.origKey); err != nil {
			return err
		}
		if c.isLastChunk {
			// Should not find the key we just deleted, but should find the
			// previous chunk.
			// 应该找不到刚删除的键，但应该能找到前一个块。
			found, err := table.find(c.origKey, 1)
			if err != nil {
				return err
			}
			if found {
				return errors.New("glass: DatabaseCorruptError: Glass key not deleted as we expected")
			}
			key := append([]byte(nil), table.Key()...)
			firstDidInChunk, ok := postlistKeyDid(key, c.term)
			if !ok {
				return errors.New("glass: DatabaseCorruptError: Couldn't find chunk before delete chunk")
			}
			tag, err := table.tagAtCursor()
			if err != nil {
				return err
			}
			startOfChunkHeader := 0
			if firstDidInChunk == 0 {
				// The previous chunk is the first chunk (key == term).
				// 前一个块就是第一个块（key == term）。
				var n int
				_, _, n = readStartOfFirstChunkTag(tag)
				firstDidInChunk, n = firstDidOfFirstChunk(tag)
				startOfChunkHeader = n
			}
			lastDidInChunk, _, endOfChunkHeader := readStartOfChunkTag(tag, firstDidInChunk)
			newTag := writeStartOfChunk(tag, startOfChunkHeader, endOfChunkHeader, true, firstDidInChunk, lastDidInChunk)
			return table.Set(key, newTag)
		}
		return nil
	}

	// The chunk still has some items in it.
	// 块中仍然还有一些条目。
	if c.isFirstChunk {
		// Just write this one back to disk under the term key.
		// 直接把它按词的键写回磁盘。
		key := PostlistKey(c.term)
		tag, _, err := table.Get(key)
		if err != nil {
			return err
		}
		numEnt, collFreq, _ := readStartOfFirstChunkTag(tag)
		newTag := makeStartOfFirstChunk(numEnt, collFreq, c.firstDid)
		newTag = append(newTag, makeStartOfChunk(c.isLastChunk, c.firstDid, c.currentDid)...)
		newTag = append(newTag, c.chunk...)
		return table.Set(key, newTag)
	}

	// Not the first chunk.
	// 不是第一个块。
	initialDid, ok := postlistKeyDid(c.origKey, c.term)
	if !ok {
		return errors.New("glass: DatabaseCorruptError: Have invalid key writing to postlist")
	}
	var newKey []byte
	if initialDid != c.firstDid {
		// The first entry changed: the key changes with it.
		// 第一个条目变了：键也随之改变。
		newKey = PostlistChunkKey(c.term, c.firstDid)
		if err := table.Delete(c.origKey); err != nil {
			return err
		}
	} else {
		newKey = append([]byte(nil), c.origKey...)
	}
	tag := makeStartOfChunk(c.isLastChunk, c.firstDid, c.currentDid)
	tag = append(tag, c.chunk...)
	return table.Set(newKey, tag)
}

// bytesEqual compares two keys.
// bytesEqual 比较两个键。
func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// postlistKeyDid parses a postlist key as term + first docid (the native
// code does this inline with check_term_in_key followed by
// unpack_uint_preserving_sort): it reports false when the key does not
// belong to term.  For the first chunk (the key is exactly the term) the
// returned docid is 0.
// postlistKeyDid 把倒排表键解析为 term + 首个 docid（原生代码以内联方式用
// check_term_in_key 加 unpack_uint_preserving_sort 完成）：当键不属于 term
// 时返回 false。对于第一个块（键就是 term 本身），返回的 docid 为 0。
func postlistKeyDid(key []byte, term string) (uint32, bool) {
	if key == nil {
		return 0, false
	}
	if bytesEqual(key, PostlistKey(term)) {
		return 0, true
	}
	kterm, did, ok := parsePostlistChunkKey(key, term == "")
	if !ok || (term != "" && kterm != term) {
		return 0, false
	}
	return did, true
}

// readStartOfFirstChunkTag reads a first chunk's header (termfreq,
// collectionfreq, first docid) and returns the offset after it.
// readStartOfFirstChunkTag 读取第一个块的头部（termfreq、collectionfreq、
// 首个 docid），并返回其后的偏移。
func readStartOfFirstChunkTag(tag []byte) (numEnt uint32, collFreq uint64, n int) {
	r := NewReader(tag)
	numEnt = uint32(r.Uint())
	collFreq = r.Uint()
	return numEnt, collFreq, r.Pos()
}

// firstDidOfFirstChunk reads the first docid stored after a first chunk's
// frequencies.
// firstDidOfFirstChunk 读取第一个块的频率信息之后存储的首个 docid。
func firstDidOfFirstChunk(tag []byte) (uint32, int) {
	v, n := unpackUintAt(tag, 0)
	return v + 1, n
}

// readStartOfChunkTag reads a standard chunk header (is-last, last docid)
// starting at tag[0]; n is the offset after it.
// readStartOfChunkTag 从 tag[0] 开始读取标准块头（是否最后块、最后一个
// docid）；n 为其后的偏移。
func readStartOfChunkTag(tag []byte, firstDid uint32) (lastDid uint32, isLast bool, n int) {
	if len(tag) == 0 {
		return 0, false, 0
	}
	r := NewReader(tag)
	isLast = r.Bool()
	inc := uint32(r.Uint())
	return firstDid + inc, isLast, r.Pos()
}

// getChunk is GlassPostListTable::get_chunk: the chunk of term's posting
// list containing did.  from is nil when did is past the chunk's last
// entry (the chunk's data has then been copied into the writer).  The
// return value is the last docid the caller may merge into this chunk
// (docid(-1) for the last chunk).
// getChunk 是 GlassPostListTable::get_chunk：term 的倒排表中包含 did 的块。
// 当 did 超过该块的最后一个条目时 from 为 nil（此时块的数据已复制进写入器）。
// 返回值是调用方可合并进此块的最后一个 docid（最后一个块为 docid(-1)）。
func getChunk(table plTable, term string, did uint32, adding bool) (maxDid uint32, from *postlistChunkReader, to *postlistChunkWriter, err error) {
	key := PostlistChunkKey(term, did)
	if _, err = table.find(key, 1); err != nil {
		return
	}
	curKey := table.Key()
	firstDidInChunk, ok := postlistKeyDid(curKey, term)
	if !ok {
		if !adding {
			return 0, nil, nil, errors.New("glass: DatabaseCorruptError: Attempted to delete or modify an entry in a non-existent posting list for " + term)
		}
		// The posting list does not exist yet.
		// 倒排表尚不存在。
		return ^uint32(0), nil, newPostlistChunkWriter(nil, true, term, true), nil
	}
	isFirstChunk := firstDidInChunk == 0 || bytesEqual(curKey, PostlistKey(term))
	tag, err := table.tagAtCursor()
	if err != nil {
		return
	}
	pos := 0
	if isFirstChunk {
		var n int
		_, _, n = readStartOfFirstChunkTag(tag)
		firstDidInChunk, pos = firstDidOfFirstChunk(tag[n:])
		pos += n
	} else {
		pos = 0
	}
	lastDidInChunk, isLastChunk, n := readStartOfChunkTag(tag[pos:], firstDidInChunk)
	to = newPostlistChunkWriter(curKey, isFirstChunk, term, isLastChunk)
	if did > lastDidInChunk {
		to.rawAppend(firstDidInChunk, lastDidInChunk, tag[pos+n:])
	} else {
		from = newPostlistChunkReader(firstDidInChunk, tag[pos+n:])
	}
	if isLastChunk {
		return ^uint32(0), from, to, nil
	}
	nextKey, err := table.nextKey()
	if err != nil {
		return
	}
	if nextKey == nil {
		return 0, nil, nil, errors.New("glass: DatabaseCorruptError: Expected another key but found none")
	}
	firstDidOfNextChunk, ok := postlistKeyDid(nextKey, term)
	if !ok {
		return 0, nil, nil, errors.New("glass: DatabaseCorruptError: Expected another key with the same term name but found a different one")
	}
	return firstDidOfNextChunk - 1, from, to, nil
}

// mergeDoclenChanges is GlassPostListTable::merge_doclen_changes.
// mergeDoclenChanges 是 GlassPostListTable::merge_doclen_changes。
func mergeDoclenChanges(table plTable, doclens map[uint32]uint32) error {
	if len(doclens) == 0 {
		return nil
	}
	currentKey := PostlistKey("")
	if _, found, _ := table.Get(currentKey); !found {
		if err := table.Set(currentKey, []byte{0, 0, 0, 0x31, 0}); err != nil {
			return err
		}
	}
	dids := make([]uint32, 0, len(doclens))
	for did := range doclens {
		dids = append(dids, did)
	}
	sort.Slice(dids, func(i, j int) bool { return dids[i] < dids[j] })
	var from *postlistChunkReader
	var to *postlistChunkWriter
	maxDid, from, to, err := getChunk(table, "", dids[0], true)
	if err != nil {
		return err
	}
	for _, did := range dids {
	nextDoclenChunk:
		for from != nil && !from.isAtEnd() {
			copyDid := from.getDocID()
			if copyDid >= did {
				if copyDid == did {
					from.next()
				}
				break
			}
			if err := to.append(table, copyDid, from.getWDF()); err != nil {
				return err
			}
			from.next()
		}
		if (from == nil || from.isAtEnd()) && did > maxDid {
			if err := to.flush(table); err != nil {
				return err
			}
			maxDid, from, to, err = getChunk(table, "", did, false)
			if err != nil {
				return err
			}
			goto nextDoclenChunk
		}
		if newDoclen := doclens[did]; newDoclen != DeletedPosting {
			if err := to.append(table, did, newDoclen); err != nil {
				return err
			}
		}
	}
	return drainAndFlush(table, from, to)
}

// drainAndFlush copies a reader's remaining entries into the writer and
// flushes it (the tail of merge_changes / merge_doclen_changes).
// drainAndFlush 把读取器剩余的条目复制进写入器并刷新它
// （merge_changes / merge_doclen_changes 的尾部）。
func drainAndFlush(table plTable, from *postlistChunkReader, to *postlistChunkWriter) error {
	if from != nil {
		for !from.isAtEnd() {
			if err := to.append(table, from.getDocID(), from.getWDF()); err != nil {
				return err
			}
			from.next()
		}
	}
	return to.flush(table)
}

// mergeChanges is GlassPostListTable::merge_changes.
// mergeChanges 是 GlassPostListTable::merge_changes。
func mergeChanges(table plTable, term string, changes *PostingChanges) error {
	// Update the first chunk's header with the frequency deltas.
	// 用频率增量更新第一个块的头部。
	{
		currentKey := PostlistKey(term)
		tag, _, err := table.Get(currentKey)
		if err != nil {
			return err
		}
		headerEnd := 0
		termfreq, collfreq := uint32(0), int64(0)
		firstdid, lastdid := uint32(1), uint32(1)
		islast := true
		if len(tag) != 0 {
			var n, n2 int
			var cf uint64
			termfreq, cf, n = readStartOfFirstChunkTag(tag)
			collfreq = int64(cf)
			firstdid, n2 = firstDidOfFirstChunk(tag[n:])
			var n3 int
			lastdid, islast, n3 = readStartOfChunkTag(tag[n+n2:], firstdid)
			headerEnd = n + n2 + n3
		}
		termfreq += uint32(changes.tfDelta)
		if termfreq == 0 {
			if islast {
				return table.Delete(currentKey)
			}
			// MutableGlassCursor: delete the first chunk and every
			// continuation chunk of the term.
			// MutableGlassCursor：删除该词的第一个块及所有续接块。
			found, err := table.find(currentKey, 1)
			if err != nil {
				return err
			}
			if !found {
				return nil // Reduce damage!（中文：尽量减少破坏！）
			}
			for {
				key := append([]byte(nil), table.Key()...)
				if _, ok := postlistKeyDid(key, term); !ok {
					break
				}
				if err := table.Delete(key); err != nil {
					return err
				}
				next, err := table.nextKey()
				if err != nil {
					return err
				}
				if next == nil {
					break
				}
			}
			return nil
		}
		collfreq += changes.cfDelta
		newhdr := makeStartOfFirstChunk(termfreq, uint64(collfreq), firstdid)
		newhdr = append(newhdr, makeStartOfChunk(islast, firstdid, lastdid)...)
		newTag := newhdr
		if headerEnd != len(tag) {
			newTag = make([]byte, 0, len(newhdr)+len(tag)-headerEnd)
			newTag = append(newTag, newhdr...)
			newTag = append(newTag, tag[headerEnd:]...)
		}
		if err := table.Set(currentKey, newTag); err != nil {
			return err
		}
	}

	dids := changes.sortedDids()
	var from *postlistChunkReader
	var to *postlistChunkWriter
	maxDid, from, to, err := getChunk(table, term, dids[0], false)
	if err != nil {
		return err
	}
	for _, did := range dids {
	nextChunk:
		for from != nil && !from.isAtEnd() {
			copyDid := from.getDocID()
			if copyDid >= did {
				if copyDid == did {
					from.next()
				}
				break
			}
			if err := to.append(table, copyDid, from.getWDF()); err != nil {
				return err
			}
			from.next()
		}
		if (from == nil || from.isAtEnd()) && did > maxDid {
			if err := to.flush(table); err != nil {
				return err
			}
			maxDid, from, to, err = getChunk(table, term, did, false)
			if err != nil {
				return err
			}
			goto nextChunk
		}
		if newWdf := changes.plChanges[did]; newWdf != DeletedPosting {
			if err := to.append(table, did, newWdf); err != nil {
				return err
			}
		}
	}
	return drainAndFlush(table, from, to)
}

// memTable is an in-memory table with the Writer's cursor interface, so the
// posting-list merge can be exercised without a file (EncodePostingList).
// memTable 是带有 Writer 游标接口的内存表，使倒排表合并可以脱离文件测试
// （EncodePostingList）。
type memTable struct {
	keys []string
	tags map[string][]byte
	pos  int // cursor position, -1 before the first key（中文：游标位置，在第一个键之前为 -1）
}

func newMemTable() *memTable { return &memTable{tags: map[string][]byte{}, pos: -1} }

func (m *memTable) locate(key []byte) int {
	return sort.SearchStrings(m.keys, string(key))
}

func (m *memTable) find(key []byte, comp int) (bool, error) {
	i := m.locate(key)
	if i < len(m.keys) && m.keys[i] == string(key) {
		m.pos = i
		return true, nil
	}
	m.pos = i - 1
	return false, nil
}

func (m *memTable) Key() []byte {
	if m.pos < 0 || m.pos >= len(m.keys) {
		return nil
	}
	return []byte(m.keys[m.pos])
}

func (m *memTable) tagAtCursor() ([]byte, error) {
	return append([]byte(nil), m.tags[m.keys[m.pos]]...), nil
}

func (m *memTable) nextKey() ([]byte, error) {
	m.pos++
	if m.pos >= len(m.keys) {
		return nil, nil
	}
	return []byte(m.keys[m.pos]), nil
}

func (m *memTable) Get(key []byte) ([]byte, bool, error) {
	tag, ok := m.tags[string(key)]
	return tag, ok, nil
}

func (m *memTable) Set(key, tag []byte) error {
	k := string(key)
	if _, ok := m.tags[k]; !ok {
		m.keys = append(m.keys, k)
		sort.Strings(m.keys)
	}
	m.tags[k] = append([]byte(nil), tag...)
	return nil
}

func (m *memTable) Delete(key []byte) error {
	k := string(key)
	if _, ok := m.tags[k]; ok {
		delete(m.tags, k)
		for i := range m.keys {
			if m.keys[i] == k {
				m.keys = append(m.keys[:i], m.keys[i+1:]...)
				break
			}
		}
	}
	return nil
}

// entries returns the stored chunks in key order.
// entries 按键顺序返回存储的块。
func (m *memTable) entries() (firstKey, firstTag []byte, keys, tags [][]byte) {
	for i, k := range m.keys {
		if i == 0 {
			firstKey, firstTag = []byte(k), m.tags[k]
		} else {
			keys = append(keys, []byte(k))
			tags = append(tags, m.tags[k])
		}
	}
	return
}
