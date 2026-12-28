package glass

import (
	"path/filepath"
	"testing"
)

// buildPostlistTestDB writes a database whose postlists span several chunks
// (block size 2048) with gaps, and returns its postlist table.
// buildPostlistTestDB 写入一个倒排表跨越多个块（块大小 2048）且带
// 间隙的数据库，并返回其倒排表。
func buildPostlistTestDB(t *testing.T) (*Table, *Version, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "postlist.glass")
	db, err := OpenWritable(dir, Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3000; i++ {
		terms := []TermPosting{{Term: "common", Wdf: uint32(1 + i%3)}}
		if i%97 == 0 {
			terms = append(terms, TermPosting{Term: "rare", Wdf: 1}, TermPosting{Term: "single", Wdf: 7})
		}
		if i%5 == 0 {
			terms = append(terms, TermPosting{Term: "medium", Wdf: 2, Pos: []uint32{1, 2}})
		}
		if _, err := db.AddDocument(docRecord{Data: "d"}, terms); err != nil {
			t.Fatal(err)
		}
	}
	for id := uint32(10); id <= 3000; id += 13 {
		db.DeleteDocument(id)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tb.Close() })
	return tb, v, dir
}

func recoverPostlist(t *testing.T) {
	t.Helper()
	if r := recover(); r != nil {
		t.Fatalf("postlist panicked: %v", r)
	}
}

// TestPostListNextMatchesReadPostingList: sequential Next() over every term
// (including the doclen list) yields exactly the entries ReadPostingList
// decodes.
// TestPostListNextMatchesReadPostingList：对每个词项（包括 doclen
// 列表）顺序调用 Next()，得到的条目与 ReadPostingList 解码出的
// 完全一致。
func TestPostListNextMatchesReadPostingList(t *testing.T) {
	tb, _, _ := buildPostlistTestDB(t)
	for _, term := range []string{"common", "rare", "single", "medium", "missing", ""} {
		func() {
			defer recoverPostlist(t)
			pl, err := ReadPostingList(tb, term)
			if err != nil {
				t.Fatal(err)
			}
			got := OpenPostList(tb, nil, term)
			if got.GetTermfreq() != pl.TermFreq || got.GetCollfreq() != uint32(pl.CollectionFreq) {
				t.Fatalf("%q: termfreq/collfreq %d/%d, want %d/%d", term, got.GetTermfreq(), got.GetCollfreq(), pl.TermFreq, uint32(pl.CollectionFreq))
			}
			var entries []PostlistEntry
			for {
				if err := got.Next(0); err != nil {
					t.Fatal(err)
				}
				if got.AtEnd() {
					break
				}
				entries = append(entries, PostlistEntry{DocID: got.GetDocID(), Wdf: got.GetWDF()})
			}
			if len(entries) != len(pl.Entries) {
				t.Fatalf("%q: %d entries, want %d", term, len(entries), len(pl.Entries))
			}
			for i := range entries {
				if entries[i] != pl.Entries[i] {
					t.Fatalf("%q: entry %d = %+v, want %+v", term, i, entries[i], pl.Entries[i])
				}
			}
			if term == "missing" && !got.AtEnd() {
				t.Fatal("missing term is not at_end")
			}
		}()
	}
}

// TestPostListSkipTo: skip_to every docid lands on the same entry a binary
// search over the decoded list gives, from a fresh list and from a list that
// was already advanced.
// TestPostListSkipTo：对每个 docid 执行 skip_to 都落在对解码后列表
// 二分查找得到的同一条目上，无论是从新列表还是从已推进的列表开始。
func TestPostListSkipTo(t *testing.T) {
	tb, _, _ := buildPostlistTestDB(t)
	for _, term := range []string{"common", "rare", "medium", "single", "missing"} {
		pl, err := ReadPostingList(tb, term)
		if err != nil {
			t.Fatal(err)
		}
		targets := []uint32{0, 1, 2, 9, 11, 500, 1500, 2999, 3000, 3001, 5000}
		for _, e := range pl.Entries {
			targets = append(targets, e.DocID, e.DocID+1)
		}
		for _, target := range targets {
			want := -1
			for i, e := range pl.Entries {
				if e.DocID >= target {
					want = i
					break
				}
			}
			func() {
				defer recoverPostlist(t)
				got := OpenPostList(tb, nil, term)
				if err := got.SkipTo(target, 0); err != nil {
					t.Fatal(err)
				}
				if want < 0 {
					if !got.AtEnd() {
						t.Fatalf("%q skip_to(%d): not at end (did %d)", term, target, got.GetDocID())
					}
					return
				}
				if got.AtEnd() || got.GetDocID() != pl.Entries[want].DocID || got.GetWDF() != pl.Entries[want].Wdf {
					t.Fatalf("%q skip_to(%d): at_end=%v did=%d wdf=%d, want did=%d wdf=%d",
						term, target, got.AtEnd(), got.GetDocID(), got.GetWDF(), pl.Entries[want].DocID, pl.Entries[want].Wdf)
				}
			}()
		}
		// skip_to from a list already advanced past the target must not move back
		// 从已推进到超过目标位置的列表执行 skip_to 不得回退。
		if len(pl.Entries) > 3 {
			func() {
				defer recoverPostlist(t)
				got := OpenPostList(tb, nil, term)
				for i := 0; i < 3; i++ {
					if err := got.Next(0); err != nil {
						t.Fatal(err)
					}
				}
				did := got.GetDocID()
				if err := got.SkipTo(1, 0); err != nil {
					t.Fatal(err)
				}
				if got.GetDocID() != did {
					t.Fatalf("%q: skip_to(1) moved back to %d from %d", term, got.GetDocID(), did)
				}
			}()
		}
	}
}

// TestPostListJumpToDoclengths: the doclen list (term "") looked up by
// docid, forwards, backwards and for deleted documents.
// TestPostListJumpToDoclengths：按 docid 查找 doclen 列表（词项 ""），
// 覆盖向前、向后以及已删除文档。
func TestPostListJumpToDoclengths(t *testing.T) {
	tb, v, _ := buildPostlistTestDB(t)
	all, err := ReadPostingList(tb, "")
	if err != nil {
		t.Fatal(err)
	}
	lengths := map[uint32]uint32{}
	for _, e := range all.Entries {
		lengths[e.DocID] = e.Wdf
	}
	if uint32(len(all.Entries)) != v.DocCount {
		t.Fatalf("doclen entries %d, want doccount %d", len(all.Entries), v.DocCount)
	}
	func() {
		defer recoverPostlist(t)
		doclens := OpenPostList(tb, nil, "")
		// forward, backward and interleaved lookups through one cached list
		// 通过同一个缓存列表进行向前、向后和交错查找。
		order := []uint32{1, 2, 3, 3000, 10, 1500, 1499, 1, 3001, 11, 23, 22, 24}
		for _, e := range all.Entries {
			order = append(order, e.DocID)
		}
		for _, did := range order {
			got, ok := GetDoclength(doclens, did)
			want, exists := lengths[did]
			if ok != exists || (exists && got != want) {
				t.Fatalf("get_doclength(%d) = %d,%v want %d,%v", did, got, ok, want, exists)
			}
			if DocumentExists(doclens, did) != exists {
				t.Fatalf("document_exists(%d) mismatch", did)
			}
		}
	}()
}

// TestGetFreqsAndUsedDocIDRange checks the table-level helpers.
// TestGetFreqsAndUsedDocIDRange 检查表级辅助函数。
func TestGetFreqsAndUsedDocIDRange(t *testing.T) {
	tb, _, _ := buildPostlistTestDB(t)
	for _, term := range []string{"common", "single", "missing"} {
		pl, err := ReadPostingList(tb, term)
		if err != nil {
			t.Fatal(err)
		}
		f, err := GetFreqs(tb, term)
		if err != nil {
			t.Fatal(err)
		}
		if f.TermFreq != pl.TermFreq || f.CollFreq != uint32(pl.CollectionFreq) {
			t.Fatalf("%q: freqs %d/%d, want %d/%d", term, f.TermFreq, f.CollFreq, pl.TermFreq, uint32(pl.CollectionFreq))
		}
		maxWdf := uint32(0)
		for _, e := range pl.Entries {
			if e.Wdf > maxWdf {
				maxWdf = e.Wdf
			}
		}
		if f.WdfUB < maxWdf {
			t.Fatalf("%q: wdf upper bound %d below max wdf %d", term, f.WdfUB, maxWdf)
		}
	}
	first, last, err := GetUsedDocIDRange(tb)
	if err != nil {
		t.Fatal(err)
	}
	// Documents 10, 23, ..., 2987, 3000 are deleted, so the last docid in
	// use is 2999 (the range is the doclen list's, not version LastDocID).
	// 文档 10、23、……、2987、3000 已删除，因此仍在用的最后一个 docid
	// 是 2999（该范围取自 doclen 列表，而不是版本中的 LastDocID）。
	if first != 1 || last != 2999 {
		t.Fatalf("used docid range %d..%d, want 1..2999", first, last)
	}
}
