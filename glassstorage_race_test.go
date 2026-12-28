package xapian

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestGlassReadOnlyReopenDuringReads: a writer keeps committing to a glass
// database while a read-only handle is queried from several goroutines and
// reopened from another (run with -race).
//
// TestGlassReadOnlyReopenDuringReads：写者持续向一个 glass 数据库提交，
// 同时多个 goroutine 查询一个只读句柄，并由另一个 goroutine 重新打开它
// （用 -race 运行）。
func TestGlassReadOnlyReopenDuringReads(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "live.glass")
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.AddDocument(simpleDoc(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				ro.DocCount()
				ro.TermFrequency("common")
				ro.AllTerms()
				ro.PositionList(1, "common")
				ro.UUID()
				if _, err := ro.GetDocument(1); err != nil {
					// A writer may have recycled one of our snapshot's
					// blocks: that is DatabaseModifiedError by contract and
					// the caller reopens and retries (libxapian behaves the
					// same).  Anything else is a bug.
					//
					// 写者可能已经回收了我们快照中的某个块：按约定这属于
					// DatabaseModifiedError，调用方会重新打开并重试
					// （libxapian 的行为相同）。其他任何错误都是缺陷。
					if !IsTypeError(err, "DatabaseModifiedError") {
						t.Error(err)
						return
					}
					// The writer may still be mid-commit (version file
					// not yet replaced): retry like a real reader would.
					//
					// 写者可能仍处于提交过程中（版本文件尚未替换）：
					// 像真实读者那样重试。
					var err error
					for try := 0; try < 200; try++ {
						if _, err = ro.Reopen(); err != nil {
							break
						}
						if _, err = ro.GetDocument(1); err == nil || !IsTypeError(err, "DatabaseModifiedError") {
							break
						}
						time.Sleep(time.Millisecond)
					}
					if err != nil {
						t.Errorf("GetDocument after reopen: %v", err)
						return
					}
					continue
				}
				ro.Reopen()
			}
		}()
	}
	for i := 2; i <= 15; i++ {
		if _, err := w.AddDocument(simpleDoc(t, i)); err != nil {
			t.Fatal(err)
		}
		if err := w.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	w.Close()
	if _, err := ro.Reopen(); err != nil {
		t.Fatal(err)
	}
	if n, _ := ro.DocCount(); n != 15 {
		t.Fatalf("doccount after reopen = %d, want 15", n)
	}
}
