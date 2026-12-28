package glass

import (
	"math/rand"
	"testing"
)

func collectPositions(t *testing.T, pl PositionList) []uint32 {
	t.Helper()
	var out []uint32
	for pl.Next() {
		out = append(out, pl.GetPosition())
	}
	return out
}

// TestPositionListAgainstDecodePositions walks every entry of the position
// table and checks the iterated positions (and every skip_to target) against
// the whole-list decoder.
// TestPositionListAgainstDecodePositions 遍历位置表的每个条目，并将迭代得到的各位置（以及每个 skip_to 目标）与整表解码器的结果进行核对。
func TestPositionListAgainstDecodePositions(t *testing.T) {
	_, v, dir := buildPostlistTestDB(t)
	pt, err := OpenTable(dir, Position, v.Roots[Position], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer pt.Close()
	cur := pt.Cursor()
	if err := cur.Rewind(); err != nil {
		t.Fatal(err)
	}
	n := 0
	for {
		if err := cur.Next(); err != nil {
			t.Fatal(err)
		}
		if !cur.Valid() {
			break
		}
		if len(cur.Key()) == 0 {
			continue // the null-key entry at the start of the root（中文：根节点开头的空键条目）
		}
		r := NewReader(cur.Key())
		term := r.StringPreservingSort()
		did := uint32(r.UintPreservingSort())
		tag, err := cur.Tag()
		if err != nil {
			t.Fatal(err)
		}
		want, err := DecodePositions(tag)
		if err != nil {
			t.Fatal(err)
		}
		pl, err := OpenPositionList(pt, did, term)
		if err != nil || pl == nil {
			t.Fatalf("open_position_list(%d, %q) = %v, %v", did, term, pl, err)
		}
		if got := collectPositions(t, pl); len(got) != len(want) {
			t.Fatalf("(%d, %q): %v want %v", did, term, got, want)
		} else {
			for i := range got {
				if got[i] != want[i] {
					t.Fatalf("(%d, %q): %v want %v", did, term, got, want)
				}
			}
		}
		if pl.GetApproxSize() != uint32(len(want)) || pl.Back() != want[len(want)-1] {
			t.Fatalf("(%d, %q): approx size %d back %d, want %d %d", did, term, pl.GetApproxSize(), pl.Back(), len(want), want[len(want)-1])
		}
		// skip_to every position, its successor and a few beyond
		// 对每个位置及其后继以及更靠后的若干目标执行 skip_to
		for _, p := range append(append([]uint32{}, want...), want[len(want)-1]+1, want[len(want)-1]+7) {
			pl, err := OpenPositionList(pt, did, term)
			if err != nil {
				t.Fatal(err)
			}
			found := pl.SkipTo(p)
			wantFound := false
			var wantPos uint32
			for _, w := range want {
				if w >= p {
					wantFound, wantPos = true, w
					break
				}
			}
			if found != wantFound || (found && pl.GetPosition() != wantPos) {
				t.Fatalf("(%d, %q): skip_to(%d) = %v,%d want %v,%d", did, term, p, found, pl.GetPosition(), wantFound, wantPos)
			}
			// the remainder after skip_to must be the tail of the list
			// skip_to 之后剩余的部分必须是列表的尾部
			var rest []uint32
			if found {
				rest = append(rest, pl.GetPosition())
				rest = append(rest, collectPositions(t, pl)...)
			}
			tail := []uint32{}
			for _, w := range want {
				if w >= p {
					tail = append(tail, w)
				}
			}
			if len(rest) != len(tail) {
				t.Fatalf("(%d, %q): after skip_to(%d) rest %v want %v", did, term, p, rest, tail)
			}
		}
		// the reusable list reads the same data
		// 可复用的列表读出相同的数据
		re := NewRePositionList(pt)
		if err := re.ReadData(did, term); err != nil {
			t.Fatal(err)
		}
		if got := collectPositions(t, &re.basePositionList); len(got) != len(want) {
			t.Fatalf("RePositionList (%d, %q): %v want %v", did, term, got, want)
		}
		if c, err := PositionListCountFor(pt, did, term); err != nil || c != uint32(len(want)) {
			t.Fatalf("positionlist_count(%d, %q) = %d, %v want %d", did, term, c, err, len(want))
		}
		n++
	}
	if n == 0 {
		t.Fatal("no position lists found")
	}
}

// TestPositionListRandomLists round-trips random sorted position lists of
// many shapes through the encoder and both decoders.
// TestPositionListRandomLists 将许多形态的随机有序位置列表经编码器和两个解码器做往返验证。
func TestPositionListRandomLists(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for round := 0; round < 2000; round++ {
		n := 1 + rng.Intn(40)
		pos := make([]uint32, n)
		last := uint32(0)
		for i := range pos {
			last += 1 + uint32(rng.Intn(1+rng.Intn(50)))
			pos[i] = last
		}
		tag := EncodePositions(pos)
		want, err := DecodePositions(tag)
		if err != nil {
			t.Fatal(err)
		}
		pl, err := NewOwnedPositionList(tag)
		if err != nil {
			t.Fatal(err)
		}
		got := collectPositions(t, &pl.basePositionList)
		if len(got) != len(want) {
			t.Fatalf("round %d: %v want %v", round, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("round %d: %v want %v", round, got, want)
			}
		}
		if c, err := PositionListCount(tag); err != nil || int(c) != len(want) {
			t.Fatalf("round %d: count %d,%v want %d", round, c, err, len(want))
		}
		if n > 1 {
			target := pos[rng.Intn(n)] + uint32(rng.Intn(2))
			pl, _ = NewOwnedPositionList(tag)
			ok := pl.SkipTo(target)
			wantOk := false
			for _, p := range pos {
				if p >= target {
					wantOk = true
					if !ok || pl.GetPosition() != p {
						t.Fatalf("round %d: skip_to(%d) = %v,%d want %d", round, target, ok, pl.GetPosition(), p)
					}
					break
				}
			}
			if ok != wantOk {
				t.Fatalf("round %d: skip_to(%d) = %v want %v", round, target, ok, wantOk)
			}
		}
	}
}
