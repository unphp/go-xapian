package glass

import (
	"sort"
	"testing"
)

// TestAllTermsList walks the whole dictionary and every prefix range,
// comparing with ReadPostingList-based expectations.
func TestAllTermsList(t *testing.T) {
	tb, _, _ := buildPostlistTestDB(t)
	// expected: the terms a full-table walk finds, in key order
	var want []string
	cur := tb.Cursor()
	cur.Rewind()
	for {
		if err := cur.Next(); err != nil {
			t.Fatal(err)
		}
		if !cur.Valid() {
			break
		}
		key := cur.Key()
		if len(key) == 0 || key[0] == 0 {
			continue
		}
		term, n := readStringPreservingSort(key)
		if n == len(key) {
			want = append(want, term)
		}
	}
	sort.Strings(want)

	collect := func(prefix string) []string {
		l := NewAllTermsList(tb, prefix)
		var got []string
		for {
			atEnd, err := l.Next()
			if err != nil {
				t.Fatal(err)
			}
			if atEnd {
				break
			}
			got = append(got, l.CurrentTerm())
			f, err := l.GetTermfreq()
			if err != nil {
				t.Fatal(err)
			}
			pl, _ := ReadPostingList(tb, l.CurrentTerm())
			if f != pl.TermFreq {
				t.Fatalf("%q: termfreq %d want %d", l.CurrentTerm(), f, pl.TermFreq)
			}
		}
		return got
	}
	if got := collect(""); !equalStrings(got, want) {
		t.Fatalf("all terms: %d terms, want %d", len(got), len(want))
	}
	for _, prefix := range []string{"c", "common", "med", "m", "r", "ra", "s", "zz", "co"} {
		expect := []string{}
		for _, w := range want {
			if len(w) >= len(prefix) && w[:len(prefix)] == prefix {
				expect = append(expect, w)
			}
		}
		if got := collect(prefix); !equalStrings(got, expect) {
			t.Fatalf("prefix %q: %v want %v", prefix, got, expect)
		}
	}
	// skip_to to every term, a few non-terms and past the end
	l := NewAllTermsList(tb, "")
	for _, target := range append(append([]string{}, want...), "b", "n", "zzzzz", "~", "\x01") {
		atEnd, err := l.SkipTo(target)
		if err != nil {
			t.Fatal(err)
		}
		wantIdx := -1
		for i, w := range want {
			if w >= target {
				wantIdx = i
				break
			}
		}
		if wantIdx < 0 {
			if !atEnd {
				t.Fatalf("skip_to(%q): not at end, at %q", target, l.CurrentTerm())
			}
			continue
		}
		if atEnd || l.CurrentTerm() != want[wantIdx] {
			t.Fatalf("skip_to(%q): at_end=%v term=%q want %q", target, atEnd, l.CurrentTerm(), want[wantIdx])
		}
	}
	// a prefix list ends at the first term outside the prefix
	l = NewAllTermsList(tb, "med")
	if atEnd, _ := l.Next(); atEnd || l.CurrentTerm() != "medium" {
		t.Fatalf("prefix med: at_end=%v term=%q", atEnd, l.CurrentTerm())
	}
	if atEnd, _ := l.Next(); !atEnd {
		t.Fatalf("prefix med: expected end, at %q", l.CurrentTerm())
	}
}

func equalStrings(a, b []string) bool {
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

// TestDocTermList compares the cursor-free term list iterator with the
// whole-list decoder for every document.
func TestDocTermList(t *testing.T) {
	_, v, dir := buildPostlistTestDB(t)
	tl, err := OpenTable(dir, Termlist, v.Roots[Termlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	pl, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer pl.Close()
	pt, err := OpenTable(dir, Position, v.Roots[Position], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer pt.Close()

	missing := 0
	for did := uint32(1); did <= 3000; did++ {
		tag, found, err := tl.Get(TermlistKey(did))
		if err != nil {
			t.Fatal(err)
		}
		list, err := NewDocTermList(tl, pl, pt, did)
		if err != nil {
			t.Fatal(err)
		}
		if !found {
			missing++
			if !list.NotPresent() {
				t.Fatalf("doc %d: expected not_present", did)
			}
			continue
		}
		decoded, err := DecodeTermList(tag)
		if err != nil {
			t.Fatal(err)
		}
		if list.GetDoclength() != decoded.DocLen || list.GetApproxSize() != uint32(len(decoded.Entries)) {
			t.Fatalf("doc %d: doclen %d size %d, want %d %d", did, list.GetDoclength(), list.GetApproxSize(), decoded.DocLen, len(decoded.Entries))
		}
		var got []TermListEntry
		for {
			atEnd, err := list.Next()
			if err != nil {
				t.Fatal(err)
			}
			if atEnd {
				break
			}
			freq, err := list.GetTermfreq()
			if err != nil {
				t.Fatal(err)
			}
			wpl, _ := ReadPostingList(pl, list.CurrentTerm())
			if freq != wpl.TermFreq {
				t.Fatalf("doc %d %q: termfreq %d want %d", did, list.CurrentTerm(), freq, wpl.TermFreq)
			}
			got = append(got, TermListEntry{Term: list.CurrentTerm(), Wdf: list.GetWDF()})
		}
		if len(got) != len(decoded.Entries) {
			t.Fatalf("doc %d: %v want %v", did, got, decoded.Entries)
		}
		for i := range got {
			if got[i] != decoded.Entries[i] {
				t.Fatalf("doc %d: %v want %v", did, got, decoded.Entries)
			}
		}
		// skip_to to every term
		for _, e := range decoded.Entries {
			list, _ := NewDocTermList(tl, pl, pt, did)
			atEnd, err := list.SkipTo(e.Term)
			if err != nil || atEnd || list.CurrentTerm() != e.Term || list.GetWDF() != e.Wdf {
				t.Fatalf("doc %d skip_to(%q): at_end=%v term=%q wdf=%d err=%v", did, e.Term, atEnd, list.CurrentTerm(), list.GetWDF(), err)
			}
		}
	}
	if missing == 0 {
		t.Fatal("expected deleted documents without termlists")
	}
}

// TestAllDocsPostLists checks the all-documents lists against the doclen
// list's docids.
func TestAllDocsPostLists(t *testing.T) {
	tb, v, _ := buildPostlistTestDB(t)
	all, err := ReadPostingList(tb, "")
	if err != nil {
		t.Fatal(err)
	}
	ad := NewAllDocsPostList(tb, nil, v.DocCount)
	if ad.GetTermfreq() != v.DocCount || ad.GetTermfreq() != uint32(len(all.Entries)) {
		t.Fatalf("all docs termfreq %d want %d", ad.GetTermfreq(), len(all.Entries))
	}
	i := 0
	for {
		if err := ad.Next(0); err != nil {
			t.Fatal(err)
		}
		if ad.AtEnd() {
			break
		}
		if ad.GetDocID() != all.Entries[i].DocID || ad.GetWDF() != 1 {
			t.Fatalf("all docs entry %d: did %d wdf %d, want %d 1", i, ad.GetDocID(), ad.GetWDF(), all.Entries[i].DocID)
		}
		i++
	}
	if i != len(all.Entries) {
		t.Fatalf("all docs produced %d entries, want %d", i, len(all.Entries))
	}
	if _, err := ad.ReadPositionList(); err != ErrAllDocsPositions {
		t.Fatalf("all docs read_position_list: %v", err)
	}

	cd := NewContiguousAllDocsPostList(5)
	var got []uint32
	for {
		cd.Next(0)
		if cd.AtEnd() {
			break
		}
		got = append(got, cd.GetDocID())
	}
	if len(got) != 5 || got[0] != 1 || got[4] != 5 {
		t.Fatalf("contiguous all docs: %v", got)
	}
	cd = NewContiguousAllDocsPostList(5)
	cd.SkipTo(3, 0)
	if cd.AtEnd() || cd.GetDocID() != 3 {
		t.Fatalf("contiguous skip_to(3): at_end=%v did=%d", cd.AtEnd(), cd.GetDocID())
	}
	cd.SkipTo(9, 0)
	if !cd.AtEnd() {
		t.Fatal("contiguous skip_to(9): expected end")
	}
}
