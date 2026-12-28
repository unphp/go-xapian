// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_database.cc
// (GlassWritableDatabase::commit, flush_postlist_changes, apply,
// add_document_, delete_document, replace_document, cancel),
// glass_termlisttable.cc (set_termlist), glass_version.cc (write) and
// api/database.cc (the commit's failure handling).  The pending changes
// themselves live in inverter.go, postlist_merge.go and valuewriter.go.
// 移植自 xapian-core 2.2.1：backends/glass/glass_database.cc
// （GlassWritableDatabase::commit、flush_postlist_changes、apply、
// add_document_、delete_document、replace_document、cancel），
// glass_termlisttable.cc（set_termlist）、glass_version.cc（write）以及
// api/database.cc（提交失败处理）。待处理的变更本身位于 inverter.go、
// postlist_merge.go 和 valuewriter.go 中。

// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"fmt"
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
// Commit 以原子方式应用所有暂存的变更并写入新的修订号。
//
// 索引维护遵循 GlassWritableDatabase：每个受影响的倒排表就地更新
// （只有包含变更文档的块被重写，采用 libxapian 的块布局和 2000 字节块规则）；
// 文档长度列表（空词的倒排表）同样维护；词表、位置、文档数据和值流按文档
// 替换；值统计和版本统计随之更新。
// Commit 原子地应用暂存的变更（GlassDatabase::apply）。
func (db *DB) Commit() (err error) {
	if db.closed {
		return ErrClosed
	}
	defer func() {
		if err != nil {
			// modifications_failed(): cancel every table and the version
			// file so a failed commit leaves no partial state behind.
			// modifications_failed()：取消每张表和版本文件，使失败的提交
			// 不留下任何部分状态。
			db.rollback()
		}
	}()
	return db.commit()
}

// commit is GlassWritableDatabase::commit() → flush_postlist_changes() →
// apply(): the staged documents are replayed into the Inverter and the value
// manager exactly as the native add_document_ / replace_document /
// delete_document do at call time, then flushed into the tables and the
// revision is written.
// commit 是 GlassWritableDatabase::commit() → flush_postlist_changes() →
// apply()：暂存的文档按原生 add_document_ / replace_document /
// delete_document 在调用时的做法原样回放到 Inverter 和值管理器中，然后
// 刷入各表并写入修订号。
func (db *DB) commit() error {
	if db.closed {
		return ErrClosed
	}
	if !db.HasChanges() {
		// A commit with no modifications does nothing — no new revision, no
		// changeset.
		// 没有修改的提交什么也不做——不产生新修订号，也不产生变更集。
		return nil
	}
	newRev := db.baseRev + 1
	for id := range db.writers {
		db.writers[id].newRev = newRev
	}
	if err := db.startChangeset(); err != nil {
		return err
	}

	postlist := db.writers[Postlist]
	position := db.writers[Position]
	termlist := db.writers[Termlist]
	docdata := db.writers[Docdata]
	inv := NewInverter()
	values := NewValueWriter(postlist, termlist)
	version := db.version

	// value_stats needs every touched slot's current statistics; the value
	// manager reads them on first use (get_value_stats).
	//
	// Deleted documents, in docid order (GlassWritableDatabase::
	// delete_document).  A document that is deleted and staged again is
	// handled by the deletion here and added afresh below, as the native
	// calls would.
	// value_stats 需要每个被触及槽位的当前统计；值管理器在首次使用时读取
	// 它们（get_value_stats）。
	//
	// 删除的文档，按 docid 顺序（GlassWritableDatabase::delete_document）。
	// 先删除后又重新暂存的文档由这里的删除处理，然后在下面重新添加，正如
	// 原生调用所做的那样。
	deleted := make([]uint32, 0, len(db.deleted))
	for did := range db.deleted {
		deleted = append(deleted, did)
	}
	sort.Slice(deleted, func(i, j int) bool { return deleted[i] < deleted[j] })
	for _, did := range deleted {
		// docdata_table.delete_document_data(did)
		// docdata_table.delete_document_data(did)：删除文档数据表中该文档的数据。
		if err := docdata.Delete(DocDataKey(did)); err != nil {
			return err
		}
		if err := values.DeleteDocument(did); err != nil {
			return err
		}
		old, err := db.readDoc(did)
		if err == nil {
			// version_file.delete_document(termlist.get_doclength())
			// version_file.delete_document(termlist.get_doclength())：从版本统计中删除该文档（按其词表记录的文档长度）。
			version.deleteDocument(uint64(old.rec.DocLen))
			for _, tp := range old.terms {
				inv.DeletePositionlist(did, tp.Term)
				inv.RemovePosting(did, tp.Term, tp.Wdf)
			}
		}
		// termlist_table.delete_termlist(did): the termlist and the used
		// slots entry.
		// termlist_table.delete_termlist(did)：删除词表以及已用槽位条目。
		if err := termlist.Delete(TermlistKey(did)); err != nil {
			return err
		}
		if err := termlist.Delete(UsedSlotsKey(did)); err != nil {
			return err
		}
		inv.DeleteDoclength(did)
	}

	// Added and replaced documents, in docid order.
	// 新增和替换的文档，按 docid 顺序。
	ids := make([]uint32, 0, len(db.docs))
	for did := range db.docs {
		ids = append(ids, did)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, did := range ids {
		sd := db.docs[did]
		// The document's terms as Xapian::Document::termlist_begin() sees
		// them: sorted, a term listed twice has its wdfs added and its
		// positions concatenated (sorted, without duplicates).
		// Xapian::Document::termlist_begin() 所见的文档词项：已排序；
		// 重复出现的词，其 wdf 相加，位置拼接（排序且去重）。
		tp := append([]termPosting(nil), sd.terms...)
		sort.Slice(tp, func(i, j int) bool { return tp[i].Term < tp[j].Term })
		tl := tlBuf[:0]
		positions := map[string][]uint32{}
		var newDoclen, maxWdf uint32
		for i := 0; i < len(tp); {
			j := i + 1
			term := tp[i].Term
			wdf := tp[i].Wdf
			for j < len(tp) && tp[j].Term == term {
				wdf += tp[j].Wdf
				j++
			}
			tl = append(tl, TermListEntry{Term: term, Wdf: wdf})
			newDoclen += wdf
			if wdf > maxWdf {
				maxWdf = wdf
			}
			var pos []uint32
			for k := i; k < j; k++ {
				pos = append(pos, tp[k].Pos...)
			}
			if len(pos) > 1 {
				sort.Slice(pos, func(a, b int) bool { return pos[a] < pos[b] })
				k := 1
				for a := 1; a < len(pos); a++ {
					if pos[a] != pos[k-1] {
						pos[k] = pos[a]
						k++
					}
				}
				pos = pos[:k]
			}
			positions[term] = pos
			i = j
		}
		tlBuf = tl[:0]
		sd.rec.DocLen = newDoclen
		// The document's values in ascending slot order.
		// 文档的值，按槽位升序。
		var vals []SlotValue
		for slot := range sd.rec.Values {
			vals = append(vals, SlotValue{Slot: slot, Value: sd.rec.Values[slot]})
		}
		sort.Slice(vals, func(i, j int) bool { return vals[i].Slot < vals[j].Slot })

		old, err := db.readDoc(did)
		replacing := err == nil && old != nil
		if _, wasDeleted := db.deleted[did]; wasDeleted || !replacing {
			// GlassWritableDatabase::add_document_.
			// docdata_table.replace_document_data(did, document.get_data())
			// GlassWritableDatabase::add_document_。
			// docdata_table.replace_document_data(did, document.get_data())：写入文档数据。
			if sd.rec.Data != "" {
				if err := docdata.Set(DocDataKey(did), []byte(sd.rec.Data)); err != nil {
					return err
				}
			} else if err := docdata.Delete(DocDataKey(did)); err != nil {
				return err
			}
			if err := values.AddDocument(did, vals); err != nil {
				return err
			}
			for _, e := range tl {
				// version_file.check_wdf(wdf)
				// version_file.check_wdf(wdf)：抬高 wdf 上界。
				version.checkWdf(e.Wdf)
				inv.AddPosting(did, e.Term, e.Wdf)
				if err := inv.SetPositionlist(position, did, e.Term, positions[e.Term], false); err != nil {
					return err
				}
			}
			if err := db.setTermlist(did, tl, newDoclen); err != nil {
				return err
			}
			inv.SetDoclength(did, newDoclen, true)
			version.addDoc(newDoclen)
			continue
		}

		// GlassWritableDatabase::replace_document for a document that
		// exists: merge the old and new term lists term by term.
		// 已存在文档的 GlassWritableDatabase::replace_document：
		// 逐词合并旧词表和新词表。
		posModified := true
		oldDoclen := old.rec.DocLen
		version.deleteDocument(uint64(oldDoclen))
		newDoclen2 := oldDoclen
		oldTerms := old.terms
		oi, ni := 0, 0
		for oi < len(oldTerms) || ni < len(tl) {
			var cmp int
			if oi == len(oldTerms) {
				cmp = 1
			} else if ni == len(tl) {
				cmp = -1
			} else if oldTerms[oi].Term < tl[ni].Term {
				cmp = -1
			} else if oldTerms[oi].Term > tl[ni].Term {
				cmp = 1
			} else {
				cmp = 0
			}
			switch {
			case cmp < 0:
				newDoclen2 -= oldTerms[oi].Wdf
				inv.RemovePosting(did, oldTerms[oi].Term, oldTerms[oi].Wdf)
				if posModified {
					inv.DeletePositionlist(did, oldTerms[oi].Term)
				}
				oi++
			case cmp > 0:
				version.checkWdf(tl[ni].Wdf)
				newDoclen2 += tl[ni].Wdf
				inv.AddPosting(did, tl[ni].Term, tl[ni].Wdf)
				if posModified {
					if err := inv.SetPositionlist(position, did, tl[ni].Term, positions[tl[ni].Term], false); err != nil {
						return err
					}
				}
				ni++
			default:
				if oldTerms[oi].Wdf != tl[ni].Wdf {
					newDoclen2 = newDoclen2 - oldTerms[oi].Wdf + tl[ni].Wdf
					version.checkWdf(tl[ni].Wdf)
					inv.UpdatePosting(did, tl[ni].Term, oldTerms[oi].Wdf, tl[ni].Wdf)
				}
				if posModified {
					if err := inv.SetPositionlist(position, did, tl[ni].Term, positions[tl[ni].Term], true); err != nil {
						return err
					}
				}
				oi++
				ni++
			}
		}
		if err := db.setTermlist(did, tl, newDoclen2); err != nil {
			return err
		}
		if newDoclen2 != oldDoclen {
			inv.SetDoclength(did, newDoclen2, false)
		}
		version.addDoc(newDoclen2)
		sd.rec.DocLen = newDoclen2
		// Update the document data.
		// 更新文档数据。
		if sd.rec.Data != "" {
			if err := docdata.Set(DocDataKey(did), []byte(sd.rec.Data)); err != nil {
				return err
			}
		} else if err := docdata.Delete(DocDataKey(did)); err != nil {
			return err
		}
		// Replace the values.
		// 替换值。
		if err := values.ReplaceDocument(did, vals); err != nil {
			return err
		}
	}
	db.version = version

	// flush_postlist_changes(): inverter.flush(postlist_table);
	// inverter.flush_pos_lists(position_table).
	// flush_postlist_changes()：调用 inverter.flush(postlist_table)；
	// 再调用 inverter.flush_pos_lists(position_table)，把倒排表和位置列表
	// 的变更刷入各自的数据表。
	if err := inv.Flush(postlist); err != nil {
		return err
	}
	if err := inv.FlushPosLists(position); err != nil {
		return err
	}
	// apply(): value_manager.set_value_stats(value_stats);
	// GlassDatabase::apply(): value_manager.merge_changes() and the
	// other tables' pending changes.
	// apply()：value_manager.set_value_stats(value_stats)；
	// GlassDatabase::apply()：value_manager.merge_changes() 以及其他表的
	// 待处理变更。
	if err := values.SetValueStats(); err != nil {
		return err
	}
	if err := values.MergeChanges(); err != nil {
		return err
	}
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
	// Metadata lives in the postlist table under 00 c0 <key>.
	// 元数据存放在倒排表中，键前缀为 00 c0 <key>。
	for k, v := range db.meta {
		if v == "" {
			if err := postlist.Delete(MetadataKey(k)); err != nil {
				return err
			}
		} else if err := postlist.Set(MetadataKey(k), []byte(v)); err != nil {
			return err
		}
	}
	db.Cancel()
	return db.writeRevision()
}

// setTermlist is GlassTermListTable::set_termlist.
// setTermlist 是 GlassTermListTable::set_termlist。
func (db *DB) setTermlist(did uint32, entries []TermListEntry, doclen uint32) error {
	if len(entries) == 0 {
		// doclen is sum(wdf) so is zero with no terms.
		// doclen 是 sum(wdf)，因此没有词时为零。
		return db.writers[Termlist].Set(TermlistKey(did), nil)
	}
	return db.writers[Termlist].Set(TermlistKey(did), EncodeTermList(doclen, entries))
}

// tlBuf is the commit's reusable termlist scratch.
// tlBuf 是提交过程可复用的词表临时缓冲区。
var tlBuf []TermListEntry

// valueTrace, when set, receives every value stream chunk written (a
// debugging aid kept for the tests).
// valueTrace 在设置后接收每个写入的值流块（保留给测试使用的调试辅助）。
var valueTrace func(string)

// rollback discards every uncommitted modification (GlassWritableDatabase's
// modifications_failed): the B-trees are reopened at the last committed
// revision, the staged documents and statistics are dropped and a partially
// written changeset is removed.
// rollback 丢弃所有未提交的修改（GlassWritableDatabase 的
// modifications_failed）：B 树在最后一次提交的修订号处重新打开，暂存的
// 文档和统计被丢弃，写了一半的变更集被删除。
func (db *DB) rollback() {
	// The changeset is buffered until finishChangeset, so dropping it is
	// enough; a stale temporary file is removed too.
	// 变更集在 finishChangeset 之前一直是缓冲的，因此丢弃它就够了；
	// 同时也会删除遗留的临时文件。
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
// readPostingListWriter 通过 Writer 的未提交视图读取倒排表，并沿续接块
// 前进。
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
		return pl, nil // libxapian's empty doclen-list placeholder（中文：libxapian 的空文档长度列表占位项）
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
	// 续接块以 term + 首个 did 为键；遍历紧跟第一个块、且 term 相同的键。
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
// tagAtCursor 返回写游标下完整 tag 的副本。该副本避免对返回字节做追加
// 或修改的调用方（包括导出的 Writer.Tag）改到块镜像。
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
// tagAtCursorInto 返回写游标下的完整 tag。已提交块中单组件、未压缩的 tag
// 以指向该块的视图返回（已提交块不可变：任何修改都会复制进 dirty map）；
// 否则把 tag 字节追加到 buf 并返回扩展后的缓冲区。游标可能停在续接组件上
// （find() 停在最后一个 <= 键的条目，对多组件 tag 来说就是它的最后一个
// 组件）：此时会重新查找该键，使 tag 从其第一个组件开始读取，正如
// GlassCursor::read_tag。
func (w *Writer) tagAtCursorInto(buf []byte) (tag []byte, newBuf []byte, err error) {
	if it := leafItemAt(w.stack[0].p, w.stack[0].c); !it.firstComponent() {
		if !it.hasComponentField() {
			return nil, buf, nil // the null-key entry carries no tag（中文：null 键条目不带 tag）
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

// applySpellings updates the spelling dictionary: the 'W' word-frequency
// entries and the prefix-compressed fragment word lists.
// applySpellings 更新拼写词典：'W' 词频条目和前缀压缩的片段词列表。
func (db *DB) applySpellings() error {
	w := db.writers[Spelling]
	words := map[string]uint32{}
	var oldFrags [][]byte
	// Scan the current (uncommitted) table through the write view.
	// 通过写视图扫描当前（未提交的）表。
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
			// GlassSpellingTable::add_word/remove_word 忽略长度不超过一个
			// 字符的词。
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
// spellingWordFragments 返回一个词的 glass 拼写表片段键
// （glass_spelling.cc toggle_word）。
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
// applySynonyms 应用暂存的同义词操作。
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
// nonLazyTables 是 libxapian 急切创建的表：即使表为空，其文件也存在。
// 其余四张表在首次使用时创建。
var nonLazyTables = [...]int{Postlist, Termlist}

// ensureTableFile makes sure a table's file exists when the table is empty
// (the non-lazy tables always have a file, even a zero-byte one).
// ensureTableFile 确保表为空时其文件也存在（非惰性表始终有文件，哪怕是
// 零字节文件）。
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
// writeInitialVersion 写入修订号 0 的版本文件以及 libxapian 急切创建的表
// 的文件，使 DB_CREATE 留下的数据库在首次提交之前就能被 libxapian 打开。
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
		ioSync(f)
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
// writeRevision 提交各表并安装新的版本文件。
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
	// GlassVersion::sync is libxapian's commit point: only the version file
	// is synced (io_sync(fd_to_close)); the table files never are, they were
	// written before it (GlassVersion::write, then rename).
	// libxapian creates a table file only once a lazy table has content,
	// but the non-lazy tables (postlist, termlist) always have a file, even
	// when empty; make sure one exists for databases created before this was
	// enforced on creation.
	// GlassVersion::sync 是 libxapian 的提交点：只有版本文件被同步
	// （io_sync(fd_to_close)）；表文件从不单独同步，它们在版本文件之前
	// 写出（GlassVersion::write，然后 rename）。
	// libxapian 只在惰性表有内容后才创建表文件，但非惰性表（postlist、
	// termlist）始终有文件，即使为空；对于在此规则于创建时强制之前创建的
	// 数据库，也要确保该文件存在。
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
		ioSync(f)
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
// SetValueTrace 为值流更新器安装一个诊断钩子（仅用于测试和验证工具；
// nil 表示禁用）。
func SetValueTrace(fn func(string)) { valueTrace = fn }
