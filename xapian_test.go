package xapian

import (
	"errors"
	"path/filepath"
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
	db.Close() // re-open read-only like a typical search process would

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
