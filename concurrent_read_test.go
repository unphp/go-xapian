package xapian

import (
	"fmt"
	"sync"
	"testing"
)

// TestConcurrentReadsMatches: every request opens its own handle (the PPOS
// service's pattern) and matches on it while other goroutines do the same.
// The posting lists, cursors and block buffers come from process-wide free
// lists, so a list or cursor recycled by one match may be handed to another
// goroutine before the first match's EndMatch runs: EndMatch must then leave
// it alone (the registrations carry the object's generation).
// TestConcurrentReadsMatches：每个请求都打开自己的句柄（PPOS 服务的模式），
// 并在多个 goroutine 同时这样做时各自执行匹配。倒排表、游标和块缓冲来自
// 进程级的空闲列表，因此一次匹配回收的列表或游标可能在后者的 EndMatch
// 运行前被交给另一个 goroutine：此时 EndMatch 必须不去碰它（注册项带有
// 对象的代数标记）。
func TestConcurrentReadsMatches(t *testing.T) {
	_, path := seedDB(t)
	const goroutines = 8
	var wg sync.WaitGroup
	errs := make(chan error, goroutines*4)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				db, err := Open(path)
				if err != nil {
					errs <- err
					return
				}
				qp, err := NewQueryParser()
				if err != nil {
					errs <- err
					db.Close()
					return
				}
				q, err := qp.Parse(fmt.Sprintf("fo* OR golang OR zzz%d", i%3), FlagWildcard)
				qp.Close()
				if err != nil {
					errs <- err
					db.Close()
					return
				}
				enq, err := NewEnquire(db)
				if err != nil {
					errs <- err
					q.Close()
					db.Close()
					return
				}
				if err := enq.SetQuery(q); err != nil {
					errs <- err
				} else if _, err := enq.GetMSet(0, 5); err != nil {
					errs <- err
				}
				enq.Close()
				q.Close()
				db.Close()
			}
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent match: %v", err)
	}
}
