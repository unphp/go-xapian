package glass

import "testing"

// TestEndMatchSkipsRecycledRegistrations: a list that reached its end during
// the match gave its cursor back to the pool and may itself have been
// recycled; by EndMatch another match (on another goroutine) may hold both.
// EndMatch must leave those alone.
// TestEndMatchSkipsRecycledRegistrations：在匹配期间到达末尾的列表已将
// 游标归还池中，且自身可能已被回收；到 EndMatch 时，另一个（运行在其他
// goroutine 上的）匹配可能同时持有二者。EndMatch 必须不去碰它们。
func TestEndMatchSkipsRecycledRegistrations(t *testing.T) {
	tbl, _, _ := buildPostlistTestDB(t)
	tbl.BeginMatch()
	// The list that ends first is released as soon as it is at end.
	// 最先到达末尾的列表一到达末尾就会被释放。
	short := OpenPostList(tbl, nil, "single") // ends after one entry （中文：只有一个条目后即到达末尾）
	long := OpenPostList(tbl, nil, "common")
	for !short.AtEnd() {
		if err := short.Next(0); err != nil {
			t.Fatal(err)
		}
	}
	if short.cursor != nil {
		t.Fatalf("the ended list still holds its cursor: owned=%v atEnd=%v err=%v", short.owned, short.AtEnd(), short.err)
	}
	// Another goroutine's match now takes the recycled cursor and list.
	// 现在另一个 goroutine 的匹配拿走了被回收的游标和列表。
	c := newCursor(tbl)
	if _, err := c.FindGE([]byte{0}); err != nil && len(c.stack) == 0 {
		t.Fatal(err)
	}
	if len(c.stack) == 0 {
		t.Fatal("the recycled cursor was not positioned")
	}
	// The list object itself is recycled by Release() (EndMatch of its own
	// match, or an earlier one): a later list may then be the same object.
	// 列表对象本身会由 Release() 回收（来自它自己的匹配结束时的 EndMatch，
	// 或更早的匹配）；此后创建的列表可能就是这个对象。
	short.Release()
	other := newPostList(tbl, nil, "rare", tbl.Cursor(), false)
	tbl.EndMatch()
	if len(c.stack) == 0 || c.bufs == nil {
		t.Fatal("EndMatch released a cursor that had been recycled to another match")
	}
	if other.cursor == nil {
		t.Fatal("EndMatch released a posting list that had been recycled to another match")
	}
	_ = long
	c.release()
	other.Release()
}
