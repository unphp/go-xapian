// Copyright (C) 2015,2016,2017,2019 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/heap.h (Heap::sift_down_, make, pop,
// replace) specialised to BoolOrPostList's PostListAndDocID array ordered by
// std::greater on did, so the comparisons are direct field compares as the
// inlined C++ ones are.
// 移植自 xapian-core 2.2.1：common/heap.h（Heap::sift_down_、make、pop、
// replace），特化用于 BoolOrPostList 的 PostListAndDocID 数组，按 did 以
// std::greater 排序，因此比较就是直接的字段比较，正如内联的 C++ 那样。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package matcher

// With std::greater<PostListAndDocID> as the comparator, comp(a, b) is
// a.did > b.did; a heap under that comparator keeps the smallest did at the
// front, which is what BoolOrPostList advances.
// 以 std::greater<PostListAndDocID> 为比较器时，comp(a, b) 为 a.did > b.did；
// 在该比较器下，堆把最小的 did 保持在最前面，这正是 BoolOrPostList 向前推进所需。
//
// heapSiftDownDid is Heap::sift_down_(first, comp, len, start).
// heapSiftDownDid 是 Heap::sift_down_(first, comp, len, start)。
func heapSiftDownDid(plist []postListAndDocID, length, start int) {
	child := start
	if length < 2 || (length-2)/2 < child {
		return
	}
	child = 2*child + 1
	// The right child when it is the greater (the smaller did).
	// 右侧子节点更大（did 更小）时选用它。
	if child+1 < length && plist[child].did > plist[child+1].did {
		child++
	}
	// In heap order: the child is the lesser (the larger did).
	// 按堆序：子节点更小（did 更大）。
	if plist[child].did > plist[start].did {
		return
	}
	top := plist[start]
	for {
		// The greater child moves into the hole; the hole moves down.
		// 更大的子节点移入空位；空位向下移动。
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
		// do { ... } while (!comp(*child_i, top))：只要子节点不是更小者就继续，
		// 即只要 child.did <= top.did。
		if plist[child].did > top.did {
			break
		}
	}
	plist[start] = top
}

// heapMakeDid is Heap::make.
// heapMakeDid 是 Heap::make。
func heapMakeDid(plist []postListAndDocID) {
	n := len(plist)
	for start := (n - 2) / 2; start >= 0; start-- {
		heapSiftDownDid(plist, n, start)
	}
}

// heapPopDid is Heap::pop (pop_heap): the front moves to the end and the
// former last element is sifted down over the rest.
// heapPopDid 是 Heap::pop（pop_heap）：堆顶移到末尾，原最后一个元素在其余部分
// 向下筛选。
func heapPopDid(plist []postListAndDocID) {
	n := len(plist)
	if n > 1 {
		plist[0], plist[n-1] = plist[n-1], plist[0]
		heapSiftDownDid(plist, n-1, 0)
	}
}

// heapReplaceDid is Heap::replace: the front was replaced; sift it down over
// the whole array.
// heapReplaceDid 是 Heap::replace：堆顶已被替换；在整个数组上向下筛选它。
func heapReplaceDid(plist []postListAndDocID) {
	heapSiftDownDid(plist, len(plist), 0)
}
