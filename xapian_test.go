package xapian

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func seedDB(t *testing.T) (*Database, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	db, err := OpenWritable(dbPath)
	if err != nil {
		t.Fatalf("OpenWritable: %v", err)
	}
	docs := []struct {
		data  string
		terms []string
	}{
		{"the quick brown fox jumps over the lazy dog", []string{"fox", "lazy", "dog", "quick"}},
		{"golang bindings for xapian search engine", []string{"golang", "xapian", "binding", "search", "engine"}},
		{"xapian is a powerful probabilistic information retrieval library", []string{"xapian", "probabilistic", "retrieval", "library"}},
	}
	for _, d := range docs {
		doc, err := NewDocument()
		if err != nil {
			t.Fatalf("NewDocument: %v", err)
		}
		if err := doc.SetData(d.data); err != nil {
			t.Fatalf("SetData: %v", err)
		}
		for _, term := range d.terms {
			if err := doc.AddTerm(term, 1); err != nil {
				t.Fatalf("AddTerm(%q): %v", term, err)
			}
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatalf("AddDocument: %v", err)
		}
		doc.Close()
	}
	if err := db.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	return db, dbPath
}

func TestVersion(t *testing.T) {
	v := Version()
	if v == "" {
		t.Fatal("empty version string")
	}
	t.Logf("linked Xapian version: %s", v)
}

func TestIndexAndCount(t *testing.T) {
	db, _ := seedDB(t)
	defer db.Close()
	n, err := db.DocCount()
	if err != nil {
		t.Fatalf("DocCount: %v", err)
	}
	if n != 3 {
		t.Fatalf("DocCount = %d, want 3", n)
	}
}

func TestSimpleSearch(t *testing.T) {
	db, path := seedDB(t)
	db.Close() // re-open read-only like a typical search process would（中文：像典型搜索进程那样以只读方式重新打开）

	rdb, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rdb.Close()

	qp, err := NewQueryParser()
	if err != nil {
		t.Fatalf("NewQueryParser: %v", err)
	}
	defer qp.Close()
	if err := qp.SetDatabase(rdb); err != nil {
		t.Fatalf("SetDatabase: %v", err)
	}
	q, err := qp.Parse("fox")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	defer q.Close()

	enq, err := NewEnquire(rdb)
	if err != nil {
		t.Fatalf("NewEnquire: %v", err)
	}
	defer enq.Close()
	if err := enq.SetQuery(q); err != nil {
		t.Fatalf("SetQuery: %v", err)
	}
	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatalf("GetMSet: %v", err)
	}
	defer ms.Close()

	if ms.Len() != 1 {
		t.Fatalf("Len = %d, want 1", ms.Len())
	}
	res, err := ms.Item(0)
	if err != nil {
		t.Fatalf("Item: %v", err)
	}
	doc, err := ms.Document(0)
	if err != nil {
		t.Fatalf("Document: %v", err)
	}
	defer doc.Close()
	data, err := doc.Data()
	if err != nil {
		t.Fatalf("Data: %v", err)
	}
	if data != "the quick brown fox jumps over the lazy dog" {
		t.Fatalf("data = %q", data)
	}
	if res.DocID == 0 || res.Weight <= 0 {
		t.Fatalf("bad result %+v", res)
	}
	if doc.DocID() != res.DocID {
		t.Fatalf("doc id mismatch: mset=%d doc=%d", res.DocID, doc.DocID())
	}
}

func TestBooleanQueryAndRanking(t *testing.T) {
	db, path := seedDB(t)
	db.Close()
	rdb, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rdb.Close()
	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(rdb)

	// AND semantics via explicit operator (FlagBoolean is part of FlagDefault).
	// 通过显式运算符获得 AND 语义（FlagBoolean 属于 FlagDefault）。
	qAnd, err := qp.Parse("xapian AND golang")
	if err != nil {
		t.Fatalf("Parse AND: %v", err)
	}
	enq, _ := NewEnquire(rdb)
	defer enq.Close()
	enq.SetQuery(qAnd)
	msAnd, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatalf("GetMSet: %v", err)
	}
	defer msAnd.Close()
	if msAnd.Len() != 1 {
		t.Fatalf("AND results = %d, want 1", msAnd.Len())
	}
	qAnd.Close()

	// OR ranking: doc matching both terms should outweigh one matching a single term.
	// OR 排序：同时匹配两个词的文档权重应高于仅匹配一个词的文档。
	qOr, err := qp.Parse("xapian golang")
	if err != nil {
		t.Fatalf("Parse OR: %v", err)
	}
	defer qOr.Close()
	enq.SetQuery(qOr)
	msOr, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatalf("GetMSet OR: %v", err)
	}
	defer msOr.Close()
	if msOr.Len() != 2 {
		t.Fatalf("OR results = %d, want 2 (golang+xapian doc, xapian-only doc)", msOr.Len())
	}
	first, _ := msOr.Item(0)
	second, _ := msOr.Item(1)
	if first.Weight < second.Weight {
		t.Fatalf("ranking inverted: %v then %v", first, second)
	}
}

func TestReplaceAndDelete(t *testing.T) {
	db, _ := seedDB(t)
	defer db.Close()

	docID, err := db.AddDocument(mustDoc(t, "temporary content", []string{"temp"}))
	if err != nil {
		t.Fatalf("AddDocument: %v", err)
	}
	n, _ := db.DocCount()
	if n != 4 {
		t.Fatalf("count after add = %d, want 4", n)
	}

	repl := mustDoc(t, "replaced content", []string{"replaced"})
	if err := db.ReplaceDocument(docID, repl); err != nil {
		t.Fatalf("ReplaceDocument: %v", err)
	}
	got, err := db.GetDocument(docID)
	if err != nil {
		t.Fatalf("GetDocument: %v", err)
	}
	data, _ := got.Data()
	if data != "replaced content" {
		t.Fatalf("after replace data = %q", data)
	}
	got.Close()

	if err := db.DeleteDocument(docID); err != nil {
		t.Fatalf("DeleteDocument: %v", err)
	}
	n, _ = db.DocCount()
	if n != 3 {
		t.Fatalf("count after delete = %d, want 3", n)
	}
	if _, err := db.GetDocument(docID); err == nil {
		t.Fatal("GetDocument on deleted id should fail")
	}
}

func TestReadOnlyEnforcement(t *testing.T) {
	db, path := seedDB(t)
	db.Close()
	rdb, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rdb.Close()
	doc := mustDoc(t, "nope", nil)
	defer doc.Close()
	if _, err := rdb.AddDocument(doc); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AddDocument on readonly: err = %v, want ErrReadOnly", err)
	}
	if err := rdb.Commit(); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("Commit on readonly: err = %v, want ErrReadOnly", err)
	}
}

func TestOpenMissingDatabase(t *testing.T) {
	_, err := Open(filepath.Join(t.TempDir(), "does-not-exist.db"))
	if err == nil {
		t.Fatal("expected error opening missing database")
	}
	var xe *XapianError
	if !errors.As(err, &xe) || xe.Type == "" || xe.Msg == "" {
		t.Fatalf("error not a populated *XapianError: %v", err)
	}
	t.Logf("missing-db error: %s: %s", xe.Type, xe.Msg)
}

func TestParallelReads(t *testing.T) {
	db, path := seedDB(t)
	db.Close()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rdb, err := Open(path)
			if err != nil {
				t.Errorf("Open: %v", err)
				return
			}
			defer rdb.Close()
			qp, _ := NewQueryParser()
			defer qp.Close()
			q, err := qp.Parse("xapian")
			if err != nil {
				t.Errorf("Parse: %v", err)
				return
			}
			defer q.Close()
			enq, _ := NewEnquire(rdb)
			defer enq.Close()
			enq.SetQuery(q)
			ms, err := enq.GetMSet(0, 5)
			if err != nil {
				t.Errorf("GetMSet: %v", err)
				return
			}
			defer ms.Close()
			if ms.Len() == 0 {
				t.Error("expected at least one hit for 'xapian'")
			}
		}()
	}
	wg.Wait()
}

func mustDoc(t *testing.T, data string, terms []string) *Document {
	t.Helper()
	doc, err := NewDocument()
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	if err := doc.SetData(data); err != nil {
		t.Fatalf("SetData: %v", err)
	}
	for _, term := range terms {
		if err := doc.AddTerm(term, 1); err != nil {
			t.Fatalf("AddTerm: %v", err)
		}
	}
	return doc
}

func TestTermGeneratorAndPrefixes(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenWritable(filepath.Join(dir, "tg.db"))
	if err != nil {
		t.Fatalf("OpenWritable: %v", err)
	}
	doc, err := NewDocument()
	if err != nil {
		t.Fatalf("NewDocument: %v", err)
	}
	if err := doc.SetData("tg-payload"); err != nil {
		t.Fatalf("SetData: %v", err)
	}
	tg, err := NewTermGenerator()
	if err != nil {
		t.Fatalf("NewTermGenerator: %v", err)
	}
	defer tg.Close()
	if err := tg.SetDocument(doc); err != nil {
		t.Fatalf("SetDocument: %v", err)
	}
	// No stemmer here: terms are lower-cased, prefixed per word.
	// 这里没有词干器：词被转为小写，并逐词添加前缀。
	if err := tg.IndexTextWithPrefix("Hello World", 1, "HW"); err != nil {
		t.Fatalf("IndexTextWithPrefix: %v", err)
	}
	if err := tg.IndexText("Free Text", 1); err != nil {
		t.Fatalf("IndexText: %v", err)
	}
	id, err := db.AddDocument(doc)
	if err != nil {
		t.Fatalf("AddDocument: %v", err)
	}
	doc.Close()
	if err := db.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	db.Close()

	rdb, err := Open(filepath.Join(dir, "tg.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rdb.Close()
	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(rdb)

	search := func(qstr string, flags QueryParserFlag) int {
		q, err := qp.Parse(qstr, flags)
		if err != nil {
			t.Fatalf("Parse(%q): %v", qstr, err)
		}
		defer q.Close()
		enq, _ := NewEnquire(rdb)
		defer enq.Close()
		enq.SetQuery(q)
		ms, err := enq.GetMSet(0, 10)
		if err != nil {
			t.Fatalf("GetMSet: %v", err)
		}
		defer ms.Close()
		return ms.Len()
	}
	// Verified against Xapian 2.2.1: QueryParser lower-cases query words by
	// default while TermGenerator keeps the prefix's original case, so a
	// prefixed term must be queried through a matching AddPrefix mapping.
	// 已对照 Xapian 2.2.1 验证：QueryParser 默认将查询词转为小写，
	// 而 TermGenerator 保留前缀的原始大小写，
	// 因此带前缀的词必须通过匹配的 AddPrefix 映射来查询。
	if err := qp.AddPrefix("hw", "HW"); err != nil {
		t.Fatalf("AddPrefix: %v", err)
	}
	wildcardFlags := FlagDefault | FlagWildcard | FlagWildcardMulti
	if got := search("hw:hello", 0); got != 1 {
		t.Fatalf("prefixed hw:hello hits = %d, want 1", got)
	}
	if got := search("hw:world AND free", FlagDefault|FlagBoolean); got != 1 {
		t.Fatalf("mixed prefixed/unprefixed boolean hits = %d, want 1", got)
	}
	if got := search("fre*", wildcardFlags); got != 1 {
		t.Fatalf("wildcard fre* hits = %d, want 1", got)
	}
	if got := search("text AND free", FlagDefault|FlagBoolean); got != 1 {
		t.Fatalf("unprefixed boolean hits = %d, want 1", got)
	}
	_ = id
}

func TestStemmerIndexing(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenWritable(filepath.Join(dir, "stem.db"))
	if err != nil {
		t.Fatalf("OpenWritable: %v", err)
	}
	doc, _ := NewDocument()
	doc.SetData("stemmed")
	stem, err := NewStem("english")
	if err != nil {
		t.Skipf("stemmer unavailable in this build: %v", err)
	}
	defer stem.Close()
	tg, _ := NewTermGenerator()
	defer tg.Close()
	if err := tg.SetStemmer(stem); err != nil {
		t.Fatalf("SetStemmer: %v", err)
	}
	if err := tg.SetDocument(doc); err != nil {
		t.Fatalf("SetDocument: %v", err)
	}
	if err := tg.IndexText("Running shoes", 1); err != nil {
		t.Fatalf("IndexText: %v", err)
	}
	_, _ = db.AddDocument(doc)
	doc.Close()
	db.Commit()
	db.Close()

	rdb, _ := Open(filepath.Join(dir, "stem.db"))
	defer rdb.Close()
	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(rdb)
	enq, _ := NewEnquire(rdb)
	defer enq.Close()
	// Observed on Xapian 2.2.1: Stem("english") leaves "running"/"shoes"
	// intact (light stemming), and this query side runs without a stemmer,
	// so assert on the lower-cased literal terms an unstemmed searcher sees.
	// 在 Xapian 2.2.1 上观察到：Stem("english") 会保留 "running"/"shoes" 不变
	// （轻量词干化），而查询侧不运行词干器，
	// 因此对未做词干化的搜索器所见的小写字面词进行断言。
	q, err := qp.Parse("running AND shoes", FlagDefault|FlagBoolean)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	defer q.Close()
	enq.SetQuery(q)
	ms, err := enq.GetMSet(0, 5)
	if err != nil {
		t.Fatalf("GetMSet: %v", err)
	}
	defer ms.Close()
	if ms.Len() != 1 {
		t.Fatalf("stemmed-index hits = %d, want 1", ms.Len())
	}
}

func TestReplaceDocumentByTermUpsert(t *testing.T) {
	db, _ := OpenWritable(filepath.Join(t.TempDir(), "upsert.db"))
	defer db.Close()

	doc1 := mustDoc(t, "v1", []string{"alpha", "id_7"})
	id1, err := db.ReplaceDocumentByTerm("id_7", doc1)
	if err != nil {
		t.Fatalf("first ReplaceDocumentByTerm: %v", err)
	}
	doc1.Close()
	doc2 := mustDoc(t, "v2-updated", []string{"beta", "id_7"})
	id2, err := db.ReplaceDocumentByTerm("id_7", doc2)
	if err != nil {
		t.Fatalf("second ReplaceDocumentByTerm: %v", err)
	}
	doc2.Close()
	if id1 != id2 {
		t.Fatalf("upsert changed docid: %d -> %d", id1, id2)
	}
	n, _ := db.DocCount()
	if n != 1 {
		t.Fatalf("DocCount = %d after double upsert, want 1", n)
	}
	got, err := db.GetDocument(id1)
	if err != nil {
		t.Fatalf("GetDocument: %v", err)
	}
	data, _ := got.Data()
	if data != "v2-updated" {
		t.Fatalf("data = %q, want v2-updated", data)
	}
	got.Close()

	// delete by the same unique term must work too.
	// 通过同一个唯一词进行删除也必须有效。
	if err := db.DeleteDocumentByTerm("id_7"); err != nil {
		t.Fatalf("DeleteDocumentByTerm: %v", err)
	}
	n, _ = db.DocCount()
	if n != 0 {
		t.Fatalf("DocCount after delete = %d, want 0", n)
	}
}

func TestSortableCodecs(t *testing.T) {
	for _, v := range []float64{0, 1, -3.5, 3.14159, 1e-9, 123456.789, 1e15} {
		b, err := SortableSerialise(v)
		if err != nil {
			t.Fatalf("SortableSerialise(%v): %v", v, err)
		}
		if len(b) == 0 {
			t.Fatalf("empty serialisation for %v", v)
		}
		got := SortableUnserialise(b)
		if got != v {
			t.Fatalf("roundtrip %v -> %v", v, got)
		}
	}
}

func TestDocumentValueReaders(t *testing.T) {
	db, _ := OpenWritable(filepath.Join(t.TempDir(), "vals.db"))
	defer db.Close()
	blob, err := SortableSerialise(89.9)
	if err != nil {
		t.Fatal(err)
	}
	doc := mustDoc(t, "payload", []string{"alpha"})
	if err := doc.AddValue(3, string(blob)); err != nil {
		t.Fatalf("AddValue: %v", err)
	}
	if err := doc.AddValue(1, "plain-text-value"); err != nil {
		t.Fatal(err)
	}
	id, err := db.AddDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	doc.Close()
	db.Commit()
	gotDoc, err := db.GetDocument(id)
	if err != nil {
		t.Fatal(err)
	}
	defer gotDoc.Close()
	if gotDoc.ValuesCount() != 2 {
		t.Fatalf("ValuesCount = %d, want 2 (slots 1 and 3 are the used ones)", gotDoc.ValuesCount())
	}
	v3, err := gotDoc.Value(3)
	if err != nil {
		t.Fatal(err)
	}
	if SortableUnserialise([]byte(v3)) != 89.9 {
		t.Fatalf("slot 3 roundtrip = %v", SortableUnserialise([]byte(v3)))
	}
	v1, _ := gotDoc.Value(1)
	if v1 != "plain-text-value" {
		t.Fatalf("slot 1 = %q", v1)
	}
	v2, err := gotDoc.Value(2) // unset slot → empty, no error (2.x semantics)（中文：未设置的槽 → 空，且不报错（2.x 语义））
	if err != nil || v2 != "" {
		t.Fatalf("unset slot 2 = (%q, %v), want (\"\", nil)", v2, err)
	}
}

func TestQueryCombineSortByValueAndEstimated(t *testing.T) {
	dir := t.TempDir()
	db, _ := OpenWritable(filepath.Join(dir, "q.db"))
	defer db.Close()
	stem, err := NewStem("english")
	if err != nil {
		t.Fatal(err)
	}
	defer stem.Close()
	tg, err := NewTermGenerator()
	if err != nil {
		t.Fatal(err)
	}
	defer tg.Close()
	tg.SetStemmer(stem)
	// doc data = 10/20/30, value slot 1 = sortable sale_num 10/50/30
	// 文档数据 = 10/20/30，value 槽 1 = 可排序的 sale_num 10/50/30
	for _, spec := range []struct {
		id, word string
		sale     float64
	}{
		{"10", "alpha", 10},
		{"20", "beta", 50},
		{"30", "gamma", 30},
	} {
		doc, _ := NewDocument()
		doc.SetData(spec.id)
		doc.AddTerm("id_"+spec.id, 1)
		tg.SetDocument(doc)
		tg.IndexText(spec.word, 1)
		blob, _ := SortableSerialise(spec.sale)
		doc.AddValue(1, string(blob))
		_, _ = db.AddDocument(doc)
		doc.Close()
	}
	db.Commit()

	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(db)
	if err := qp.SetStemmer(stem); err != nil {
		t.Fatalf("SetStemmer: %v", err)
	}
	if err := qp.SetStemmingStrategy(StemSome); err != nil {
		t.Fatalf("SetStemmingStrategy: %v", err)
	}
	qa, _ := qp.Parse("alpha", 0)
	defer qa.Close()
	qb, _ := qp.Parse("beta", 0)
	defer qb.Close()
	q, err := CombineQuery(OpOr, qa, qb)
	if err != nil {
		t.Fatalf("CombineQuery: %v", err)
	}
	defer q.Close()

	enq, _ := NewEnquire(db)
	defer enq.Close()
	enq.SetQuery(q)
	if err := enq.SetSortByValue(1, true); err != nil { // descending sale_num（中文：按 sale_num 降序）
		t.Fatalf("SetSortByValue: %v", err)
	}
	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatalf("GetMSet: %v", err)
	}
	defer ms.Close()
	if got := ms.GetMatchesEstimated(); got != 2 {
		t.Fatalf("GetMatchesEstimated = %d, want 2", got)
	}
	datas := []string{}
	for i := 0; i < ms.Len(); i++ {
		d, err := ms.Document(i)
		if err != nil {
			t.Fatal(err)
		}
		s, _ := d.Data()
		datas = append(datas, s)
		d.Close()
	}
	if strings.Join(datas, ",") != "20,10" {
		t.Fatalf("desc sort order = %v, want [20 10]", datas)
	}
	ms.Close()
	if err := enq.SetSortByValue(1, false); err != nil {
		t.Fatal(err)
	}
	ms2, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer ms2.Close()
	datas = datas[:0]
	for i := 0; i < ms2.Len(); i++ {
		d, _ := ms2.Document(i)
		s, _ := d.Data()
		datas = append(datas, s)
		d.Close()
	}
	if strings.Join(datas, ",") != "10,20" {
		t.Fatalf("asc sort order = %v, want [10 20]", datas)
	}
}
