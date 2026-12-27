// Copyright (C) 2015,2016,2017,2019 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/heap.h (Heap::sift_down_, make, pop,
// replace) specialised to BoolOrPostList's PostListAndDocID array ordered by
// std::greater on did, so the comparisons are direct field compares as the
// inlined C++ ones are.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

// With std::greater<PostListAndDocID> as the comparator, comp(a, b) is
// a.did > b.did; a heap under that comparator keeps the smallest did at the
// front, which is what BoolOrPostList advances.
//
// heapSiftDownDid is Heap::sift_down_(first, comp, len, start).
func heapSiftDownDid(plist []postListAndDocID, length, start int) {
	child := start
	if length < 2 || (length-2)/2 < child {
		return
	}
	child = 2*child + 1
	// The right child when it is the greater (the smaller did).
	if child+1 < length && plist[child].did > plist[child+1].did {
		child++
	}
	// In heap order: the child is the lesser (the larger did).
	if plist[child].did > plist[start].did {
		return
	}
	top := plist[start]
	for {
		// The greater child moves into the hole; the hole moves down.
		plist[start] = plist[child]
		start = child
		if (length-2)/2 < child {
			break
		}
		child = 2*child + 1
		if child+1 < length && plist[child].did > plist[child+1].did {
			child++
		}
		// do { ... } while (!comp(*child_i, top)): continue while the
		// child is not the lesser, i.e. while child.did <= top.did.
		if plist[child].did > top.did {
			break
		}
	}
	plist[start] = top
}

// heapMakeDid is Heap::make.
func heapMakeDid(plist []postListAndDocID) {
	n := len(plist)
	for start := (n - 2) / 2; start >= 0; start-- {
		heapSiftDownDid(plist, n, start)
	}
}

// heapPopDid is Heap::pop (pop_heap): the front moves to the end and the
// former last element is sifted down over the rest.
func heapPopDid(plist []postListAndDocID) {
	n := len(plist)
	if n > 1 {
		plist[0], plist[n-1] = plist[n-1], plist[0]
		heapSiftDownDid(plist, n-1, 0)
	}
}

// heapReplaceDid is Heap::replace: the front was replaced; sift it down over
// the whole array.
func heapReplaceDid(plist []postListAndDocID) {
	heapSiftDownDid(plist, len(plist), 0)
}
