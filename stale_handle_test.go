package xapian

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// TestStaleHandleMatchingReportsModifiedError: a read-only handle at an old
// snapshot whose postlist blocks have been reclaimed by newer revisions must
// report DatabaseModifiedError from Enquire.GetMSet (as libxapian throws), not
// silently use zero term frequencies or a corrupt-data error, and must keep
// reporting it on repeated calls (a failed read must not leave a newer block
// in the table's branch cache).
// TestStaleHandleMatchingReportsModifiedError：位于旧快照、其倒排表块已被更新
// 修订号回收的只读句柄，必须从 Enquire.GetMSet 报告 DatabaseModifiedError
// （如同 libxapian 抛出的那样），而不是静默使用零词频或给出损坏数据错误，并且
// 在重复调用时持续报告该错误（失败的读取不得把更新的块留在表的分支缓存中）。
func TestStaleHandleMatchingReportsModifiedError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db.glass")
	writeDoc := func(i int, round int, val string) {
		db, err := OpenWritableGlass(dir)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := NewDocument()
		if err != nil {
			t.Fatal(err)
		}
		if err := doc.SetData(fmt.Sprintf("doc %d round %d", i, round)); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddTerm(fmt.Sprintf("id_%d", i), 1); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddTerm("common", 1); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddTerm("alpha", 1); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddValue(1, strings.Repeat(val, 30)); err != nil {
			t.Fatal(err)
		}
		if round == 0 {
			_, err = db.AddDocument(doc)
		} else {
			err = db.ReplaceDocument(uint(i), doc)
		}
		if err == nil {
			err = db.Commit()
		}
		doc.Close()
		db.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 200; i++ {
		writeDoc(i, 0, "v")
	}
	var ros []*Database
	for i := 0; i < 4; i++ {
		ro, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		ros = append(ros, ro)
	}
	for i := 1; i <= 200; i++ {
		writeDoc(i, 1, "w")
	}
	mod, other, ok := 0, 0, 0
	for _, ro := range ros {
		for attempt := 0; attempt < 3; attempt++ {
			qp, err := NewQueryParser()
			if err != nil {
				t.Fatal(err)
			}
			if err := qp.SetDatabase(ro); err != nil {
				t.Fatal(err)
			}
			q, err := qp.Parse("common OR alpha")
			if err != nil {
				t.Fatal(err)
			}
			enq, err := NewEnquire(ro)
			if err != nil {
				t.Fatal(err)
			}
			if err := enq.SetQuery(q); err != nil {
				t.Fatal(err)
			}
			_, err = enq.GetMSet(0, 5)
			if err == nil {
				ok++
			} else if IsTypeError(err, "DatabaseModifiedError") {
				mod++
			} else {
				other++
				t.Logf("attempt %d: other err: %v", attempt, err)
			}
			enq.Close()
			q.Close()
			qp.Close()
		}
	}
	for _, ro := range ros {
		ro.Close()
	}
	t.Logf("stale GetMSet: ok=%d modified=%d other=%d", ok, mod, other)
	if ok != 0 || other != 0 {
		t.Fatalf("stale handles: ok=%d modified=%d other=%d, want only DatabaseModifiedError", ok, mod, other)
	}
}
