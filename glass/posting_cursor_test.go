package glass

import (
	"path/filepath"
	"testing"
)

// TestPostingCursorMatchesReadPostingList compares the lazy cursor (Next and
// SkipTo) with ReadPostingList on every term of a database with many chunks.
// TestPostingCursorMatchesReadPostingList 在一个含许多块的数据库中对每个词项比较惰性游标（Next 和 SkipTo）与 ReadPostingList。
func TestPostingCursorMatchesReadPostingList(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cursor.glass")
	db, err := OpenWritable(dir, Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3000; i++ {
		terms := []TermPosting{{Term: "common", Wdf: uint32(1 + i%3)}}
		if i%97 == 0 {
			terms = append(terms, TermPosting{Term: "rare", Wdf: 1})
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
	defer tb.Close()
	for _, term := range []string{"common", "rare", "medium", "missing", ""} {
		pl, err := ReadPostingList(tb, term)
		if err != nil {
			t.Fatal(err)
		}
		pc, err := OpenPostingCursor(tb, term)
		if err != nil {
			t.Fatal(err)
		}
		if pc.TermFreq() != pl.TermFreq {
			t.Fatalf("%q: cursor termfreq %d, want %d", term, pc.TermFreq(), pl.TermFreq)
		}
		var got []PostlistEntry
		for {
			e, ok, err := pc.Next()
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				break
			}
			got = append(got, e)
		}
		if len(got) != len(pl.Entries) {
			t.Fatalf("%q: cursor produced %d entries, want %d", term, len(got), len(pl.Entries))
		}
		for i := range got {
			if got[i] != pl.Entries[i] {
				t.Fatalf("%q: entry %d = %+v, want %+v", term, i, got[i], pl.Entries[i])
			}
		}
		// SkipTo: every entry's docid, docid+1, 1 and the end.
		// SkipTo：每个条目的 docid、docid+1，以及 1 和末尾。
		for i, want := range pl.Entries {
			for _, target := range []uint32{want.DocID, want.DocID + 1} {
				pc, err := OpenPostingCursor(tb, term)
				if err != nil {
					t.Fatal(err)
				}
				e, ok, err := pc.SkipTo(target)
				if err != nil {
					t.Fatalf("%q: SkipTo(%d): %v", term, target, err)
				}
				j := i
				if target > want.DocID {
					j = i + 1
				}
				if j >= len(pl.Entries) {
					if ok {
						t.Fatalf("%q: SkipTo(%d) found %d past the end", term, target, e.DocID)
					}
					continue
				}
				if !ok || e.DocID != pl.Entries[j].DocID || e.Wdf != pl.Entries[j].Wdf {
					t.Fatalf("%q: SkipTo(%d) = %+v %v, want %+v", term, target, e, ok, pl.Entries[j])
				}
				// Skipping backwards then forwards from mid-list.
				// 从列表中间先向后跳过再向前跳过。
				if _, ok, err := pc.SkipTo(want.DocID); err != nil || !ok {
					t.Fatalf("%q: SkipTo back to %d: %v", term, want.DocID, err)
				}
				pc.Close()
			}
		}
		pc, err = OpenPostingCursor(tb, term)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok, err := pc.SkipTo(1); err != nil || ok != (len(pl.Entries) > 0) {
			t.Fatalf("%q: SkipTo(1) ok=%v err=%v", term, ok, err)
		}
		if _, ok, _ := pc.SkipTo(1 << 30); ok {
			t.Fatalf("%q: SkipTo(1<<30) found something", term)
		}
	}
}
