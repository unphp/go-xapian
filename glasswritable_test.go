package xapian

import (
	"os"
	"path/filepath"
	"testing"
)

// TestGlassWritableRoundTrip creates a glass database through the public
// API, reopens it read-only and checks the search weights against the values
// libxapian returns for the same corpus (captured in
// TestGlassSearchMatchesLibxapian).
// TestGlassWritableRoundTrip 通过公开 API 创建 glass 数据库，以只读方式重新
// 打开它，并将搜索权重与 libxapian 对同一语料返回的值进行对比
// （这些值捕获于 TestGlassSearchMatchesLibxapian）。
func TestGlassWritableRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "glass")
	db, err := CreateGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	texts := []struct {
		text, color string
	}{
		{"xapian search engine", "red"}, {"golang xapian xapian binding", "blue"},
		{"xapian search engine library", "green"}, {"golang xapian search", "teal"},
		{"library engine", "orange"}, {"xapian", "violet"},
	}
	for _, d := range texts {
		doc, _ := NewDocument()
		doc.SetData(d.text)
		doc.AddValue(0, d.color)
		tg, _ := NewTermGenerator()
		tg.SetDocument(doc)
		if err := tg.IndexText(d.text, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.AddSynonym("quick", "fast"); err != nil {
		t.Fatal(err)
	}
	if err := db.AddSpelling("search", 3); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Writes on the same handle are visible after commit.
	// 同一句柄上的写入在提交后可见。
	if n, _ := db.DocCount(); n != 6 {
		t.Fatalf("doccount after commit = %d", n)
	}
	if tf := db.TermFrequency("xapian"); tf != 5 {
		t.Fatalf("termfreq(xapian) = %d", tf)
	}
	if _, err := db.GetDocument(99); !IsTypeError(err, "DocNotFoundError") {
		t.Fatalf("GetDocument(99) = %v", err)
	}
	db.Close()

	// Reopen read-only and search: weights must equal libxapian's.
	// 以只读方式重新打开并搜索：权重必须与 libxapian 的相等。
	ro, err := OpenGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if syns, _ := ro.Synonyms("quick"); len(syns) != 1 || syns[0] != "fast" {
		t.Fatalf("synonyms = %v", syns)
	}
	if got, _ := ro.GetSpellingSuggestion("searc"); got != "search" {
		t.Fatalf("spelling suggestion = %q", got)
	}
	cases := []struct {
		qs   string
		want []wantHit
	}{
		{"xapian", []wantHit{
			{2, 0.159498518581141}, {6, 0.146095281725583}, {1, 0.125980713951771},
			{4, 0.125980713951771}, {3, 0.115902256835629}}},
		{"xapian AND search", []wantHit{
			{1, 0.525569516145324}, {4, 0.525569516145324}, {3, 0.483523954853698}}},
		{"engine OR library", []wantHit{
			{5, 1.13043954938219}, {3, 0.94956922148104}, {1, 0.399588802193553}}},
	}
	for _, c := range cases {
		qp, _ := NewQueryParser()
		qp.SetDatabase(ro)
		q, err := qp.Parse(c.qs, FlagDefault|FlagBoolean)
		if err != nil {
			t.Fatal(err)
		}
		enq, _ := NewEnquire(ro)
		enq.SetQuery(q)
		ms, err := enq.GetMSet(0, 10)
		if err != nil {
			t.Fatalf("%s: %v", c.qs, err)
		}
		checkMSet(t, ms, c.want)
		ms.Close()
		enq.Close()
		qp.Close()
	}
	// Phrase through positions written by Go.
	// 通过 Go 写入的位置信息进行短语查询。
	qp, _ := NewQueryParser()
	qp.SetDatabase(ro)
	q, _ := qp.Parse(`"xapian search"`, FlagDefault|FlagPhrase)
	enq, _ := NewEnquire(ro)
	enq.SetQuery(q)
	ms, _ := enq.GetMSet(0, 10)
	if ms.Len() != 3 || ms.hits[0].DocID != 1 || ms.hits[1].DocID != 4 || ms.hits[2].DocID != 3 {
		t.Fatalf("phrase hits = %v", ms.hits)
	}
	ms.Close()
	enq.Close()
	q.Close()
	qp.Close()

	// Reopen writable: replace, delete, add, commit; then verify.
	// 以可写方式重新打开：替换、删除、添加、提交；然后验证。
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := NewDocument()
	doc.SetData("brand new document")
	doc.AddValue(1, "42")
	tg, _ := NewTermGenerator()
	tg.SetDocument(doc)
	tg.IndexText("brand new document", 1)
	if err := w.DeleteDocument(5); err != nil {
		t.Fatal(err)
	}
	if _, err := w.AddDocument(doc); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	ro.Reopen()
	if n, _ := ro.DocCount(); n != 6 {
		t.Fatalf("doccount after revisions = %d", n)
	}
	if _, err := ro.GetDocument(5); !IsTypeError(err, "DocNotFoundError") {
		t.Fatalf("doc 5 should be deleted: %v", err)
	}
	if d, err := ro.GetDocument(7); err != nil || d == nil {
		t.Fatalf("doc 7 = %v, %v", d, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "iamglass")); err != nil {
		t.Fatal("not a glass database")
	}
}
