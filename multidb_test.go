package xapian

import (
	"path/filepath"
	"sort"
	"testing"
)

func TestMultiDatabaseShards(t *testing.T) {
	base := t.TempDir()
	dir1 := filepath.Join(base, "shard1")
	dir2 := filepath.Join(base, "shard2")

	writeShard := func(dir string, datas []string, terms [][]string) {
		db, err := OpenWritable(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i, data := range datas {
			doc, _ := NewDocument()
			doc.SetData(data)
			for _, term := range terms[i] {
				doc.AddTerm(term, 1)
			}
			if _, err := db.AddDocument(doc); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	writeShard(dir1, []string{"s1-1", "s1-2"}, [][]string{{"common", "one"}, {"common", "two"}})
	writeShard(dir2, []string{"s2-1", "s2-2"}, [][]string{{"common", "three"}, {"four"}})

	db1, err := Open(dir1)
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	db2, err := Open(dir2)
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	multi, err := NewDatabase()
	if err != nil {
		t.Fatal(err)
	}
	defer multi.Close()
	if err := multi.AddDatabase(db1); err != nil {
		t.Fatal(err)
	}
	if err := multi.AddDatabase(db2); err != nil {
		t.Fatal(err)
	}
	if multi.NumShards() != 2 {
		t.Fatalf("NumShards = %d, want 2", multi.NumShards())
	}
	if n, err := multi.DocCount(); err != nil || n != 4 {
		t.Fatalf("DocCount = %d, %v; want 4", n, err)
	}
	// Docids are interleaved as in libxapian (backends/multi.h): global
	// docid d belongs to shard (d - 1) % n at local docid (d - 1) / n + 1.
	// docid 的编排与 libxapian（backends/multi.h）相同：全局 docid d
	// 属于分片 (d - 1) % n，局部 docid 为 (d - 1) / n + 1。
	want := map[uint]string{1: "s1-1", 3: "s1-2", 2: "s2-1", 4: "s2-2"}
	for id, data := range want {
		doc, err := multi.GetDocument(id)
		if err != nil {
			t.Fatalf("GetDocument(%d): %v", id, err)
		}
		got, _ := doc.Data()
		if got != data {
			t.Fatalf("doc %d data = %q, want %q", id, got, data)
		}
	}
	// Search spans both shards.
	// 搜索跨越两个分片。
	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(multi)
	q, err := qp.Parse("common")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	enq, _ := NewEnquire(multi)
	defer enq.Close()
	enq.SetQuery(q)
	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer ms.Close()
	if ms.Len() != 3 {
		t.Fatalf("cross-shard search Len = %d, want 3", ms.Len())
	}
	ids := []uint{}
	for i := 0; i < ms.Len(); i++ {
		r, _ := ms.Item(i)
		ids = append(ids, r.DocID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) != 3 || ids[0] != 1 || ids[1] != 2 || ids[2] != 3 {
		t.Fatalf("cross-shard docids = %v, want [1 2 3] (s1-1, s2-1, s1-2)", ids)
	}
	// Read-only enforcement on the composite.
	// 组合数据库上的只读强制。
	if err := multi.AddSynonym("a", "b"); err != ErrReadOnly {
		t.Fatalf("AddSynonym on composite = %v, want ErrReadOnly", err)
	}
	doc, _ := NewDocument()
	if _, err := multi.AddDocument(doc); err != ErrReadOnly {
		t.Fatalf("AddDocument on composite = %v, want ErrReadOnly", err)
	}
	if err := multi.AddDatabase(multi); !IsTypeError(err, "InvalidArgumentError") {
		t.Fatalf("self-add error = %v, want InvalidArgumentError", err)
	}
	if multi.Writable() {
		t.Fatal("composite reported writable")
	}
	// Closing the composite must not close the borrowed shards.
	// 关闭组合数据库不得关闭借用的分片。
	multi.Close()
	if _, err := db1.DocCount(); err != nil {
		t.Fatalf("shard closed by composite: %v", err)
	}
}

func TestMultiDatabaseExtrasAndWritableRestriction(t *testing.T) {
	base := t.TempDir()
	mk := func(name string, spellings map[string]uint32, syn map[string][]string) *Database {
		dir := filepath.Join(base, name)
		db, err := OpenWritable(dir)
		if err != nil {
			t.Fatal(err)
		}
		for w, f := range spellings {
			_ = db.AddSpelling(w, f)
		}
		for term, syns := range syn {
			for _, s := range syns {
				_ = db.AddSynonym(term, s)
			}
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
		db.Close()
		rdb, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		return rdb
	}
	d1 := mk("s1", map[string]uint32{"apple": 1}, map[string][]string{"car": {"auto"}})
	defer d1.Close()
	d2 := mk("s2", map[string]uint32{"apple": 2, "apply": 5}, map[string][]string{"car": {"automobile"}})
	defer d2.Close()
	multi, _ := NewDatabase()
	defer multi.Close()
	multi.AddDatabase(d1)
	multi.AddDatabase(d2)
	spell, err := multi.Spellings()
	if err != nil {
		t.Fatal(err)
	}
	if len(spell) != 2 || spell[0].Word != "apple" || spell[0].Freq != 3 ||
		spell[1].Word != "apply" || spell[1].Freq != 5 {
		t.Fatalf("combined Spellings = %+v", spell)
	}
	syns, err := multi.Synonyms("car")
	if err != nil {
		t.Fatal(err)
	}
	if len(syns) != 2 || syns[0] != "auto" || syns[1] != "automobile" {
		t.Fatalf("combined Synonyms = %v", syns)
	}
	if got, err := multi.GetSpellingSuggestion("appl"); err != nil || got != "apply" {
		t.Fatalf("combined suggestion = %q, %v; want apply (higher combined freq)", got, err)
	}

	// AddDatabase on a writable DB is rejected.
	// 在可写数据库上调用 AddDatabase 会被拒绝。
	wdb, err := OpenWritable(filepath.Join(base, "w"))
	if err != nil {
		t.Fatal(err)
	}
	defer wdb.Close()
	if err := wdb.AddDatabase(d1); !IsTypeError(err, "InvalidArgumentError") {
		t.Fatalf("AddDatabase on writable = %v, want InvalidArgumentError", err)
	}
}
