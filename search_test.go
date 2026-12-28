package xapian

import "testing"

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, s string
		want       bool
	}{
		{"怡宝*", "怡宝水555ml", true},
		{"fre*", "free", true},
		{"fre*", "text", false},
		{"searc?", "search", true},
		{"searc?", "searc", false},
		{"a*b*c", "axxxbyyyc", true},
		{"a*b*c", "axxxbyyy", false},
		{"*", "", true},
		{"", "", true},
		{"", "a", false},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.s); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", c.pattern, c.s, got, c.want)
		}
	}
}

func TestLevenshtein(t *testing.T) {
	if got := levenshtein("golang", "golang"); got != 0 {
		t.Fatalf("identical distance = %d", got)
	}
	if got := levenshtein("golang", "golagn"); got != 2 {
		t.Fatalf("transposition distance = %d, want 2", got)
	}
	if got := levenshtein("cat", "dog"); got != 3 {
		t.Fatalf("cat/dog distance = %d, want 3", got)
	}
}

func TestBM25Monotonic(t *testing.T) {
	// Higher wdf should produce higher weight; higher doc length should lower it.
	// wdf 越高权重应越高；文档长度越长权重应越低。
	w1 := bm25Weight(1, 10, 1, 5, 5)
	w2 := bm25Weight(1, 10, 3, 5, 5)
	if !(w2 > w1 && w1 > 0) {
		t.Fatalf("wdf monotonicity broken: %v vs %v", w1, w2)
	}
	wShort := bm25Weight(1, 10, 1, 2, 5)
	wLong := bm25Weight(1, 10, 1, 20, 5)
	if !(wShort > wLong) {
		t.Fatalf("length normalisation broken: %v vs %v", wShort, wLong)
	}
}
