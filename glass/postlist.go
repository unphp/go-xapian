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
// 中文说明：本文件从 xapian-core 2.2.1 移植了 backends/glass/glass_postlist.h、
// backends/glass/glass_postlist.cc（读取侧：GlassPostList，以及
// GlassPostListTable 的 get_freqs/get_doclength/document_exists/
// get_used_docid_range）。写入侧（merge_changes、PostlistChunkWriter、
// get_chunk）在 writer.go 和 postlist_merge.go 中移植。

package glass

import (
	"errors"
	"fmt"
	"sync/atomic"
)

// ErrPostlistDataRanOut is report_read_error(nullptr): the tag ended early.
// ErrPostlistDataRanOut 对应 report_read_error(nullptr)：标签（tag）提前结束。
var ErrPostlistDataRanOut = errors.New("glass: Data ran out unexpectedly when reading posting list")

// ErrPostlistValueTooLarge is report_read_error(pos): a varint did not fit.
// ErrPostlistValueTooLarge 对应 report_read_error(pos)：varint 放不下。
var ErrPostlistValueTooLarge = errors.New("glass: Value in posting list too large")

// GlassMaxDocID is GLASS_MAX_DOCID, the largest document id glass can store.
// GlassMaxDocID 即 GLASS_MAX_DOCID，glass 能存储的最大文档 ID。
const GlassMaxDocID = ^uint32(0)

// reportReadError mirrors report_read_error.  The Reader reports a single
// CorruptError for both native cases ("data ran out" and "value too large");
// its message says which.
// reportReadError 对应 report_read_error。对于原生代码中的两种情况（“数据提前
// 结束”和“值过大”），Reader 都报告同一个 CorruptError；具体是哪种情况由错误消息
// 说明。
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
// getTermFromKey 从倒排表 key 中读取一个词（get_term_from_key：
// unpack_string_preserving_sort）。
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
// checkTermInKeyLite 判断 *pos 处的 key 是否属于 term 的倒排表
// （check_term_in_key_lite）。空词表示文档长度（doclen）列表，其 key 为
// "\0\xe0"。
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
	// 只有当倒排表完全不存在时才会失败。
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
// PostList 是 glass 倒排表（postlist table）中单个词的倒排表
// （class GlassPostList : public LeafPostList）。
//
// 倒排表的格式如下：
//
//	分成若干块。第一块的 key 是词名（编码为 长度 : 名称）。后续块的 key
//	与之相同，后面再跟该块中第一个文档的文档 ID（编码为表示长度的首字节，
//	然后是 docid）。
//
//	一个块（第一块除外）包含：
//
//	1)  bool——若这是最后一块则为 true。
//	2)  块内最后一个 docid 与第一个 docid 之差。
//	3)  第一项的 wdf。
//	4)  到下一项的 docid 增量，随后是该下一项的 wdf。
//	5)  重复 (4)。
//
//	第一块以条目数、集合频率（collection frequency）、第一个文档的 docid
//	开始，接着是标准块的头部。
//
// 一个 PostList 拥有一个 B 树游标；它不是并发安全的。
type PostList struct {
	// postlist is the table being read (this_db->postlist_table); positions
	// is this_db->position_table, used by ReadPositionList.
	// postlist 是正在读取的表（this_db->postlist_table）；positions 是
	// this_db->position_table，供 ReadPositionList 使用。
	postlist  *Table
	positions *Table

	// positionList is the reusable position list
	// (GlassPostList::positionlist), created lazily by ReadPositionList.
	// positionList 是可复用的位置列表（GlassPostList::positionlist），由
	// ReadPositionList 惰性创建。
	positionList *RePositionList
	// allDocsMode marks the doclen list used as GlassAllDocsPostList: term
	// frequency forced to the document count, wdf 1 and no positions.
	// allDocsMode 标记该 doclen 列表被用作 GlassAllDocsPostList：词频强制为文档数，
	// wdf 为 1，且没有位置信息。
	allDocsMode bool

	term     string
	termfreq uint32
	collfreq uint32

	// haveStarted is whether we've started reading the list yet.
	// haveStarted 表示是否已经开始读取该列表。
	haveStarted bool
	// isLastChunk is true if this is the last chunk.
	// isLastChunk 表示当前是否为最后一块。
	isLastChunk bool
	// isAtEnd is whether we've run off the end of the list yet.
	// isAtEnd 表示是否已经读到列表末尾。
	isAtEnd bool
	// allDocs is true for the PostList of the doc lengths (term ""), which
	// is keyed "\0\xe0" instead of by term.
	// allDocs 对文档长度列表（term 为 ""）的 PostList 为 true，该列表的 key 为
	// "\0\xe0" 而不是词名。
	allDocs bool

	cursor *Cursor

	// tag is the current chunk's tag; pos is the position of iteration
	// through it (pos == len(tag) is the native pos == end).
	// tag 是当前块的标签；pos 是在其中迭代的位置（pos == len(tag) 对应原生代码的
	// pos == end）。
	tag []byte
	// owned: opened for the match in progress (Table.BeginMatch); pooled:
	// sitting in postListPool.
	// owned：为当前正在进行的匹配而打开（Table.BeginMatch）；pooled：正位于
	// postListPool 中。
	owned  bool
	pooled bool
	// gen changes each time the list is recycled to the pool (a registration
	// of it made before is stale).
	// 每次列表被回收进池时 gen 都会变化（此前对它做的注册即失效）。
	gen uint32
	// tagBuf is the storage behind tag (reused by TagAppend).
	// tagBuf 是 tag 的底层存储（由 TagAppend 复用）。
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
	// err 是第一个读取错误（原生代码在相同位置抛出 DatabaseCorruptError 或
	// DatabaseModifiedError）；一旦设置，列表即处于末尾。
	err error
}

// newPostList is GlassPostList::GlassPostList(this_db, term, keep_reference)
// followed by init().  The cursor is created on the postlist table.
// newPostList 对应 GlassPostList::GlassPostList(this_db, term, keep_reference)
// 之后再调用 init()。游标创建在倒排表上。
func newPostList(postlist, positions *Table, term string, cursor *Cursor, owned bool) *PostList {
	var pl *PostList
	select {
	case pl = <-postListPool:
		// Reset every field except gen and tagBuf.  gen must not be written:
		// another match's EndMatch may load it atomically to notice that the
		// list was recycled (registrations of the previous incarnation are
		// stale).
		// 重置除 gen 和 tagBuf 之外的每个字段。gen 不能写入：另一场匹配的 EndMatch
		// 可能以原子方式加载它，以发现该列表已被回收（上一世代的注册已失效）。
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
		// 归当前正在进行的匹配所有（参见 BeginMatch）。
		postlist.matchPls = append(postlist.matchPls, plRef{pl: pl, gen: pl.gen})
		pl.owned = true
	}
	pl.init()
	return pl
}

// OpenPostList opens the posting list of term (GlassDatabase::open_post_list
// for a term that exists; a missing term yields a list that is at_end with
// termfreq 0, exactly as GlassPostList::init does).
// OpenPostList 打开 term 的倒排表（对应 GlassDatabase::open_post_list 处理已存在
// 的词；词不存在时返回的列表处于 at_end 且 termfreq 为 0，与 GlassPostList::init
// 的行为完全一致）。
func OpenPostList(postlist, positions *Table, term string) *PostList {
	return newPostList(postlist, positions, term, postlist.Cursor(), true)
}

// OpenPostListPersistent opens a posting list that outlives the match in
// progress (the database's doclength list, GlassDatabase::doclen_pls): it is
// not owned by the match tree, so EndMatch neither releases nor recycles it.
// OpenPostListPersistent 打开的生命周期长于当前匹配的倒排表（数据库的
// doclength 列表，GlassDatabase::doclen_pls）：它不归匹配树所有，因此 EndMatch
// 既不会释放也不会回收它。
func OpenPostListPersistent(postlist, positions *Table, term string) *PostList {
	return newPostList(postlist, positions, term, postlist.Cursor(), false)
}

// init positions the list on the first entry of the first chunk
// (GlassPostList::init).
// init 把列表定位到第一块的第一个条目（GlassPostList::init）。
func (pl *PostList) init() {
	key := PostlistKey(pl.term)
	exact, err := pl.cursor.FindGE(key)
	if err != nil {
		panic(err)
	}
	if !exact {
		// postlist for term not found
		// 未找到该词的倒排表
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
		// 从一开始就处于末尾：不需要游标的缓冲区（对应不存在的词的 ~GlassPostList）。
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
	// 即使只有一个条目（此时 wdf == collfreq）或 collfreq 为 0（于是 wdf 也为 0），
	// 这里仍然成立。但如果这是 doclen 列表（term.empty()），则 collfreq 为 0 而
	// “wdf”是第一个文档的长度。这种情况下我们不使用 wdf_upper_bound，因此直接设为 0，
	// 避免无符号溢出。
	if pl.term == "" {
		pl.wdfUpperBound = 0
	} else {
		pl.wdfUpperBound = maxUint32(pl.collfreq-pl.wdf, pl.wdf)
	}
}

// readStartOfFirstChunk reads the term frequency, collection frequency and
// the first docid of the first chunk (read_start_of_first_chunk).  A nil
// pointer is not filled in.
// readStartOfFirstChunk 读取词频、集合频率以及第一块的第一个 docid
// （read_start_of_first_chunk）。值为 nil 的指针不会被填充。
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
// readStartOfChunk 读取块的是否为最后一块标志与该块最后一个 docid
// （read_start_of_chunk）。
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
// unpackUint 是 pack_uint 的解码器，直接作用于 b[i:]：每字节 7 位，小端，除最后
// 一个字节外第 7 位均置位。遇到被截断的值时报告 ok = false（与 Reader.Uint 记录
// 错误的条件相同）。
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
			// 超过 10 个字节：该值放不下（对应 Reader.Uint 的“varint too long”）。
			return 0, 0, false
		}
	}
}

// readDidIncrease advances did by the next delta (read_did_increase).  The
// varint is decoded in place: read_did_increase is the innermost loop of a
// posting-list scan and must not allocate.
// readDidIncrease 按下一个增量推进 did（read_did_increase）。varint 原地解码：
// read_did_increase 是倒排表扫描的最内层循环，不能分配内存。
func (pl *PostList) readDidIncrease(did *uint32) {
	inc, n, ok := unpackUint(pl.tag, pl.pos)
	if !ok {
		pl.readErrorAt(pl.pos, "truncated varint")
	}
	pl.pos += n
	*did += uint32(inc) + 1
}

// readWDF reads the wdf of the current entry (read_wdf); nil skips it.
// readWDF 读取当前条目的 wdf（read_wdf）；传入 nil 则跳过。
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
// readError 对应会抛出异常的 report_read_error。
func (pl *PostList) readError(r *Reader) {
	panic(reportReadError(r))
}

// readErrorAt is readError for an in-place decode at tag offset pos.
// readErrorAt 是 readError 针对在 tag 偏移 pos 处原地解码的版本。
func (pl *PostList) readErrorAt(pos int, msg string) {
	panic(postlistCorrupt(pl.term, msg))
}

// ReadFreqs reads the term frequency and collection frequency at the start of
// a first chunk (GlassPostList::read_freqs).  pos is advanced.
// ReadFreqs 读取第一块开头的词频与集合频率（GlassPostList::read_freqs）。pos 会
// 被推进。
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
// Term 返回该词（LeafPostList::get_term）。
func (pl *PostList) Term() string { return pl.term }

// GetTermfreq returns the number of documents in the list
// (PostList::get_termfreq).
// GetTermfreq 返回列表中的文档数（PostList::get_termfreq）。
func (pl *PostList) GetTermfreq() uint32 { return pl.termfreq }

// GetCollfreq returns the collection frequency (LeafPostList::get_collfreq).
// GetCollfreq 返回集合频率（LeafPostList::get_collfreq）。
func (pl *PostList) GetCollfreq() uint32 { return pl.collfreq }

// nextInChunk moves to the next item in the chunk if possible, returning
// false at the end of the chunk (GlassPostList::next_in_chunk).
// nextInChunk 尽可能移动到块中的下一个条目，到达块末尾时返回 false
// （GlassPostList::next_in_chunk）。
func (pl *PostList) nextInChunk() bool {
	defer InstrTime(5)()
	if pl.pos == len(pl.tag) {
		return false
	}
	pl.readDidIncrease(&pl.did)
	pl.readWDF(&pl.wdf)
	// Either not at last doc in chunk, or pos == end, but not both.
	// 要么不在块内最后一个文档，要么 pos == end，但二者不能同时成立。
	if pl.did > pl.lastDidInChunk || (pl.did == pl.lastDidInChunk && pl.pos != len(pl.tag)) ||
		(pl.pos == len(pl.tag) && pl.did != pl.lastDidInChunk) {
		panic(postlistCorrupt(pl.term, "chunk did range"))
	}
	return true
}

// nextChunk moves to the next chunk, setting isAtEnd when there is none
// (GlassPostList::next_chunk).
// nextChunk 移动到下一块，没有下一块时设置 isAtEnd（GlassPostList::next_chunk）。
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
	// 检查是否仍在同一个倒排表中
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
// keyTerm 是后续块 key 中的词部分：doclen 列表以空词为 key
// （all_docs ? string_view() : term）。
func (pl *PostList) keyTerm() string {
	if pl.allDocs {
		return ""
	}
	return pl.term
}

// Next moves to the next document (GlassPostList::next).  The first call
// yields the first entry.  wMin is unused for leaf lists.
// Next 移动到下一个文档（GlassPostList::next）。首次调用产出第一个条目。
// 对于叶子列表，wMin 不使用。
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
// Release 即 ~GlassPostList：列表的游标把叶缓冲区归还到表的池中。此后不得再
// 使用该列表。
func (pl *PostList) Release() {
	pl.releaseCursor()
	if pl.positionList != nil {
		// ~GlassRePositionList: its cursor goes with the list.
		// ~GlassRePositionList：它的游标随列表一起释放。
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
// releaseCursor 把游标的块缓冲区归还到池中。匹配中的列表一到末尾就立刻执行此
// 操作：PostListTree 会立即删除耗尽的 GlassPostList（~GlassPostList），其块回到
// malloc 供下一个列表使用，而不是等到匹配结束。
func (pl *PostList) releaseCursor() {
	if pl.cursor != nil {
		pl.cursor.release()
		cursorRecycle(pl.cursor)
		pl.cursor = nil
	}
}

// postListPool is malloc's free list for posting lists (new GlassPostList /
// delete pl): a released list keeps its tag buffer for the next.
// postListPool 是倒排表的内存空闲链表（对应 new GlassPostList / delete pl）：
// 被释放的列表会保留其 tag 缓冲区供下一次使用。
var postListPool = make(chan *PostList, 256)

// recycle puts a released list back (once: the pool drops a second copy).
// recycle 把已释放的列表放回池中（只放一次：池会丢弃重复的第二份）。
func (pl *PostList) recycle() {
	if pl.pooled {
		return
	}
	pl.pooled = true
	// gen is read by another match's EndMatch when this list was still
	// registered there: the read and this increment must be atomic.
	// 当该列表仍注册在另一场匹配中时，其 EndMatch 会读取 gen：该读取与这里的自增
	// 必须是原子的。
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
// releaseIfEnded 由匹配中列表的各移动方法调用。
func (pl *PostList) releaseIfEnded() {
	if pl.owned && pl.isAtEnd {
		pl.releaseCursor()
	}
}

// Err reports the first read error of the list (nil otherwise).
// Err 报告列表的第一个读取错误（没有则为 nil）。
func (pl *PostList) Err() error { return pl.err }

// guard runs fn, turning the panic a read error raises (the native code
// throws) into the list's sticky error.
// guard 运行 fn，把读取错误引发的 panic（原生代码中为抛出异常）转换为列表的
// 粘性错误。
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
// AtEnd 报告是否已越过列表末尾（GlassPostList::at_end）。
func (pl *PostList) AtEnd() bool { return pl.isAtEnd }

// GetDocID returns the current docid; AtEnd must be false.
// GetDocID 返回当前 docid；调用时 AtEnd 必须为 false。
func (pl *PostList) GetDocID() uint32 { return pl.did }

// GetWDF returns the within-document frequency of the term in the current
// document (for the doclen list, the document length).
// GetWDF 返回该词在当前文档中的文档内频率（对于 doclen 列表，即文档长度）。
func (pl *PostList) GetWDF() uint32 { return pl.wdf }

// SetAllDocs turns the doclen list into GlassAllDocsPostList(doccount).
// SetAllDocs 把 doclen 列表转换为 GlassAllDocsPostList(doccount)。
func (pl *PostList) SetAllDocs(doccount uint32) {
	pl.termfreq = doccount
	pl.allDocsMode = true
}

// AllDocs reports whether this is an all-documents list.
// AllDocs 报告这是否是全部文档列表。
func (pl *PostList) AllDocs() bool { return pl.allDocsMode }

// currentChunkContains reports whether desiredDid lies in the range covered
// by the current chunk (GlassPostList::current_chunk_contains).
// currentChunkContains 报告 desiredDid 是否落在当前块覆盖的范围内
// （GlassPostList::current_chunk_contains）。
func (pl *PostList) currentChunkContains(desiredDid uint32) bool {
	return desiredDid >= pl.firstDidInChunk && desiredDid <= pl.lastDidInChunk
}

// moveToChunkContaining moves to the chunk whose starting docid is
// <= desiredDid and the next chunk's starting docid is > desiredDid
// (GlassPostList::move_to_chunk_containing).
// moveToChunkContaining 移动到这样一个块：其起始 docid <= desiredDid，且下一块的
// 起始 docid > desiredDid（GlassPostList::move_to_chunk_containing）。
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
	// 检查是否仍在同一个倒排表中
	if !checkTermInKeyLite(key, &keypos, pl.keyTerm()) {
		// This should only happen if the postlist doesn't exist at all.
		// 这应当只会在倒排表完全不存在时发生。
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
		// 位于第一块
		pl.did = pl.readStartOfFirstChunk(nil, nil)
	} else {
		// In normal chunk
		// 位于普通块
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
	// 这是可能的，因为 desired_did 可能位于本块末尾之后、下一块开始之前。
	if desiredDid > pl.lastDidInChunk {
		pl.nextChunk()
	}
}

// moveForwardInChunkToAtLeast scans forward in the current chunk for
// desiredDid, returning false if the end of the chunk is reached
// (GlassPostList::move_forward_in_chunk_to_at_least).
// moveForwardInChunkToAtLeast 在当前块中向前扫描查找 desiredDid，到达块末尾时
// 返回 false（GlassPostList::move_forward_in_chunk_to_at_least）。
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
			// 直接跳过 wdf 比解码它更快。
			pl.readWDF(nil)
		}
		// If we hit the end of the chunk then last_did_in_chunk must be wrong.
		// 如果到达块末尾，那么 last_did_in_chunk 一定不对。
		panic(postlistCorrupt(pl.term, "did past last_did_in_chunk"))
	}
	pl.pos = len(pl.tag)
	return false
}

// SkipTo moves to the next document with docid >= desiredDid
// (GlassPostList::skip_to).
// SkipTo 移动到下一个 docid >= desiredDid 的文档（GlassPostList::skip_to）。
func (pl *PostList) SkipTo(desiredDid uint32, wMin float64) error {
	if pl.err != nil {
		return pl.err
	}
	err := pl.guard(func() { pl.skipTo(desiredDid, wMin) })
	pl.releaseIfEnded()
	return err
}

// skipTo is GlassPostList::skip_to proper.
// skipTo 是 GlassPostList::skip_to 本身。
func (pl *PostList) skipTo(desiredDid uint32, wMin float64) {
	defer InstrTime(7)()
	_ = wMin
	// We've started now - if we hadn't already, we're already positioned
	// at start so there's no need to actually do anything.
	// 现在算已开始——如果之前还没开始，我们本来就位于起始位置，因此无需做任何事。
	pl.haveStarted = true

	// Don't skip back, and don't need to do anything if already there.
	// 不要向后跳，若已经在该位置则无需处理。
	if pl.isAtEnd || desiredDid <= pl.did {
		return
	}

	// Move to correct chunk
	// 移动到正确的块
	if !pl.currentChunkContains(desiredDid) {
		pl.moveToChunkContaining(desiredDid)
		// Might be at_end now, so we need to check before trying to move
		// forward in chunk.
		// 现在可能已 at_end，因此在尝试在块内向前移动前需要检查。
		if pl.isAtEnd {
			return
		}
	}

	// Move to correct position in chunk
	// 移动到块内正确的位置
	if !pl.moveForwardInChunkToAtLeast(desiredDid) {
		panic(postlistCorrupt(pl.term, "skip_to past end of chunk"))
	}
}

// JumpTo is used for looking up doclens: it moves to desiredDid and reports
// whether that docid has an entry (GlassPostList::jump_to).
// JumpTo 用于查找文档长度：它移动到 desiredDid 并报告该 docid 是否有条目
// （GlassPostList::jump_to）。
func (pl *PostList) JumpTo(desiredDid uint32) bool {
	if pl.err != nil {
		return false
	}
	var ok bool
	_ = pl.guard(func() { ok = pl.jumpTo(desiredDid) })
	return ok
}

// jumpTo is GlassPostList::jump_to proper.
// jumpTo 是 GlassPostList::jump_to 本身。
func (pl *PostList) jumpTo(desiredDid uint32) bool {
	// We've started now - if we hadn't already, we're already positioned
	// at start so there's no need to actually do anything.
	// 现在算已开始——如果之前还没开始，我们本来就位于起始位置，因此无需做任何事。
	pl.haveStarted = true

	// If the list is empty, give up right away.
	// 如果列表为空，立即放弃。
	if pl.tag == nil {
		return false
	}

	// Move to correct chunk, or reload the current chunk to go backwards in it
	// 移动到正确的块，或者重新加载当前块以便在其中向后移动
	if pl.isAtEnd || !pl.currentChunkContains(desiredDid) || desiredDid < pl.did {
		// Clear is_at_end flag since we can rewind.
		// 由于可以回退，清除 is_at_end 标志。
		pl.isAtEnd = false

		pl.moveToChunkContaining(desiredDid)
		// Might be at_end now, so we need to check before trying to move
		// forward in chunk.
		// 现在可能已 at_end，因此在尝试在块内向前移动前需要检查。
		if pl.isAtEnd {
			return false
		}
	}

	// Move to correct position in chunk.
	// 移动到块内正确的位置。
	if !pl.moveForwardInChunkToAtLeast(desiredDid) {
		return false
	}
	return desiredDid == pl.did
}

// GetDocIDRange returns the first docid of the list and the last docid of the
// last chunk (GlassPostList::get_docid_range).  Conventions of the Go port:
// an empty list is (1, 0); an unknown last docid (the last chunk was never
// read) is ^uint32(0), the native caller-supplied default docid(-1).
// GetDocIDRange 返回列表的起始 docid 以及最后一块的最后一个 docid
// （GlassPostList::get_docid_range）。Go 移植版的约定：空列表为 (1, 0)；未知的
// 最后一个 docid（从未读取最后一块）为 ^uint32(0)，对应原生调用方传入的默认
// docid(-1)。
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
// GetWDFUpperBound 返回此列表中 wdf 的上界（GlassPostList::get_wdf_upper_bound；
// 对 doclen 列表无意义）。
func (pl *PostList) GetWDFUpperBound() uint32 { return pl.wdfUpperBound }

// ReadPositionList gets the list of positions of the term in the current
// document, reusing one GlassRePositionList across calls
// (GlassPostList::read_position_list).
// ReadPositionList 获取该词在当前文档中的位置列表，跨调用复用同一个
// GlassRePositionList（GlassPostList::read_position_list）。
func (pl *PostList) ReadPositionList() (PositionList, error) {
	if pl.allDocsMode {
		return nil, ErrAllDocsPositions
	}
	if pl.positions == nil {
		return nil, ErrClosed
	}
	// Lazily create positionlist to avoid the size cost for the common
	// case where we don't want positional data.
	// 惰性创建 positionlist，以避免在通常不需要位置数据的情况下付出（对象）大小
	// 上的开销。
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
// OpenPositionList 以独立对象的形式获取该词在当前文档中的位置列表
// （GlassPostList::open_position_list）。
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
// Description 是 GlassPostList::get_description。
func (pl *PostList) Description() string {
	return fmt.Sprintf("%s:%d", pl.term, pl.termfreq)
}

// OpenNearbyPostList opens the postlist of term_ reusing this list's cursor
// position (GlassPostList::open_nearby_postlist): the new list starts a
// cursor at the current key, which is cheaper than a root descent when the
// terms are adjacent.  ok is false when term_ is the doclen list; pl is nil
// when term_ does not exist.
// OpenNearbyPostList 复用本列表的游标位置打开 term_ 的倒排表
// （GlassPostList::open_nearby_postlist）：新列表从当前 key 处启动游标，当词相邻
// 时比从根下沉更省。term_ 为 doclen 列表时 ok 为 false；term_ 不存在时 pl 为 nil。
func (pl *PostList) OpenNearbyPostList(term string) (nearby *PostList, ok bool) {
	defer InstrTime(9)()
	if term == "" {
		return nil, false
	}
	// cursor->clone(): a new cursor on the current key sharing the path
	// blocks.
	// cursor->clone()：在当前 key 上创建一个共享路径块的新游标。
	nearby = newPostList(pl.postlist, pl.positions, term, pl.cursor.Clone(), true)
	if nearby.GetTermfreq() == 0 {
		return nil, true
	}
	return nearby, true
}

// PostlistFreqs are the statistics of one term (GlassPostListTable::get_freqs).
// PostlistFreqs 是单个词的统计信息（GlassPostListTable::get_freqs）。
type PostlistFreqs struct {
	TermFreq uint32
	CollFreq uint32
	WdfUB    uint32
}

// GetFreqs returns the frequencies for a term
// (GlassPostListTable::get_freqs); a missing term reports zeros.
// GetFreqs 返回某个词的频率（GlassPostListTable::get_freqs）；不存在的词返回
// 全零。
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
// GetDoclength 通过表缓存的 doclen 倒排表返回文档 did 的长度
// （GlassPostListTable::get_doclength 在读取错误时抛出异常）：ok 为 false 时请
// 检查列表的 Err()。
func GetDoclength(doclenPl *PostList, did uint32) (length uint32, ok bool) {
	if !doclenPl.JumpTo(did) {
		return 0, false
	}
	return doclenPl.GetWDF(), true
}

// DocumentExists checks whether document did has a length entry
// (GlassPostListTable::document_exists).
// DocumentExists 检查文档 did 是否有长度条目
// （GlassPostListTable::document_exists）。
func DocumentExists(doclenPl *PostList, did uint32) bool {
	return doclenPl.JumpTo(did)
}

// GetUsedDocIDRange returns the first and last document ids in use
// (GlassPostListTable::get_used_docid_range); both are 0 for an empty
// database.
// GetUsedDocIDRange 返回在用文档 ID 的最小值与最大值
// （GlassPostListTable::get_used_docid_range）；空数据库时两者均为 0。
func GetUsedDocIDRange(postlist *Table) (first, last uint32, err error) {
	cur := postlist.Cursor()
	exact, err := cur.FindGE(PostlistKey(""))
	if err != nil {
		return 0, 0, err
	}
	if !exact {
		// Empty database.
		// 空数据库。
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
	// 检查是否仍在同一个倒排表中
	if !checkTermInKeyLite(key, &keypos, "") {
		// Shouldn't happen - we already handled the empty database case above.
		// 不应发生——上面已经处理了空数据库的情况。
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
		// 位于普通块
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
// unpackUintPreservingSort 从 key[*pos:] 读取 pack_uint_preserving_sort
// （unpack_uint_preserving_sort）。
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
// AllDocsPostList 是包含所有文档的倒排表（class GlassAllDocsPostList）：即
// doclen 列表（term 为 ""），其中词频强制为文档数，wdf 为 1，且没有位置信息。
type AllDocsPostList struct {
	PostList
	allDocs bool
}

// NewAllDocsPostList is GlassAllDocsPostList(db, doccount).
// NewAllDocsPostList 是 GlassAllDocsPostList(db, doccount)。
func NewAllDocsPostList(postlist, positions *Table, doccount uint32) *AllDocsPostList {
	/* For an all documents postlist the term frequency is the number of
	 * documents in the database (which is more efficient than adding an
	 * extra slot to store the term frequency for a dummy term).
	 */
	// 对于全部文档的倒排表，词频就是数据库中的文档数（这比为虚拟词增加一个额外
	// 槽位来存储词频更高效）。
	pl := OpenPostList(postlist, positions, "")
	pl.termfreq = doccount
	return &AllDocsPostList{PostList: *pl, allDocs: true}
}

// GetWDF is GlassAllDocsPostList::get_wdf.
// GetWDF 是 GlassAllDocsPostList::get_wdf。
func (pl *AllDocsPostList) GetWDF() uint32 { return 1 }

// ErrAllDocsPositions is GlassAllDocsPostList::read_position_list.
// ErrAllDocsPositions 是 GlassAllDocsPostList::read_position_list。
var ErrAllDocsPositions = errors.New("glass: InvalidOperationError: GlassAllDocsPostList::read_position_list() not meaningful")

// ReadPositionList is not meaningful for all-documents lists.
// 对全部文档列表而言，ReadPositionList 没有意义。
func (pl *AllDocsPostList) ReadPositionList() (PositionList, error) {
	return nil, ErrAllDocsPositions
}

// OpenPositionList is not meaningful for all-documents lists.
// 对全部文档列表而言，OpenPositionList 没有意义。
func (pl *AllDocsPostList) OpenPositionList() (PositionList, error) {
	return nil, ErrAllDocsPositions
}

// Description is GlassAllDocsPostList::get_description.
// Description 是 GlassAllDocsPostList::get_description。
func (pl *AllDocsPostList) Description() string {
	return "GlassAllDocsPostList(doccount=" + uitoa(pl.termfreq) + ")"
}

// ContiguousAllDocsPostList is the posting list of documents 1..doccount
// used when every docid is in use (backends/contiguousalldocspostlist.h):
// no table access at all.
// ContiguousAllDocsPostList 是文档 1..doccount 的倒排表，在所有 docid 都在用时
// 使用（backends/contiguousalldocspostlist.h）：完全不需要访问表。
type ContiguousAllDocsPostList struct {
	did      uint32
	termfreq uint32
}

// NewContiguousAllDocsPostList is ContiguousAllDocsPostList(doccount).
// NewContiguousAllDocsPostList 是 ContiguousAllDocsPostList(doccount)。
func NewContiguousAllDocsPostList(doccount uint32) *ContiguousAllDocsPostList {
	return &ContiguousAllDocsPostList{termfreq: doccount}
}

// GetTermfreq is PostList::get_termfreq.
// GetTermfreq 是 PostList::get_termfreq。
func (pl *ContiguousAllDocsPostList) GetTermfreq() uint32 { return pl.termfreq }

// GetDocID is ContiguousAllDocsPostList::get_docid.
// GetDocID 是 ContiguousAllDocsPostList::get_docid。
func (pl *ContiguousAllDocsPostList) GetDocID() uint32 { return pl.did }

// GetWDF is ContiguousAllDocsPostList::get_wdf.
// GetWDF 是 ContiguousAllDocsPostList::get_wdf。
func (pl *ContiguousAllDocsPostList) GetWDF() uint32 { return 1 }

// Next is ContiguousAllDocsPostList::next.
// Next 是 ContiguousAllDocsPostList::next。
func (pl *ContiguousAllDocsPostList) Next(wMin float64) error {
	if pl.did == pl.termfreq {
		pl.did = 0
	} else {
		pl.did++
	}
	return nil
}

// SkipTo is ContiguousAllDocsPostList::skip_to.
// SkipTo 是 ContiguousAllDocsPostList::skip_to。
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
// AtEnd 是 ContiguousAllDocsPostList::at_end。
func (pl *ContiguousAllDocsPostList) AtEnd() bool { return pl.did == 0 }

// GetWDFUpperBound is ContiguousAllDocsPostList::get_wdf_upper_bound.
// GetWDFUpperBound 是 ContiguousAllDocsPostList::get_wdf_upper_bound。
func (pl *ContiguousAllDocsPostList) GetWDFUpperBound() uint32 { return 1 }

// Description is ContiguousAllDocsPostList::get_description.
// Description 是 ContiguousAllDocsPostList::get_description。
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
