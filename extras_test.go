package xapian

import (
	"path/filepath"
	"testing"
)

func TestSpellingDictionaryAndSynonyms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spell.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("apple", 10); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("apply", 5); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("banana", 3); err != nil {
		t.Fatal(err)
	}
	// Pending changes are visible immediately.
	// 未提交的更改立即可见。
	got, err := db.GetSpellingSuggestion("appl")
	if err != nil || got != "apple" {
		t.Fatalf("suggestion(appl) = %q, %v; want apple", got, err)
	}
	// Exact matches suppress lower-frequency corrections.
	// 精确匹配会抑制低频的纠正建议。
	if got, _ := db.GetSpellingSuggestion("apple"); got != "" {
		t.Fatalf("suggestion(apple) = %q; want no suggestion (exact word is more frequent)", got)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}

	if err := db.AddSynonym("car", "auto"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSynonym("car", "automobile"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSynonym("car", "auto"); err != nil { // duplicate is a no-op（中文：重复项不产生效果）
		t.Fatal(err)
	}
	syns, err := db.Synonyms("car")
	if err != nil || len(syns) != 2 || syns[0] != "auto" || syns[1] != "automobile" {
		t.Fatalf("Synonyms(car) = %v, %v", syns, err)
	}
	keys, err := db.SynonymKeys("c")
	if err != nil || len(keys) != 1 || keys[0] != "car" {
		t.Fatalf("SynonymKeys(c) = %v, %v", keys, err)
	}
	if _, err := db.RemoveSpelling("banana", 5); err != nil {
		t.Fatal(err)
	}
	unused, err := db.RemoveSpelling("missing", 7)
	if err != nil || unused != 7 {
		t.Fatalf("RemoveSpelling(missing,7) = %d, %v; want 7", unused, err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	rdb, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	spell, err := rdb.Spellings()
	if err != nil {
		t.Fatal(err)
	}
	if len(spell) != 2 || spell[0].Word != "apple" || spell[0].Freq != 10 ||
		spell[1].Word != "apply" || spell[1].Freq != 5 {
		t.Fatalf("Spellings after reopen = %+v", spell)
	}
	syns, err = rdb.Synonyms("car")
	if err != nil || len(syns) != 2 {
		t.Fatalf("reopened Synonyms = %v, %v", syns, err)
	}
	if err := rdb.AddSpelling("x"); err != ErrReadOnly {
		t.Fatalf("read-only AddSpelling error = %v, want ErrReadOnly", err)
	}
	if err := rdb.AddSynonym("a", "b"); err != ErrReadOnly {
		t.Fatalf("read-only AddSynonym error = %v, want ErrReadOnly", err)
	}
	if err := rdb.ClearSynonyms("car"); err != ErrReadOnly {
		t.Fatalf("read-only ClearSynonyms error = %v, want ErrReadOnly", err)
	}
}

func TestSpellingRemoveSemantics(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spell2.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_ = db.AddSpelling("banana", 3)
	unused, err := db.RemoveSpelling("banana", 2)
	if err != nil || unused != 0 {
		t.Fatalf("RemoveSpelling pair 1: unused=%d err=%v", unused, err)
	}
	unused, err = db.RemoveSpelling("banana", 5)
	if err != nil || unused != 4 {
		t.Fatalf("RemoveSpelling pair 2: unused=%d err=%v; want 4", unused, err)
	}
	if got, _ := db.GetSpellingSuggestion("banan"); got != "" {
		t.Fatalf("removed word still suggested: %q", got)
	}
}

func TestTermGeneratorSpellingFlag(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tg.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tg, _ := NewTermGenerator()
	defer tg.Close()
	if err := tg.SetDatabase(db); err != nil {
		t.Fatal(err)
	}
	if err := tg.SetFlags(TermGeneratorSpelling); err != nil {
		t.Fatal(err)
	}
	doc, _ := NewDocument()
	if err := tg.SetDocument(doc); err != nil {
		t.Fatal(err)
	}
	if err := tg.IndexText("Hello hello world", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddDocument(doc); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	spell, err := db.Spellings()
	if err != nil || len(spell) != 2 || spell[0].Word != "hello" || spell[0].Freq != 2 ||
		spell[1].Word != "world" || spell[1].Freq != 1 {
		t.Fatalf("Spellings from TermGenerator = %+v, %v", spell, err)
	}

	// FLAG_SPELLING without a database is an error.
	// 没有数据库时 FLAG_SPELLING 会报错。
	tg2, _ := NewTermGenerator()
	defer tg2.Close()
	if err := tg2.SetFlags(TermGeneratorSpelling); err != nil {
		t.Fatal(err)
	}
	doc2, _ := NewDocument()
	tg2.SetDocument(doc2)
	if err := tg2.IndexText("anything", 1); !IsTypeError(err, "InvalidOperationError") {
		t.Fatalf("expected InvalidOperationError without database, got %v", err)
	}
}

func TestTermGeneratorCjkNgramFlag(t *testing.T) {
	doc, _ := NewDocument()
	tg, _ := NewTermGenerator()
	defer tg.Close()
	if err := tg.SetFlags(TermGeneratorCjkNgram); err != nil {
		t.Fatal(err)
	}
	tg.SetDocument(doc)
	if err := tg.IndexText("羽毛球拍", 1); err != nil {
		t.Fatal(err)
	}
	// Unigrams and bigrams must be present, including the full word's bigrams.
	// 一元组和二元组都必须存在，包括完整词的二元组。
	for _, term := range []string{"羽", "羽毛", "毛球", "球拍", "拍"} {
		found := false
		for tname, dt := range doc.terms {
			if tname == term && dt.wdf > 0 {
				found = true
			}
		}
		if !found {
			t.Errorf("CJK ngram term %q missing (terms: %v)", term, termNames(doc))
		}
	}
}

func termNames(d *Document) []string {
	out := make([]string, 0, len(d.terms))
	for t := range d.terms {
		out = append(out, t)
	}
	return out
}

func TestQueryParserSpellingCorrection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "qp.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.AddSpelling("apple", 5)
	_ = db.AddSpelling("banana", 5)
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	rdb, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	qp, _ := NewQueryParser()
	defer qp.Close()
	if err := qp.SetDatabase(rdb); err != nil {
		t.Fatal(err)
	}
	q, err := qp.Parse("appl bannana", FlagDefault|FlagSpellingCorrection)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if got := qp.GetCorrectedQueryString(); got != "apple banana" {
		t.Fatalf("corrected query = %q, want %q", got, "apple banana")
	}
	// Without the flag there is no correction.
	// 没有该标志时不会给出纠正。
	q2, err := qp.Parse("appl", FlagDefault)
	if err != nil {
		t.Fatal(err)
	}
	defer q2.Close()
	if got := qp.GetCorrectedQueryString(); got != "" {
		t.Fatalf("corrected query without flag = %q, want empty", got)
	}
}

func TestQueryParserSynonyms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "syn.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"car", "automobile"} {
		doc, _ := NewDocument()
		if err := doc.AddTerm(term, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddSynonym("car", "automobile"); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	rdb, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()

	search := func(qs string, flags ...QueryParserFlag) int {
		qp, _ := NewQueryParser()
		defer qp.Close()
		qp.SetDatabase(rdb)
		q, err := qp.Parse(qs, flags...)
		if err != nil {
			t.Fatalf("Parse(%q): %v", qs, err)
		}
		defer q.Close()
		enq, _ := NewEnquire(rdb)
		defer enq.Close()
		enq.SetQuery(q)
		ms, err := enq.GetMSet(0, 10)
		if err != nil {
			t.Fatal(err)
		}
		defer ms.Close()
		return ms.Len()
	}
	if got := search("~car", FlagDefault|FlagSynonym); got != 2 {
		t.Fatalf("explicit synonym search hits = %d, want 2", got)
	}
	if got := search("car", FlagDefault|FlagAutoSynonyms); got != 2 {
		t.Fatalf("auto synonym search hits = %d, want 2", got)
	}
	if got := search("car", FlagDefault|FlagAutoMultiwordSynonyms); got != 2 {
		t.Fatalf("auto multiword synonym search hits = %d, want 2", got)
	}
	if got := search("car", FlagDefault); got != 1 {
		t.Fatalf("plain search hits = %d, want 1", got)
	}
}

// TestSpellingSuggestionParity checks suggestions against values captured from
// libxapian 2.2.1's Database::get_spelling_suggestion for the same dictionary.
// TestSpellingSuggestionParity 将建议与从 libxapian 2.2.1 的
// Database::get_spelling_suggestion 针对同一字典捕获的值进行核对。
func TestSpellingSuggestionParity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spell-parity.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	dict := map[string]uint32{
		"apple": 10, "apply": 5, "banana": 3, "bandana": 1, "the": 100, "teh": 2,
		"receive": 8, "recieve": 1, "definitely": 4, "separate": 6, "necessary": 7,
		"accommodate": 2, "environment": 9, "governance": 4, "government": 30,
		"colour": 3, "color": 20, "center": 10, "centre": 2, "organise": 3, "organize": 8,
	}
	for w, f := range dict {
		if err := db.AddSpelling(w, f); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"appl": "apple", "appel": "apple", "aple": "apple", "banan": "banana",
		"bandan": "bandana", "teh": "the", "receve": "receive",
		"definately": "definitely", "seperate": "separate",
		"neccessary": "necessary", "acommodate": "accommodate",
		"enviroment": "environment", "governence": "governance",
		"colur": "color", "centr": "center", "organise": "organize",
		"organize": "", "zzzz": "",
	}
	for q, want := range cases {
		got, err := db.GetSpellingSuggestion(q)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("suggestion(%q) = %q, want %q", q, got, want)
		}
	}
	db.Close()
}

// TestSpellingFragmentFilterParity checks the n-gram candidate filter itself:
// Xapian only considers words sharing a spelling-table fragment.  For "lake",
// "came" (higher frequency) shares no fragment and must not be suggested, while
// "love" shares the bookend B+first+last and is suggested.
// TestSpellingFragmentFilterParity 检查 n-gram 候选过滤本身：
// Xapian 只考虑与目标词共享拼写表片段的词。对于 "lake"，
// "came"（频率更高）不共享任何片段，因此不得被建议；而
// "love" 共享首尾片段 bookend B+first+last，因此会被建议。
func TestSpellingFragmentFilterParity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spell-frag.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("came", 99); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("love", 98); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	got, err := db.GetSpellingSuggestion("lake")
	if err != nil {
		t.Fatal(err)
	}
	if got != "love" {
		t.Fatalf("suggestion(lake) = %q, want love (came shares no fragment)", got)
	}
	db.Close()

	dir2 := filepath.Join(t.TempDir(), "spell-frag2.db")
	db2, err := OpenWritable(dir2)
	if err != nil {
		t.Fatal(err)
	}
	if err := db2.AddSpelling("came", 99); err != nil {
		t.Fatal(err)
	}
	if err := db2.Commit(); err != nil {
		t.Fatal(err)
	}
	if got, _ := db2.GetSpellingSuggestion("lake"); got != "" {
		t.Fatalf("suggestion(lake) with only came = %q, want empty", got)
	}
	db2.Close()
}
