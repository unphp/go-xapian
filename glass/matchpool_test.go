package glass

import "testing"

// TestEndMatchSkipsRecycledRegistrations: a list that reached its end during
// the match gave its cursor back to the pool and may itself have been
// recycled; by EndMatch another match (on another goroutine) may hold both.
// EndMatch must leave those alone.
func TestEndMatchSkipsRecycledRegistrations(t *testing.T) {
	tbl, _, _ := buildPostlistTestDB(t)
	tbl.BeginMatch()
	// The list that ends first is released as soon as it is at end.
	short := OpenPostList(tbl, nil, "single") // ends after one entry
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
	c := newCursor(tbl)
	if _, err := c.FindGE([]byte{0}); err != nil && len(c.stack) == 0 {
		t.Fatal(err)
	}
	if len(c.stack) == 0 {
		t.Fatal("the recycled cursor was not positioned")
	}
	// The list object itself is recycled by Release() (EndMatch of its own
	// match, or an earlier one): a later list may then be the same object.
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
