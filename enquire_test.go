package xapian

import (
	"math"
	"path/filepath"
	"testing"
)

// collapseDB builds documents whose slot-0 value is a group letter; weight
// decreases with docid so ranking order is 1,2,3,...; groups: a a b c a "" "".
// collapseDB 构建 slot-0 值为分组字母的文档；权重
// 随 docid 递减，因此排名顺序为 1,2,3,...；分组：a a b c a "" ""。
func collapseDB(t *testing.T) *Database {
	t.Helper()
	db, err := OpenWritable(filepath.Join(t.TempDir(), "collapse.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for i := 1; i <= 7; i++ {
		doc, _ := NewDocument()
		// Doc 1 has the term 4 times, doc 2 three times, ... so weights descend.
		// 文档 1 中该词项出现 4 次，文档 2 出现 3 次，……使权重递减。
		if err := doc.AddTerm("hit", uint32(8-i)); err != nil {
			t.Fatal(err)
		}
		group := map[int]string{1: "a", 2: "a", 3: "b", 4: "c", 5: "a"}[i]
		if group != "" {
			if err := doc.AddValue(0, group); err != nil {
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
	return db
}

func ids(ms *MSet) []uint {
	out := make([]uint, ms.Len())
	for i := range out {
		it, _ := ms.Item(i)
		out[i] = it.DocID
	}
	return out
}

func TestCollapseKey(t *testing.T) {
	db := collapseDB(t)
	qp, _ := NewQueryParser()
	q, err := qp.Parse("hit", 0)
	if err != nil {
		t.Fatal(err)
	}
	enq, _ := NewEnquire(db)
	enq.SetQuery(q)
	if err := enq.SetCollapseKey(0, 1); err != nil {
		t.Fatal(err)
	}
	ms, err := enq.GetMSet(0, 100)
	if err != nil {
		t.Fatal(err)
	}
	// Best per group; docs without a value are never collapsed.
	// 每组取最优；没有值的文档绝不会被折叠。
	if got := ids(ms); len(got) != 5 || got[0] != 1 || got[1] != 3 || got[2] != 4 || got[3] != 6 || got[4] != 7 {
		t.Fatalf("collapsed ids = %v", got)
	}
	if ms.GetMatchesEstimated() != 5 || ms.GetUncollapsedMatchesEstimated() != 7 {
		t.Fatalf("matches = %d/%d, want 5 collapsed of 7", ms.GetMatchesEstimated(), ms.GetUncollapsedMatchesEstimated())
	}
	it, _ := ms.Item(0)
	if it.CollapseCount != 2 {
		t.Fatalf("doc 1 collapse count = %d, want 2", it.CollapseCount)
	}
	it, _ = ms.Item(1)
	if it.CollapseCount != 0 {
		t.Fatalf("doc 3 collapse count = %d, want 0", it.CollapseCount)
	}
	// collapse_max = 2 keeps two per group.
	// collapse_max = 2 时每组保留两个。
	enq2, _ := NewEnquire(db)
	enq2.SetQuery(q)
	enq2.SetCollapseKey(0, 2)
	ms2, _ := enq2.GetMSet(0, 100)
	if got := ids(ms2); len(got) != 6 || got[0] != 1 || got[1] != 2 || got[2] != 3 || got[3] != 4 {
		t.Fatalf("collapse_max=2 ids = %v", got)
	}
	// Paging applies after collapsing.
	// 分页在折叠之后应用。
	ms3, _ := enq.GetMSet(1, 2)
	if got := ids(ms3); len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("page ids = %v", got)
	}
	// collapse_max 0 disables collapsing.
	// collapse_max 为 0 时禁用折叠。
	enq.SetCollapseKey(0, 0)
	ms4, _ := enq.GetMSet(0, 100)
	if len(ids(ms4)) != 7 {
		t.Fatalf("collapse_max=0 ids = %v", ids(ms4))
	}
}

func TestCutoffs(t *testing.T) {
	db := collapseDB(t)
	qp, _ := NewQueryParser()
	q, _ := qp.Parse("hit", 0)
	enq, _ := NewEnquire(db)
	enq.SetQuery(q)
	all, _ := enq.GetMSet(0, 100)
	top, _ := all.Item(0)
	var want int
	for i := 0; i < all.Len(); i++ {
		it, _ := all.Item(i)
		if math.Abs(it.Weight) < 2.0 {
			break
		}
		want++
	}
	enq.SetCutoff(0, 2.0)
	ms, _ := enq.GetMSet(0, 100)
	if ms.Len() != want {
		t.Fatalf("weight cutoff 2.0 kept %d, want %d", ms.Len(), want)
	}
	// Percent cutoff: keep matches with weight >= 60% of the top.
	// 百分比截断：保留权重 >= 最高权重 60% 的匹配。
	var wantP int
	for i := 0; i < all.Len(); i++ {
		it, _ := all.Item(i)
		if float64(it.Weight) < 0.6*top.Weight-1e-9 {
			break
		}
		wantP++
	}
	enq2, _ := NewEnquire(db)
	enq2.SetQuery(q)
	if err := enq2.SetCutoff(60, 0); err != nil {
		t.Fatal(err)
	}
	ms2, _ := enq2.GetMSet(0, 100)
	if ms2.Len() != wantP {
		t.Fatalf("percent cutoff 60 kept %d, want %d", ms2.Len(), wantP)
	}
	it, _ := ms2.Item(0)
	if it.Percent != 100 {
		t.Fatalf("top percent = %d, want 100", it.Percent)
	}
	for i := 1; i < ms2.Len(); i++ {
		a, _ := ms2.Item(i - 1)
		b, _ := ms2.Item(i)
		if b.Percent > a.Percent || b.Percent < 60 {
			t.Fatalf("percents not descending/below cutoff: %d then %d", a.Percent, b.Percent)
		}
	}
	if err := enq2.SetCutoff(101, 0); err == nil {
		t.Fatal("percent 101 accepted")
	}
	if err := enq2.SetCutoff(0, -1); err == nil {
		t.Fatal("negative weight cutoff accepted")
	}
}

func TestCutoffRejectsSortByValue(t *testing.T) {
	db := collapseDB(t)
	qp, _ := NewQueryParser()
	q, _ := qp.Parse("hit", 0)
	enq, _ := NewEnquire(db)
	enq.SetQuery(q)
	enq.SetSortByValue(0, false)
	enq.SetCutoff(50, 0)
	if _, err := enq.GetMSet(0, 10); !IsTypeError(err, "UnimplementedError") {
		t.Fatalf("percent cutoff + sort by value: err = %v, want UnimplementedError", err)
	}
}
