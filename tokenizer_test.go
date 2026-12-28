package xapian

import (
	"reflect"
	"testing"
)

type wantTerm struct {
	Wdf uint32
	Pos []uint32
}

// TestTokenizerMatchesXapian locks the TermGenerator word-breaking rules
// against outputs captured from libxapian 2.2.1's TermGenerator (acronyms,
// digit infixes, apostrophe/ampersand infixes, +/# suffixes, positioned
// unigrams and non-positioned CJK n-gram bigrams).
// TestTokenizerMatchesXapian 依据从 libxapian 2.2.1 的 TermGenerator 捕获的
// 输出，锁定 TermGenerator 的断词规则（缩写词、数字中缀、撇号/和号中缀、
// +/# 后缀、带位置的 unigram 以及不带位置的 CJK n-gram bigram）。
func TestTokenizerMatchesXapian(t *testing.T) {
	cases := []struct {
		name     string
		text     string
		stem     bool
		ngram    bool
		prefix   string
		expected map[string]wantTerm
	}{
		{
			name: "email", text: "email@example.com",
			expected: map[string]wantTerm{
				"com": {1, []uint32{3}}, "email": {1, []uint32{1}}, "example": {1, []uint32{2}},
			},
		},
		{
			name: "dotted lower", text: "a.b.c",
			expected: map[string]wantTerm{
				"a": {1, []uint32{1}}, "b": {1, []uint32{2}}, "c": {1, []uint32{3}},
			},
		},
		{
			name: "acronym", text: "U.S.A.",
			expected: map[string]wantTerm{
				"usa": {1, []uint32{1}},
			},
		},
		{
			name: "suffix and digit dot", text: "C++ Go1.27",
			expected: map[string]wantTerm{
				"c++": {1, []uint32{1}}, "go1.27": {1, []uint32{2}},
			},
		},
		{
			name: "hyphen underscore", text: "foo-bar_baz",
			expected: map[string]wantTerm{
				"foo": {1, []uint32{1}}, "bar_baz": {1, []uint32{2}},
			},
		},
		{
			name: "digit dot", text: "3.14",
			expected: map[string]wantTerm{
				"3.14": {1, []uint32{1}},
			},
		},
		{
			name: "curly quotes", text: "’quoted’",
			expected: map[string]wantTerm{
				"quoted": {1, []uint32{1}},
			},
		},
		{
			name: "ampersand", text: "AT&T phone",
			expected: map[string]wantTerm{
				"at&t": {1, []uint32{1}}, "phone": {1, []uint32{2}},
			},
		},
		{
			name: "apostrophe", text: "don't stop",
			expected: map[string]wantTerm{
				"don't": {1, []uint32{1}}, "stop": {1, []uint32{2}},
			},
		},
		{
			name: "cjk ngrams mixed", text: "怡宝水555ml", ngram: true,
			expected: map[string]wantTerm{
				"怡": {1, []uint32{1}}, "怡宝": {1, nil}, "宝": {1, []uint32{2}},
				"宝水": {1, nil}, "水": {1, []uint32{3}}, "555ml": {1, []uint32{4}},
			},
		},
		{
			name: "stem", text: "Running shoes", stem: true,
			expected: map[string]wantTerm{
				"running": {1, []uint32{1}}, "shoes": {1, []uint32{2}},
				"Zrun": {1, nil}, "Zshoe": {1, nil},
			},
		},
		{
			name: "stem skips digit initial", text: "555ml running", stem: true,
			expected: map[string]wantTerm{
				"555ml": {1, []uint32{1}}, "running": {1, []uint32{2}}, "Zrun": {1, nil},
			},
		},
		{
			name: "prefix", text: "Hello World", prefix: "NAME",
			expected: map[string]wantTerm{
				"NAMEhello": {1, []uint32{1}}, "NAMEworld": {1, []uint32{2}},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := NewDocument()
			if err != nil {
				t.Fatal(err)
			}
			tg, err := NewTermGenerator()
			if err != nil {
				t.Fatal(err)
			}
			if err := tg.SetDocument(doc); err != nil {
				t.Fatal(err)
			}
			if tc.stem {
				st, err := NewStem("english")
				if err != nil {
					t.Fatal(err)
				}
				if err := tg.SetStemmer(st); err != nil {
					t.Fatal(err)
				}
			}
			if tc.ngram {
				if err := tg.SetFlags(TermGeneratorCjkNgram); err != nil {
					t.Fatal(err)
				}
			}
			if err := tg.IndexTextWithPrefix(tc.text, 1, tc.prefix); err != nil {
				t.Fatal(err)
			}
			got := make(map[string]wantTerm, len(doc.terms))
			for name, dt := range doc.terms {
				got[name] = wantTerm{Wdf: dt.wdf, Pos: dt.pos}
			}
			if !reflect.DeepEqual(got, tc.expected) {
				t.Fatalf("terms = %#v\nwant %#v", got, tc.expected)
			}
		})
	}
}
