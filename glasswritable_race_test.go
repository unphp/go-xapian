package xapian

import (
	"path/filepath"
	"sync"
	"testing"
)

// TestGlassWritableConcurrentFirstReads: several goroutines query a freshly
// committed writable glass database at once, so they all race to fill the
// handle's caches (postlist cache, term list, doc cache, doc lengths) while
// only holding the read lock.  Run with -race.
// TestGlassWritableConcurrentFirstReads：多个 goroutine 同时查询一个刚
// 提交的可写 glass 数据库，因此它们都只持有读锁争相填充句柄的缓存
// （倒排表缓存、词表、文档缓存、文档长度）。使用 -race 运行。
func TestGlassWritableConcurrentFirstReads(t *testing.T) {
	db, err := OpenWritableGlass(filepath.Join(t.TempDir(), "race.glass"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i := 1; i <= 50; i++ {
		if _, err := db.AddDocument(simpleDoc(t, i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Invalidate nothing: this is the first use of the caches.
	// 不做任何失效：这是这些缓存的第一次使用。
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				if _, err := db.st.Postings("common"); err != nil {
					t.Error(err)
					return
				}
				db.st.TermInfo("common")
				db.st.AllTerms()
				db.st.GetDoc(uint32(1 + g))
				db.st.(docLenProvider).DocLen(1)
				db.TermFrequency("common")
			}
		}(g)
	}
	wg.Wait()
	if n := db.TermFrequency("common"); n != 50 {
		t.Fatalf("termfreq(common) = %d, want 50", n)
	}
	if len(db.AllTerms()) == 0 {
		t.Fatal("AllTerms empty")
	}
}

// TestGlassWritableReadsDuringWrites reads spelling/synonym/position data on
// one goroutine while another commits documents (run with -race).
// TestGlassWritableReadsDuringWrites 在一个 goroutine 读取拼写/同义词/
// 位置数据的同时，让另一个 goroutine 提交文档（使用 -race 运行）。
func TestGlassWritableReadsDuringWrites(t *testing.T) {
	db, err := OpenWritableGlass(filepath.Join(t.TempDir(), "rw.glass"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.AddSynonym("quick", "fast"); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			db.Synonyms("quick")
			db.SynonymKeys()
			db.Spellings()
			db.PositionList(1, "common")
			db.st.(docLenProvider).DocLen(1)
		}
	}()
	for i := 1; i <= 20; i++ {
		if _, err := db.AddDocument(simpleDoc(t, i)); err != nil {
			t.Fatal(err)
		}
		if err := db.AddSpelling("word"); err != nil {
			t.Fatal(err)
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}

func simpleDoc(t *testing.T, i int) *Document {
	t.Helper()
	doc, _ := NewDocument()
	if err := doc.AddTerm("common", 1); err != nil {
		t.Fatal(err)
	}
	if err := doc.AddTerm("term"+string(rune('a'+i%26)), 2); err != nil {
		t.Fatal(err)
	}
	return doc
}
