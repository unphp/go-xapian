// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_postlist.cc (GlassPostList, skip_to).
// lazy posting-list cursor
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_postlist.cc（GlassPostList、skip_to）。
// 惰性倒排表游标

package glass

import "fmt"

// PostingCursor iterates a term's posting list chunk by chunk without
// materialising the whole list (GlassPostList).  Chunks are decoded lazily as
// the cursor reaches them; SkipTo positions with a B-tree lookup on the
// chunk key (term, firstDid) so only the chunk containing the target is
// decoded, which is the block-level skip of libxapian's PostList::skip_to.
// PostingCursor 逐块遍历某个词的倒排表，而不必把整个列表物化（GlassPostList）。
// 游标到达某块时才惰性解码该块；SkipTo 通过块键 (term, firstDid) 上的 B 树查找来定位，
// 因此只解码包含目标的那一块，这正是 libxapian 的 PostList::skip_to 所做的块级跳过。
type PostingCursor struct {
	t        *Table
	term     string
	c        *Cursor
	entries  []PostlistEntry // decoded entries of the current chunk（中文：当前块已解码的条目）
	i        int             // next entry index within entries（中文：entries 中下一个条目的索引）
	firstDid uint32          // first docid of the current chunk（中文：当前块的首个 docid）
	lastDid  uint32          // last docid of the current chunk（中文：当前块的最后一个 docid）
	started  bool
	done     bool
	termFreq uint32
	collFreq uint64
	doclen   bool // term == "": the document length list（中文：term == ""：文档长度列表）
}

// OpenPostingCursor prepares a lazy iteration over term's postings.
// OpenPostingCursor 准备对 term 的倒排表进行惰性迭代。
func OpenPostingCursor(t *Table, term string) (*PostingCursor, error) {
	pc := &PostingCursor{t: t, term: term, c: t.Cursor(), doclen: term == "", done: t.Empty()}
	if !pc.done {
		if err := pc.c.Rewind(); err != nil {
			return nil, err
		}
		// Rewind positions before the first item.
		// 将位置回退到第一个条目之前。
		if err := pc.c.Next(); err != nil {
			return nil, err
		}
		if !pc.c.Valid() {
			pc.done = true
			return pc, nil
		}
		// Position on the term's first chunk (the null-key sentinel and any
		// preceding terms are skipped by FindGE).
		// 定位到该词的第一个块（空键哨兵以及之前的词由 FindGE 跳过）。
		found, err := pc.c.findGE(PostlistKey(term))
		if err != nil {
			return nil, err
		}
		if !found || !pc.ours(pc.c.Key()) {
			pc.done = true
			return pc, nil
		}
		_ = found
		// Read the first chunk header for the frequencies.
		// 读取第一个块的块头以获取频率。
		if err := pc.loadChunk(); err != nil {
			return nil, err
		}
	}
	return pc, nil
}

// TermFreq / CollectionFreq are the header values of the first chunk.
// TermFreq / CollectionFreq 是第一个块头中的值。
func (pc *PostingCursor) TermFreq() uint32       { return pc.termFreq }
func (pc *PostingCursor) CollectionFreq() uint64 { return pc.collFreq }

// Len returns the number of postings (from the header).
// Len 返回倒排表条目数（来自块头）。
func (pc *PostingCursor) Len() int { return int(pc.termFreq) }

// loadChunk decodes the chunk at the cursor and leaves the cursor on it
// (callers advance with c.Next afterwards).
// loadChunk 解码游标处的块并把游标留在该块上
// （调用方之后用 c.Next 前进）。
func (pc *PostingCursor) loadChunk() error {
	key := pc.c.Key()
	firstDid := uint32(1)
	isFirst := len(key) == 2 && pc.doclen || !pc.doclen && string(key) == string(PostlistKey(pc.term))
	if !isFirst {
		_, did, ok := parsePostlistChunkKey(key, pc.doclen)
		if !ok {
			return fmt.Errorf("glass: %s: bad posting chunk key %q", pc.t.name, key)
		}
		firstDid = did
	}
	tag, err := pc.c.Tag()
	if err != nil {
		return err
	}
	r := NewReader(tag)
	if isFirst {
		if len(tag) == 5 && tag[0] == 0 && tag[1] == 0 && tag[2] == 0 {
			// libxapian's placeholder for an empty document length list.
			// libxapian 对空文档长度列表的占位符。
			pc.entries, pc.done = nil, true
			return nil
		}
		if pc.doclen {
			// The document length list's first chunk has no frequencies.
			// 文档长度列表的第一个块没有频率。
			_ = r.Uint()
			_ = r.Uint()
		} else {
			pc.termFreq = uint32(r.Uint())
			pc.collFreq = r.Uint()
		}
		firstDid = uint32(r.Uint()) + 1
	}
	if r.Err() != nil {
		return r.Err()
	}
	var isLast bool
	pc.entries, isLast = decodePostlistChunk(r, firstDid, nil)
	if r.Err() != nil {
		return r.Err()
	}
	pc.i = 0
	pc.firstDid = firstDid
	if n := len(pc.entries); n > 0 {
		pc.lastDid = pc.entries[n-1].DocID
	}
	if isLast {
		pc.done = true
	}
	return nil
}

// Next returns the following posting; ok is false at the end.
// Next 返回下一个倒排项；到达末尾时 ok 为 false。
func (pc *PostingCursor) Next() (PostlistEntry, bool, error) {
	if pc.done && pc.i >= len(pc.entries) {
		return PostlistEntry{}, false, nil
	}
	if pc.started && pc.i >= len(pc.entries) {
		if err := pc.c.Next(); err != nil {
			return PostlistEntry{}, false, err
		}
		if !pc.c.Valid() {
			pc.done = true
			return PostlistEntry{}, false, nil
		}
		if err := pc.loadChunk(); err != nil {
			return PostlistEntry{}, false, err
		}
		if len(pc.entries) == 0 {
			return PostlistEntry{}, false, nil
		}
	}
	pc.started = true
	e := pc.entries[pc.i]
	pc.i++
	return e, true, nil
}

// SkipTo returns the first posting with DocID >= did; ok is false if none.
// SkipTo 返回第一个 DocID >= did 的倒排项；没有则 ok 为 false。
func (pc *PostingCursor) SkipTo(did uint32) (PostlistEntry, bool, error) {
	pc.started = true
	for {
		if len(pc.entries) > 0 && did <= pc.lastDid {
			// The target is in the current (already decoded) chunk.
			// 目标位于当前（已解码的）块中。
			lo, hi := 0, len(pc.entries)
			for lo < hi {
				m := int(uint(lo+hi) >> 1)
				if pc.entries[m].DocID < did {
					lo = m + 1
				} else {
					hi = m
				}
			}
			pc.i = lo
			e := pc.entries[lo]
			pc.i++
			return e, true, nil
		}
		if pc.done {
			return PostlistEntry{}, false, nil
		}
		// did > lastDid of the current chunk.  Chunks are adjacent leaves
		// of the B-tree, so when the next chunk can still contain did
		// (its first docid <= did, which the key tells without decoding)
		// stepping forward is cheaper than a tree lookup; otherwise look
		// the chunk up by its key (term, firstDid).
		// did 大于当前块的 lastDid。块是 B 树中相邻的叶子，
		// 因此当下一个块仍可能包含 did 时
		// （其首个 docid <= did，可从键直接看出而无需解码），
		// 向前步进比做一次树查找更便宜；否则按块键 (term, firstDid)
		// 查找该块。
		if err := pc.c.Next(); err != nil {
			return PostlistEntry{}, false, err
		}
		// The next chunk's key carries its first docid, so its range is
		// known before decoding anything.
		// 下一个块的键带有其首个 docid，因此无需解码即可知道其范围。
		if pc.c.Valid() && pc.ours(pc.c.Key()) {
			if _, first, ok := parsePostlistChunkKey(pc.c.Key(), pc.doclen); ok && first <= did {
				if err := pc.loadChunk(); err != nil {
					return PostlistEntry{}, false, err
				}
				if len(pc.entries) == 0 {
					return PostlistEntry{}, false, nil
				}
				continue
			}
		}
		found, err := pc.c.findGE(PostlistChunkKey(pc.term, did))
		if err != nil {
			return PostlistEntry{}, false, err
		}
		if !found {
			if pc.c.Valid() {
				if err := pc.c.Prev(); err != nil {
					return PostlistEntry{}, false, err
				}
			} else {
				// Past every key of the table: the target is beyond the
				// last chunk's firstDid; walk forward from the current
				// chunk to the term's last chunk.
				// 已越过表中的所有键：目标超出最后一个块的首个 docid；
				// 从当前块向前走到该词的最后一个块。
				for {
					if err := pc.c.Next(); err != nil {
						return PostlistEntry{}, false, err
					}
					if !pc.c.Valid() {
						pc.done = true
						return PostlistEntry{}, false, nil
					}
					if !pc.ours(pc.c.Key()) {
						pc.done = true
						return PostlistEntry{}, false, nil
					}
					if err := pc.loadChunk(); err != nil {
						return PostlistEntry{}, false, err
					}
					if len(pc.entries) == 0 {
						return PostlistEntry{}, false, nil
					}
					if did <= pc.lastDid {
						break
					}
				}
				continue
			}
		}
		if !pc.c.Valid() || !pc.ours(pc.c.Key()) {
			pc.done = true
			return PostlistEntry{}, false, nil
		}
		if err := pc.loadChunk(); err != nil {
			return PostlistEntry{}, false, err
		}
		if len(pc.entries) == 0 {
			return PostlistEntry{}, false, nil
		}
	}
}

// ours reports whether key belongs to this term's posting list.
// ours 报告 key 是否属于该词的倒排表。
func (pc *PostingCursor) ours(key []byte) bool {
	if pc.doclen {
		if len(key) == 2 {
			return true
		}
		_, _, ok := parsePostlistChunkKey(key, true)
		return ok
	}
	if string(key) == string(PostlistKey(pc.term)) {
		return true
	}
	term, _, ok := parsePostlistChunkKey(key, false)
	return ok && term == pc.term
}

// Close releases the cursor.
// Close 释放游标。
func (pc *PostingCursor) Close() {
	pc.c = nil
}
