package glass

import (
	"path/filepath"
	"sort"
	"testing"
)

// buildValuesTestDB writes 2500 documents with values in three slots (long
// values so slot 1 spans many chunks), with gaps.
// buildValuesTestDB 写入 2500 个文档，其中三个槽位带有 value
// （value 较长，使槽位 1 跨越多个块），并留有间隔。
func buildValuesTestDB(t *testing.T) (*Table, *Table, map[uint32]map[uint32]string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "values.glass")
	db, err := OpenWritable(dir, Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	want := map[uint32]map[uint32]string{}
	for i := 1; i <= 2500; i++ {
		rec := docRecord{Data: "d", Values: map[uint32]string{}}
		if i%2 == 0 {
			rec.Values[1] = "v" + string(make([]byte, i%40)) + itoaVal(i%1000)
		}
		if i%7 == 0 {
			rec.Values[5] = itoaVal(i * 3)
		}
		if i%1000 == 0 {
			rec.Values[9] = "x"
		}
		want[uint32(i)] = rec.Values
		if _, err := db.AddDocument(rec, []termPosting{{Term: "t", Wdf: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	for id := uint32(14); id <= 2500; id += 28 {
		db.DeleteDocument(id)
		delete(want, id)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	tl, err := OpenTable(dir, Termlist, v.Roots[Termlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pl.Close(); tl.Close() })
	return pl, tl, want
}

func itoaVal(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// TestValueManagerGetValueAndAll checks get_value and get_all_values for
// every document, present values and absent ones alike.
// TestValueManagerGetValueAndAll 对每个文档检查 get_value 和 get_all_values，
// 既覆盖存在的 value，也覆盖缺失的 value。
func TestValueManagerGetValueAndAll(t *testing.T) {
	pl, tl, want := buildValuesTestDB(t)
	vm := NewValueManager(pl, tl)
	for did := uint32(1); did <= 2502; did++ {
		for _, slot := range []uint32{0, 1, 5, 9, 3} {
			got, err := vm.GetValue(did, slot)
			if err != nil {
				t.Fatal(err)
			}
			if w := want[did][slot]; got != w {
				t.Fatalf("get_value(%d, %d) = %q, want %q", did, slot, got, w)
			}
		}
		all, err := vm.GetAllValues(did)
		if err != nil {
			t.Fatal(err)
		}
		w := want[did]
		if len(all) != len(w) {
			t.Fatalf("get_all_values(%d) = %v, want %v", did, all, w)
		}
		for slot, v := range w {
			if all[slot] != v {
				t.Fatalf("get_all_values(%d)[%d] = %q, want %q", did, slot, all[slot], v)
			}
		}
	}
	// statistics per slot
	// 每个槽位的统计信息
	for _, slot := range []uint32{1, 5, 9, 3} {
		var freq uint32
		bounds := []string{}
		for _, vals := range want {
			if v, ok := vals[slot]; ok {
				freq++
				bounds = append(bounds, v)
			}
		}
		got, err := vm.GetValueFreq(slot)
		if err != nil || got != freq {
			t.Fatalf("freq(%d) = %d, %v want %d", slot, got, err, freq)
		}
		if freq > 0 {
			sort.Strings(bounds)
			lo, _ := vm.GetValueLowerBound(slot)
			hi, _ := vm.GetValueUpperBound(slot)
			if lo != bounds[0] || hi != bounds[len(bounds)-1] {
				t.Fatalf("bounds(%d) = %q..%q want %q..%q", slot, lo, hi, bounds[0], bounds[len(bounds)-1])
			}
		}
	}
}

// TestValueListStream walks each slot's value stream and compares it with
// the sorted (docid, value) pairs; then every skip_to and check.
// TestValueListStream 遍历每个槽位的值流，并与有序的 (docid, value) 对比较；
// 然后检查每个 skip_to 和 check。
func TestValueListStream(t *testing.T) {
	pl, _, want := buildValuesTestDB(t)
	for _, slot := range []uint32{1, 5, 9, 3} {
		var pairs []struct {
			did uint32
			v   string
		}
		dids := make([]int, 0, len(want))
		for did := range want {
			dids = append(dids, int(did))
		}
		sort.Ints(dids)
		for _, did := range dids {
			if v, ok := want[uint32(did)][slot]; ok {
				pairs = append(pairs, struct {
					did uint32
					v   string
				}{uint32(did), v})
			}
		}
		vl := NewValueList(pl, slot)
		var got []string
		for err := vl.Next(); ; err = vl.Next() {
			if err != nil {
				t.Fatal(err)
			}
			if vl.AtEnd() {
				break
			}
			got = append(got, itoaVal(int(vl.GetDocID()))+"="+vl.GetValue())
		}
		if len(got) != len(pairs) {
			t.Fatalf("slot %d: stream has %d entries, want %d", slot, len(got), len(pairs))
		}
		for i := range pairs {
			if got[i] != itoaVal(int(pairs[i].did))+"="+pairs[i].v {
				t.Fatalf("slot %d: entry %d = %s, want %s", slot, i, got[i], itoaVal(int(pairs[i].did))+"="+pairs[i].v)
			}
		}
		// skip_to every docid (present or not) and check()
		// 对每个 docid（存在与否）测试 skip_to 和 check()
		for target := uint32(1); target <= 2503; target += 1 {
			wantIdx := -1
			for i, p := range pairs {
				if p.did >= target {
					wantIdx = i
					break
				}
			}
			vl := NewValueList(pl, slot)
			if err := vl.SkipTo(target); err != nil {
				t.Fatal(err)
			}
			if wantIdx < 0 {
				if !vl.AtEnd() {
					t.Fatalf("slot %d skip_to(%d): did %d, want end", slot, target, vl.GetDocID())
				}
			} else if vl.AtEnd() || vl.GetDocID() != pairs[wantIdx].did || vl.GetValue() != pairs[wantIdx].v {
				t.Fatalf("slot %d skip_to(%d): at_end=%v did=%d, want did=%d", slot, target, vl.AtEnd(), vl.GetDocID(), pairs[wantIdx].did)
			}
			vl = NewValueList(pl, slot)
			ok, err := vl.Check(target)
			if err != nil {
				t.Fatal(err)
			}
			// check() is a cheap test: false means "not certain" (the key was
			// not found exactly), never "absent" on its own.
			// check() 是一个廉价的测试：false 表示“不确定”（没有精确找到该键），
			// 本身绝不表示“不存在”。
			if ok && wantIdx < 0 {
				t.Fatalf("slot %d check(%d) = true but no document exists", slot, target)
			}
			if ok {
				// a true check leaves the stream positioned on the document
				// check 返回 true 时会把值流定位到该文档上
				if vl.AtEnd() || vl.GetDocID() != pairs[wantIdx].did || vl.GetValue() != pairs[wantIdx].v {
					t.Fatalf("slot %d: after check(%d) = %v/%d, want %d", slot, target, vl.AtEnd(), vl.GetDocID(), pairs[wantIdx].did)
				}
			} else if err := vl.SkipTo(target); err != nil {
				t.Fatal(err)
			} else if (wantIdx >= 0) != !vl.AtEnd() {
				t.Fatalf("slot %d: skip_to after check(%d) at_end=%v", slot, target, vl.AtEnd())
			}
		}
	}
}
