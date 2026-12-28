package xapian

import (
	"path/filepath"
	"testing"
)

// buildFacetDB creates five documents used by the ESet and facet tests.
// Doc1: apple, banana (color=red); doc2: apple, cherry (color=red);
// doc3: banana, durian (color=green); doc4: elderberry (color=green);
// doc5: fig (color=blue).
// buildFacetDB 创建 ESet 和分面测试使用的五个文档。
// Doc1：apple、banana（color=red）；doc2：apple、cherry（color=red）；
// doc3：banana、durian（color=green）；doc4：elderberry（color=green）；
// doc5：fig（color=blue）。
func buildFacetDB(t *testing.T) (*Database, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "facet.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	docs := []struct {
		terms []string
		color string
	}{
		{[]string{"apple", "banana"}, "red"},
		{[]string{"apple", "cherry"}, "red"},
		{[]string{"banana", "durian"}, "green"},
		{[]string{"elderberry"}, "green"},
		{[]string{"fig"}, "blue"},
	}
	for _, d := range docs {
		doc, _ := NewDocument()
		for _, term := range d.terms {
			if err := doc.AddTerm(term, 1); err != nil {
				t.Fatal(err)
			}
		}
		if err := doc.AddValue(0, d.color); err != nil {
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
	t.Cleanup(func() { rdb.Close() })
	return rdb, dir
}

func setQueryFor(t *testing.T, enq *Enquire, db *Database, qs string, flags ...QueryParserFlag) {
	t.Helper()
	qp, err := NewQueryParser()
	if err != nil {
		t.Fatal(err)
	}
	defer qp.Close()
	qp.SetDatabase(db)
	q, err := qp.Parse(qs, flags...)
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	if err := enq.SetQuery(q); err != nil {
		t.Fatal(err)
	}
}

func TestESetExpansion(t *testing.T) {
	db, _ := buildFacetDB(t)
	enq, err := NewEnquire(db)
	if err != nil {
		t.Fatal(err)
	}
	defer enq.Close()
	setQueryFor(t, enq, db, "apple")

	rset := NewRSet()
	rset.AddDocument(1)
	rset.AddDocument(2)

	es, err := enq.GetESet(10, rset)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	terms := []string{}
	for _, it := range es.Terms() {
		terms = append(terms, it.Term)
	}
	if len(terms) != 2 || terms[0] != "cherry" || terms[1] != "banana" {
		t.Fatalf("ESet terms = %v, want [cherry banana]", terms)
	}
	// Weights match Xapian 2.2.1's get_eset() for the same corpus/scheme
	// (verified against libxapian's default "prob" expansion scheme).
	// 权重与 Xapian 2.2.1 的 get_eset() 在相同语料/方案下一致
	// （已对照 libxapian 默认的 "prob" 扩展方案验证）。
	if w := es.Terms()[0].Weight; w < 1.7296979102713893 || w > 1.7296979102713895 {
		t.Fatalf("cherry weight = %.17g, want 1.7296979102713894", w)
	}
	if w := es.Terms()[1].Weight; w < 0.45406722112532504 || w > 0.45406722112532506 {
		t.Fatalf("banana weight = %.17g, want 0.45406722112532505", w)
	}
	if es.EBound() != 2 {
		t.Fatalf("EBound = %d, want 2 (query term excluded)", es.EBound())
	}
	// Including query terms surfaces apple with the highest weight.
	// 包含查询词项后，apple 以最高权重出现。
	es2, err := enq.GetESet(10, rset, WithESetFlags(ExpandIncludeQueryTerms))
	if err != nil {
		t.Fatal(err)
	}
	defer es2.Close()
	terms = terms[:0]
	for _, it := range es2.Terms() {
		terms = append(terms, it.Term)
	}
	if len(terms) != 3 || terms[0] != "apple" {
		t.Fatalf("ESet with query terms = %v, want apple first", terms)
	}
	if es2.EBound() != 3 {
		t.Fatalf("EBound = %d, want 3", es2.EBound())
	}
	// A minimum-weight above every weight yields an empty ESet.
	// 最小权重高于所有词项权重时，ESet 为空。
	es3, err := enq.GetESet(10, rset, WithESetMinWeight(1000))
	if err != nil {
		t.Fatal(err)
	}
	defer es3.Close()
	if es3.Len() != 0 {
		t.Fatalf("ESet with high min weight = %v, want empty", es3.Terms())
	}
	// The BO1 scheme must also work and produce non-empty results.
	// BO1 方案也必须正常工作并产生非空结果。
	if err := enq.SetExpansionScheme("bo1"); err != nil {
		t.Fatal(err)
	}
	es4, err := enq.GetESet(10, rset)
	if err != nil {
		t.Fatal(err)
	}
	defer es4.Close()
	if es4.Len() != 2 {
		t.Fatalf("BO1 ESet len = %d, want 2", es4.Len())
	}
	// BO1 weights also match libxapian 2.2.1 for this corpus.
	// 该语料下的 BO1 权重也与 libxapian 2.2.1 一致。
	if w := es4.Terms()[0].Weight; w < 2.84799690655494 || w > 2.84799690655496 {
		t.Fatalf("BO1 cherry weight = %.17g, want 2.84799690655495", w)
	}
	if w := es4.Terms()[1].Weight; w < 2.29278174922784 || w > 2.29278174922786 {
		t.Fatalf("BO1 banana weight = %.17g, want 2.29278174922785", w)
	}
	if err := enq.SetExpansionScheme("bogus"); !IsTypeError(err, "InvalidArgumentError") {
		t.Fatalf("bad scheme error = %v, want InvalidArgumentError", err)
	}
	// Empty RSet and zero maxItems produce empty ESets.
	// 空的 RSet 和 maxItems 为 0 都产生空的 ESet。
	empty, _ := enq.GetESet(10, NewRSet())
	if empty.Len() != 0 {
		t.Fatal("empty RSet produced terms")
	}
	zero, _ := enq.GetESet(0, rset)
	if zero.Len() != 0 {
		t.Fatal("maxItems=0 produced terms")
	}
}

func TestValueCountMatchSpyFacets(t *testing.T) {
	db, _ := buildFacetDB(t)
	enq, err := NewEnquire(db)
	if err != nil {
		t.Fatal(err)
	}
	defer enq.Close()
	setQueryFor(t, enq, db, "apple")
	spy := NewValueCountMatchSpy(0)
	if err := enq.AddMatchSpy(spy); err != nil {
		t.Fatal(err)
	}
	// Ask for only one hit; the spy must still see all matching documents.
	// 只请求一个命中；spy 必须仍能看到所有匹配文档。
	ms, err := enq.GetMSet(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer ms.Close()
	if ms.Len() != 1 {
		t.Fatalf("MSet len = %d, want 1", ms.Len())
	}
	if spy.Total() != 2 {
		t.Fatalf("spy total = %d, want 2", spy.Total())
	}
	vals := spy.Values()
	if len(vals) != 1 || vals[0].Value != "red" || vals[0].Count != 2 {
		t.Fatalf("facet values = %+v, want [red:2]", vals)
	}
	top := spy.TopValues(1)
	if len(top) != 1 || top[0].Value != "red" {
		t.Fatalf("TopValues = %+v", top)
	}
}

func TestRSetBasics(t *testing.T) {
	r := NewRSet()
	r.AddDocument(5)
	r.AddDocument(0) // ignored（中文：忽略）
	if r.Size() != 1 || !r.Contains(5) || r.Contains(6) || r.Contains(0) {
		t.Fatalf("RSet basics failed: size=%d", r.Size())
	}
	r.RemoveDocument(5)
	if r.Size() != 0 {
		t.Fatal("RemoveDocument failed")
	}
}

// TestESetAfterCompaction exercises the base-generation docterms path (the
// normal layout after automatic compaction), including ESet weights.
// TestESetAfterCompaction 覆盖基础代 docterms 路径（自动合并后的
// 常规布局），包括 ESet 权重。
func TestESetAfterCompaction(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "facet-compact.db")
	db, err := OpenWritable(dir)
	if err != nil {
		t.Fatal(err)
	}
	ds := db.st.(*diskStorage)
	ds.compactDeltaBytes = 1 // force compaction on the first commit（中文：强制在首次提交时合并）
	docs := []struct {
		terms []string
		color string
	}{
		{[]string{"apple", "banana"}, "red"},
		{[]string{"apple", "cherry"}, "red"},
		{[]string{"banana", "durian"}, "green"},
		{[]string{"elderberry"}, "green"},
		{[]string{"fig"}, "blue"},
	}
	for _, d := range docs {
		doc, _ := NewDocument()
		for _, term := range d.terms {
			if err := doc.AddTerm(term, 1); err != nil {
				t.Fatal(err)
			}
		}
		if err := doc.AddValue(0, d.color); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation == 0 || len(ds.meta.Deltas) != 0 {
		t.Fatalf("expected compaction to a base generation, got gen=%d deltas=%v",
			ds.meta.Generation, ds.meta.Deltas)
	}
	db.Close()

	rdb, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	enq, _ := NewEnquire(rdb)
	defer enq.Close()
	setQueryFor(t, enq, rdb, "apple")
	rset := NewRSet()
	rset.AddDocument(1)
	rset.AddDocument(2)
	es, err := enq.GetESet(10, rset)
	if err != nil {
		t.Fatal(err)
	}
	defer es.Close()
	if es.Len() != 2 {
		t.Fatalf("ESet len = %d, want 2", es.Len())
	}
	if w := es.Terms()[0].Weight; w < 1.7296979102713893 || w > 1.7296979102713895 {
		t.Fatalf("cherry weight = %.17g, want 1.7296979102713894", w)
	}
	if w := es.Terms()[1].Weight; w < 0.45406722112532504 || w > 0.45406722112532506 {
		t.Fatalf("banana weight = %.17g, want 0.45406722112532505", w)
	}
}
