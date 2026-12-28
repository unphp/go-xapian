package matcher

import (
	"math/rand"
	"testing"
)

// TestHeapDidAgainstSort checks Heap::make/pop/replace against sorting.
// TestHeapDidAgainstSort 检查 Heap::make/pop/replace 与排序结果是否一致。
func TestHeapDidAgainstSort(t *testing.T) {
	rnd := rand.New(rand.NewSource(7))
	for trial := 0; trial < 300; trial++ {
		n := 1 + rnd.Intn(40)
		pl := make([]postListAndDocID, n)
		for i := range pl {
			pl[i].did = uint32(rnd.Intn(1000))
		}
		heapMakeDid(pl)
		for len(pl) > 0 {
			// The front is the smallest did.
			// 堆顶是最小的 did。
			min := pl[0].did
			for _, e := range pl {
				if e.did < min {
					min = e.did
				}
			}
			if pl[0].did != min {
				t.Fatalf("trial %d: front %d, want %d", trial, pl[0].did, min)
			}
			heapPopDid(pl)
			pl = pl[:len(pl)-1]
		}
		// replace: assign a new front value and sift.
		// replace：给堆顶赋一个新值并下滤。
		if n > 3 {
			pl = make([]postListAndDocID, n)
			for i := range pl {
				pl[i].did = uint32(rnd.Intn(1000))
			}
			heapMakeDid(pl)
			pl[0].did = 5000
			heapReplaceDid(pl)
			min := pl[0].did
			for _, e := range pl {
				if e.did < min {
					min = e.did
				}
			}
			if pl[0].did != min {
				t.Fatalf("replace: front %d want %d", pl[0].did, min)
			}
		}
	}
}
