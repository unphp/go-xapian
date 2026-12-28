package xapian

import (
	"math"
	"path/filepath"
	"testing"
)

type wantHit struct {
	Doc    uint
	Weight float64
}

func checkMSet(t *testing.T, ms *MSet, want []wantHit) {
	t.Helper()
	if ms.Len() != len(want) {
		t.Fatalf("MSet Len = %d, want %d", ms.Len(), len(want))
	}
	for i, w := range want {
		got, err := ms.Item(i)
		if err != nil {
			t.Fatal(err)
		}
		if got.DocID != w.Doc {
			t.Fatalf("hit %d docid = %d, want %d", i, got.DocID, w.Doc)
		}
		if math.Abs(got.Weight-w.Weight) > 1e-12 {
			t.Fatalf("hit %d weight = %.15g, want %.15g", i, got.Weight, w.Weight)
		}
	}
}

func buildRankingParityDB(t *testing.T) *Database {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ranking-parity.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs := []struct {
		terms []string
		wdfs  []uint32
	}{
		{[]string{"xapian", "search", "engine"}, []uint32{1, 1, 1}},
		{[]string{"golang", "xapian", "binding"}, []uint32{1, 2, 1}},
		{[]string{"xapian", "search", "engine", "library"}, []uint32{1, 2, 1, 1}},
		{[]string{"xapian", "golang", "search"}, []uint32{1, 1, 1}},
		{[]string{"library", "engine"}, []uint32{1, 1}},
		{[]string{"xapian"}, []uint32{1}},
		{[]string{"wild"}, []uint32{1}},
		{[]string{"wilder"}, []uint32{2}},
		{[]string{"wildest"}, []uint32{1}},
	}
	for _, d := range docs {
		doc, _ := NewDocument()
		for i, term := range d.terms {
			if err := doc.AddTerm(term, d.wdfs[i]); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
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
	t.Cleanup(func() { rdb.Close() })
	return rdb
}

func TestRankingAndWildcardWeightParity(t *testing.T) {
	db := buildRankingParityDB(t)
	run := func(qs string, flags QueryParserFlag) *MSet {
		t.Helper()
		qp, _ := NewQueryParser()
		defer qp.Close()
		qp.SetDatabase(db)
		q, err := qp.Parse(qs, flags)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		enq, _ := NewEnquire(db)
		defer enq.Close()
		enq.SetQuery(q)
		ms, err := enq.GetMSet(0, 20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ms.Close() })
		return ms
	}

	// Weight/order values captured from libxapian 2.2.1 for this corpus.
	// 从 libxapian 2.2.1 为此语料库捕获的权重/顺序值。
	checkMSet(t, run("xapian", FlagDefault), []wantHit{
		{2, 0.413412850673439},
		{6, 0.391936858430663},
		{1, 0.324506861281302},
		{4, 0.324506861281302},
		{3, 0.271884127019469},
	})
	// Equal weights must be ordered by docid ascending (Xapian's default
	// ascending order), including the doc1/doc4 tie above.
	// 相同权重必须按 docid 升序排列（Xapian 的默认升序），包括上面的 doc1/doc4 并列。
	ms := run("xapian", FlagDefault)
	if r1, _ := ms.Item(2); r1.DocID != 1 {
		t.Fatalf("tie order: result 2 docid = %d, want 1", r1.DocID)
	}
	if r2, _ := ms.Item(3); r2.DocID != 4 {
		t.Fatalf("tie order: result 3 docid = %d, want 4", r2.DocID)
	}
	// Wildcard expansion is weighted like OP_SYNONYM (combined statistics),
	// matching libxapian's WILDCARD SYNONYM weighting.
	// 通配符展开按 OP_SYNONYM（合并统计）加权，与 libxapian 的 WILDCARD SYNONYM
	// 加权一致。
	checkMSet(t, run("wild*", FlagDefault|FlagWildcard), []wantHit{
		{8, 0.903071862534972},
		{7, 0.750605184444652},
		{9, 0.750605184444652},
	})
}

func TestFuzzyWeightParity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fuzzy-parity.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{"search", "serach", "searcher", "sercher", "searh"} {
		doc, _ := NewDocument()
		doc.AddTerm(term, 1)
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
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
	defer rdb.Close()
	qp, _ := NewQueryParser()
	defer qp.Close()
	qp.SetDatabase(rdb)
	q, err := qp.Parse("search~", FlagDefault|FlagFuzzy)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	enq, _ := NewEnquire(rdb)
	defer enq.Close()
	enq.SetQuery(q)
	ms, err := enq.GetMSet(0, 20)
	if err != nil {
		t.Fatal(err)
	}
	defer ms.Close()
	checkMSet(t, ms, []wantHit{
		{1, 0.305381649551182},
		{2, 0.305381649551182},
		{3, 0.305381649551182},
		{5, 0.305381649551182},
	})
}

func TestProperNounStemmingParity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "stemq-parity.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	stem, err := NewStem("english")
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{"Running shoes", "running fast", "run", "runs", "runner", "company", "companies", "apple", "apples"}
	for _, text := range texts {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		tg.SetStemmer(stem)
		tg.SetDocument(doc)
		if err := tg.IndexText(text, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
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
	defer rdb.Close()
	search := func(qs string, flags QueryParserFlag) *MSet {
		qp, _ := NewQueryParser()
		defer qp.Close()
		qp.SetDatabase(rdb)
		qp.SetStemmer(stem)
		q, err := qp.Parse(qs, flags)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		enq, _ := NewEnquire(rdb)
		defer enq.Close()
		enq.SetQuery(q)
		ms, err := enq.GetMSet(0, 20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ms.Close() })
		return ms
	}
	// Lowercase words are stemmed; uppercase-initial words are not unless
	// FlagNoProperNounHeuristic is set (Xapian's English stemmer heuristic).
	// 小写词会被词干化；首字母大写的词不会，除非设置了 FlagNoProperNounHeuristic
	// （Xapian 的英语词干器启发式规则）。
	checkMSet(t, search("running", FlagDefault), []wantHit{
		{3, 0.499634742189848},
		{4, 0.499634742189848},
		{1, 0.411463905332816},
		{2, 0.411463905332816},
	})
	checkMSet(t, search("Running", FlagDefault), []wantHit{
		{1, 0.947822366694055},
		{2, 0.947822366694055},
	})
	checkMSet(t, search("Running", FlagDefault|FlagNoProperNounHeuristic), []wantHit{
		{3, 0.499634742189848},
		{4, 0.499634742189848},
		{1, 0.411463905332816},
		{2, 0.411463905332816},
	})
}
