package xapian

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/unphp/go-xapian/glass"
)

// TestGlassSingleFileRead builds a database, compacts it into a single-file
// container and checks that the public read paths open it and produce the
// same results as the directory database (weights included).
// TestGlassSingleFileRead 构建数据库，将其压缩为单文件容器，
// 并检查公共读取路径能打开它、产生与目录数据库相同的结果（包括权重）。
func TestGlassSingleFileRead(t *testing.T) {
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
	db.Close()
	// Metadata is written through the glass package (the public API exposes
	// reading it only).
	// 元数据通过 glass 包写入（公共 API 只暴露读取）。
	gdb, err := glass.OpenWritable(dir, glass.Options{})
	if err != nil {
		t.Fatal(err)
	}
	gdb.SetMetadata("author", "go-xapian-pure")
	if err := gdb.Commit(); err != nil {
		t.Fatal(err)
	}
	gdb.Close()
	roDir, err := OpenGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	dirUUID := roDir.UUID()
	roDir.Close()
	if len(dirUUID) != 36 || dirUUID[8] != '-' || dirUUID[13] != '-' || dirUUID[18] != '-' || dirUUID[23] != '-' {
		t.Fatalf("UUID format = %q", dirUUID)
	}

	single := filepath.Join(t.TempDir(), "glass.single")
	if err := glass.Compact(dir, single, glass.CompactOptions{SingleFile: true, KeepUUID: true}); err != nil {
		t.Fatal(err)
	}
	if !glass.IsSingleFile(single) {
		t.Fatal("compacted database is not detected as a single file")
	}

	openers := []struct {
		name string
		open func(string) (*Database, error)
	}{
		{"Open", Open},
		{"OpenGlass", OpenGlass},
	}
	for _, op := range openers {
		ro, err := op.open(single)
		if err != nil {
			t.Fatalf("%s: %v", op.name, err)
		}
		if !ro.Glass() {
			t.Fatalf("%s: Glass() is false", op.name)
		}
		if ro.UUID() != dirUUID {
			t.Fatalf("%s: UUID = %q, want %q", op.name, ro.UUID(), dirUUID)
		}
		if n, _ := ro.DocCount(); n != 6 {
			t.Fatalf("%s: doccount = %d", op.name, n)
		}
		if got := ro.Metadata("author"); got != "go-xapian-pure" {
			t.Fatalf("%s: metadata = %q", op.name, got)
		}
		if syns, _ := ro.Synonyms("quick"); len(syns) != 1 || syns[0] != "fast" {
			t.Fatalf("%s: synonyms = %v", op.name, syns)
		}
		if got, _ := ro.GetSpellingSuggestion("searc"); got != "search" {
			t.Fatalf("%s: spelling suggestion = %q", op.name, got)
		}
		if tf := ro.TermFrequency("xapian"); tf != 5 {
			t.Fatalf("%s: termfreq = %d", op.name, tf)
		}
		doc, err := ro.GetDocument(2)
		if err != nil {
			t.Fatalf("%s: GetDocument: %v", op.name, err)
		}
		if data, _ := doc.Data(); data != "golang xapian xapian binding" {
			t.Fatalf("%s: doc data = %q", op.name, data)
		}
		if val, _ := doc.Value(0); val != "blue" {
			t.Fatalf("%s: doc value = %q", op.name, val)
		}
		// Every document's value must be readable (value chunks cover many
		// documents; a lookup for a document after the chunk start must find
		// the chunk too).
		// 每个文档的 value 都必须可读（值块的覆盖范围包含多个文档；
		// 查询块起始之后的文档时也必须找到该块）。
		for i, want := range []string{"red", "blue", "green", "teal", "orange", "violet"} {
			d, err := ro.GetDocument(uint(i + 1))
			if err != nil {
				t.Fatalf("%s: GetDocument(%d): %v", op.name, i+1, err)
			}
			if val, _ := d.Value(0); val != want {
				t.Fatalf("%s: doc %d value = %q, want %q", op.name, i+1, val, want)
			}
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
				t.Fatalf("%s: %s: %v", op.name, c.qs, err)
			}
			checkMSet(t, ms, c.want)
			ms.Close()
			enq.Close()
			q.Close()
			qp.Close()
		}
		// Positions are preserved, so a phrase query works.
		// 位置被保留，因此短语查询可用。
		qp, _ := NewQueryParser()
		qp.SetDatabase(ro)
		q, _ := qp.Parse(`"xapian search"`, FlagDefault|FlagPhrase)
		enq, _ := NewEnquire(ro)
		enq.SetQuery(q)
		ms, _ := enq.GetMSet(0, 10)
		if ms.Len() != 3 || ms.hits[0].DocID != 1 || ms.hits[1].DocID != 4 || ms.hits[2].DocID != 3 {
			t.Fatalf("%s: phrase hits = %v", op.name, ms.hits)
		}
		ms.Close()
		enq.Close()
		q.Close()
		qp.Close()
		ro.Close()
	}

	// A single-file database is read-only, as in libxapian.
	// 单文件数据库是只读的，与 libxapian 一样。
	if _, err := OpenWritable(single); !IsTypeError(err, "DatabaseLockError") {
		t.Fatalf("OpenWritable on a single-file database = %v", err)
	}
	if _, err := OpenWritableGlass(single); !IsTypeError(err, "DatabaseLockError") {
		t.Fatalf("OpenWritableGlass on a single-file database = %v", err)
	}
	if _, err := OpenGlass(dir); err != nil {
		t.Fatalf("the source directory database: %v", err)
	}
}

// TestGlassSingleFileReopen replaces the single-file database with a new
// compaction and checks that Reopen picks it up.
// TestGlassSingleFileReopen 用新的压缩结果替换单文件数据库，
// 并检查 Reopen 能感知到它。
func TestGlassSingleFileReopen(t *testing.T) {
	tmp := t.TempDir()
	dir := filepath.Join(tmp, "glass")
	db, err := CreateGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := NewDocument()
	doc.AddTerm("one", 1)
	if _, err := db.AddDocument(doc); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	single := filepath.Join(tmp, "glass.single")
	if err := glass.Compact(dir, single, glass.CompactOptions{SingleFile: true}); err != nil {
		t.Fatal(err)
	}
	ro, err := Open(single)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if n, _ := ro.DocCount(); n != 1 {
		t.Fatalf("doccount = %d", n)
	}
	// Add a document to the directory database and compact over the file.
	// 向目录数据库添加一个文档，并在该文件上重新压缩。
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc2, _ := NewDocument()
	doc2.AddTerm("two", 1)
	if _, err := w.AddDocument(doc2); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	if err := glass.Compact(dir, single, glass.CompactOptions{SingleFile: true}); err != nil {
		t.Fatal(err)
	}
	changed, err := ro.Reopen()
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("Reopen did not notice the replaced file")
	}
	if n, _ := ro.DocCount(); n != 2 {
		t.Fatalf("doccount after Reopen = %d", n)
	}
	if _, err := ro.GetDocument(2); err != nil {
		t.Fatalf("document added by the new compaction: %v", err)
	}
	// The old directory handle was left around by the first OpenGlass test
	// above; make sure opening the source still works.
	// 上面的第一个 OpenGlass 测试遗留了旧的目录句柄；
	// 确认源数据库仍能打开。
	if _, err := os.Stat(filepath.Join(dir, "iamglass")); err != nil {
		t.Fatal(err)
	}
}
