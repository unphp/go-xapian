package xapian

import (
	"math/rand"
	"testing"
)

// TestAndIteratorPathExact compares AND queries evaluated through lazy
// posting iterators (glass: block-level SkipTo) with the materialised-list
// evaluator on random term combinations.
// TestAndIteratorPathExact 在随机词项组合上，比较通过惰性倒排迭代器
// （glass：块级 SkipTo）求值的 AND 查询与物化列表求值器的结果。
func TestAndIteratorPathExact(t *testing.T) {
	lazyAndIterators = true
	defer func() { lazyAndIterators = false }()
	for _, backend := range []string{"glass", "own"} {
		var db *Database
		var err error
		if backend == "glass" {
			db, err = OpenWritableGlass(t.TempDir() + "/and.glass")
		} else {
			db, err = OpenWritable(t.TempDir() + "/and.db")
		}
		if err != nil {
			t.Fatal(err)
		}
		rnd := rand.New(rand.NewSource(7))
		terms := []string{"common", "medium", "rare", "sparse", "unique"}
		for i := 1; i <= 2500; i++ {
			doc, _ := NewDocument()
			var have []string
			for j, term := range terms {
				// frequencies 90%, 40%, 10%, 2%, 0.5%
				// 频率 90%、40%、10%、2%、0.5%
				if rnd.Intn(100) < []int{90, 40, 10, 2, 1}[j] {
					doc.AddTerm(term, 1)
					have = append(have, term)
				}
			}
			if len(have) == 0 {
				doc.AddTerm("common", 1)
			}
			if _, err := db.AddDocument(doc); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
		qp, _ := NewQueryParser()
		for iter := 0; iter < 150; iter++ {
			k := 2 + rnd.Intn(3)
			var picked []string
			for _, j := range rnd.Perm(len(terms))[:k] {
				picked = append(picked, terms[j])
			}
			q, err := qp.Parse(joinAnd(picked), FlagBoolean)
			if err != nil {
				t.Fatal(err)
			}
			// Exact: force the materialised path by hiding the iterator capability.
			// 精确路径：通过隐藏迭代器能力强制走物化路径。
			exact := evaluateWith(t, db, q, func(st storage) storage { return noIterators{st} })
			fast := evaluateWith(t, db, q, func(st storage) storage { return st })
			// Both paths must have run: the materialised one has no iterator
			// capability, the fast one uses it when the storage provides it.
			// 两条路径都必须跑过：物化路径没有迭代器能力，快速路径在存储提供它时使用它。
			if len(exact) != len(fast) {
				t.Fatalf("%s %v: %d vs %d hits", backend, picked, len(exact), len(fast))
			}
			for i := range exact {
				if exact[i] != fast[i] {
					t.Fatalf("%s %v: hit %d = %+v, want %+v", backend, picked, i, fast[i], exact[i])
				}
			}
		}
		db.Close()
	}
}

func joinAnd(terms []string) string {
	s := ""
	for i, t := range terms {
		if i > 0 {
			s += " AND "
		}
		s += t
	}
	return s
}

// noIterators hides the postingsIteratorProvider capability.
// noIterators 隐藏 postingsIteratorProvider 能力。
type noIterators struct{ storage }

func evaluateWith(t *testing.T, db *Database, q *Query, wrap func(storage) storage) []Result {
	e := &Enquire{db: &Database{st: wrap(db.st)}}
	e.SetQuery(q)
	ms, err := e.GetMSet(0, 3000)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]Result, 0, ms.Len())
	for i := 0; i < ms.Len(); i++ {
		it, _ := ms.Item(i)
		out = append(out, it)
	}
	return out
}
