package xapian

import (
	"math/rand"
	"path/filepath"
	"testing"
)

// TestOrPruningIsExact compares the pruned top-K evaluator against the
// unpruned one on random OR/AND queries with random page sizes, including
// many equal-weight ties and boolean (zero weight) terms.
// TestOrPruningIsExact 在随机 OR/AND 查询和随机页大小上比较剪枝后的 top-K
// 求值器与未剪枝求值器，包括大量等权重并列以及布尔（零权重）词项。
func TestOrPruningIsExact(t *testing.T) {
	db, err := OpenWritable(filepath.Join(t.TempDir(), "prune.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rnd := rand.New(rand.NewSource(11))
	vocab := make([]string, 40)
	for i := range vocab {
		vocab[i] = "t" + string(rune('a'+i/26)) + string(rune('a'+i%26))
	}
	// Highly skewed frequencies so maxpart ordering matters.
	// The exact reference is the plain evaluator (pruning is opt-in).
	// 频率高度偏斜，使 maxpart 顺序变得重要。
	// 精确参照是普通求值器（剪枝是选择性启用的）。
	for i := 1; i <= 600; i++ {
		doc, _ := NewDocument()
		n := 1 + rnd.Intn(6)
		for j := 0; j < n; j++ {
			// Exponential-ish preference for the first terms.
			// 对靠前的词项呈近似指数级偏好。
			idx := int(rnd.Float64() * rnd.Float64() * float64(len(vocab)))
			if err := doc.AddTerm(vocab[idx], uint32(1+rnd.Intn(3))); err != nil {
				t.Fatal(err)
			}
		}
		if i%9 == 0 {
			doc.AddBooleanTerm("bool")
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	qp, _ := NewQueryParser()
	terms := append(vocab, "bool")
	for iter := 0; iter < 400; iter++ {
		n := 2 + rnd.Intn(6)
		q := ""
		op := "OR"
		if iter%3 == 0 {
			op = "AND"
		}
		for j := 0; j < n; j++ {
			if j > 0 {
				q += " " + op + " "
			}
			q += terms[rnd.Intn(len(terms))]
		}
		parsed, err := qp.Parse(q, FlagBoolean)
		if err != nil {
			t.Fatal(err)
		}
		first, maxItems := uint(rnd.Intn(5)), uint(1+rnd.Intn(60))
		exact := func() []Result {
			enq, _ := NewEnquire(db)
			enq.SetQuery(parsed)
			ms, err := enq.GetMSet(first, maxItems)
			if err != nil {
				t.Fatal(err)
			}
			out := make([]Result, ms.Len())
			for i := range out {
				out[i], _ = ms.Item(i)
			}
			t.Logf("exact %q first=%d max=%d: len=%d est=%d", q, first, maxItems, ms.Len(), ms.GetMatchesEstimated())
			return out
		}()
		enq, _ := NewEnquire(db)
		enq.SetQuery(parsed)
		enq.SetTopKPruning(true)
		ms, err := enq.GetMSet(first, maxItems)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]Result, ms.Len())
		for i := range got {
			got[i], _ = ms.Item(i)
		}
		if len(got) != len(exact) {
			var info []int
			for _, sub := range parsed.node.sub {
				pl, _ := db.st.Postings(sub.term)
				info = append(info, len(pl))
			}
			t.Fatalf("%q first=%d max=%d: %d hits (est %d), exact %d; node=%s postings=%v", q, first, maxItems, len(got), ms.GetMatchesEstimated(), len(exact), diffDescribe(parsed.node), info)
		}
		for i := range got {
			if got[i].DocID != exact[i].DocID || got[i].Weight != exact[i].Weight {
				t.Fatalf("%q first=%d max=%d hit %d: pruned %+v exact %+v\n pruned top: %v\n exact top:  %v", q, first, maxItems, i, got[i], exact[i], topN(got, 6), topN(exact, 6))
			}
		}
	}
}

func topN(r []Result, n int) []Result {
	if len(r) > n {
		r = r[:n]
	}
	return r
}
