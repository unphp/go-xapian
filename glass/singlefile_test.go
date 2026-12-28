package glass

import (
	"os"
	"path/filepath"
	"testing"
)

// singleTableEntries reads every (key, tag) pair of a table except the
// structural null-key root item.
// singleTableEntries 读取表中所有（key, tag）对，但不包括结构性的空 key 根条目。
func singleTableEntries(t *testing.T, tb *Table) map[string]string {
	t.Helper()
	out := map[string]string{}
	c := tb.Cursor()
	if err := c.Rewind(); err != nil {
		t.Fatal(err)
	}
	for {
		if err := c.Next(); err != nil {
			t.Fatal(err)
		}
		if !c.Valid() {
			break
		}
		key := c.Key()
		if len(key) == 0 {
			continue
		}
		tag, err := c.Tag()
		if err != nil {
			t.Fatal(err)
		}
		out[string(key)] = string(tag)
	}
	return out
}

func compareSingleFileTables(t *testing.T, label string, a, b *Version, openA, openB func(int) (*Table, error)) {
	t.Helper()
	for id := 0; id < NumTables; id++ {
		ta, err := openA(id)
		if err != nil {
			t.Fatalf("%s: open table %d: %v", label, id, err)
		}
		tb, err := openB(id)
		if err != nil {
			t.Fatalf("%s: open table %d: %v", label, id, err)
		}
		ea := singleTableEntries(t, ta)
		eb := singleTableEntries(t, tb)
		ta.Close()
		tb.Close()
		if len(ea) != len(eb) {
			t.Fatalf("%s: table %s has %d entries, want %d", label, TableFiles[id], len(eb), len(ea))
		}
		for k, v := range ea {
			if eb[k] != v {
				t.Fatalf("%s: table %s key %q differs", label, TableFiles[id], k)
			}
		}
	}
	_ = a
	_ = b
}

// TestSingleFileFixture reads the native single-file fixture created by
// xapian-compact --single-file and compares every table with the directory
// fixture it was made from.
// TestSingleFileFixture 读取由 xapian-compact --single-file 生成的原生单文件
// 固定数据，并将每张表与其来源目录固定数据逐项比较。
func TestSingleFileFixture(t *testing.T) {
	fixture := filepath.Join("testdata", "single")
	if !IsSingleFile(fixture) {
		t.Fatal("fixture is not detected as a single-file database")
	}
	if IsSingleFile(filepath.Join("testdata", "small")) {
		t.Fatal("a directory must not be detected as a single-file database")
	}
	sf, err := OpenSingleFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	v := sf.Version()
	if v.DocCount != 6 || v.Revision != 1 {
		t.Fatalf("version = %+v", v)
	}
	// The spelling table is empty in this fixture and therefore a fake root
	// with no blocks and no freelist.
	// 此固定数据中拼写表为空，因此是一个没有块也没有 freelist 的伪根。
	if !v.Roots[Spelling].FakeRoot || len(v.Roots[Spelling].FreeList) != 0 {
		t.Fatalf("spelling root = %+v", v.Roots[Spelling])
	}
	// Tables occupy blocks 1..5 of the (#blocks * 2048) byte file.
	// 各表占用该（#blocks * 2048）字节文件的第 1..5 块。
	dir := filepath.Join("testdata", "small")
	dv, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	compareSingleFileTables(t, "native fixture", dv, v,
		func(id int) (*Table, error) { return OpenTable(dir, id, dv.Roots[id], dv.Revision) },
		func(id int) (*Table, error) { return sf.Table(id) })
	// Check a posting list through the single-file handle.
	// 通过单文件句柄检查一个倒排表。
	tb, err := sf.Table(Postlist)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := ReadPostingList(tb, "xapian")
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Entries) != 5 {
		t.Fatalf("xapian posting list = %v", pl.Entries)
	}
	tb.Close()
	if err := sf.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestCompactSingleFile compacts a directory database into a single file,
// then compacts that back into a directory and into another single file, and
// compares all table contents with the original.
// TestCompactSingleFile 将目录数据库压缩成单个文件，再将其压缩回目录，
// 并压缩成另一个单文件，然后把所有表的内容与原始数据库比较。
func TestCompactSingleFile(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	buildSample(t, src)
	sv, err := ReadVersionFile(src)
	if err != nil {
		t.Fatal(err)
	}
	single := filepath.Join(root, "db.single")
	if err := Compact(src, single, CompactOptions{SingleFile: true}); err != nil {
		t.Fatal(err)
	}
	if !IsSingleFile(single) {
		t.Fatal("compact output not detected as a single-file database")
	}
	sf, err := OpenSingleFile(single)
	if err != nil {
		t.Fatal(err)
	}
	v := sf.Version()
	if v.Revision != 1 || v.DocCount != sv.DocCount || v.TotalLen != sv.TotalLen ||
		v.LastDocID != sv.LastDocID || v.UUID == sv.UUID ||
		v.WdfUB != sv.WdfUB || v.SpellUB != sv.SpellUB {
		t.Fatalf("single-file version = %+v", v)
	}
	if v.Roots[Postlist].BlockSize != sv.Roots[Postlist].BlockSize {
		t.Fatalf("block size changed: %d vs %d", v.Roots[Postlist].BlockSize, sv.Roots[Postlist].BlockSize)
	}
	compareSingleFileTables(t, "dir->single", sv, v,
		func(id int) (*Table, error) { return OpenTable(src, id, sv.Roots[id], sv.Revision) },
		func(id int) (*Table, error) { return sf.Table(id) })
	sf.Close()

	// Single-file source to a directory destination.
	// 从单文件源到目录目标。
	back := filepath.Join(root, "back")
	if err := Compact(single, back, CompactOptions{}); err != nil {
		t.Fatal(err)
	}
	bv, err := ReadVersionFile(back)
	if err != nil {
		t.Fatal(err)
	}
	compareSingleFileTables(t, "single->dir", sv, bv,
		func(id int) (*Table, error) { return OpenTable(src, id, sv.Roots[id], sv.Revision) },
		func(id int) (*Table, error) { return OpenTable(back, id, bv.Roots[id], bv.Revision) })

	// Single-file source to another single file, with full compaction and a
	// different block size.
	// 从单文件源到另一个单文件，使用完全压缩和不同的块大小。
	single2 := filepath.Join(root, "db2.single")
	if err := Compact(single, single2, CompactOptions{SingleFile: true, Level: CompactionFull, BlockSize: 4096}); err != nil {
		t.Fatal(err)
	}
	sf2, err := OpenSingleFile(single2)
	if err != nil {
		t.Fatal(err)
	}
	v2 := sf2.Version()
	if v2.Roots[Postlist].BlockSize != 4096 {
		t.Fatalf("block size = %d", v2.Roots[Postlist].BlockSize)
	}
	compareSingleFileTables(t, "single->single", sv, v2,
		func(id int) (*Table, error) { return OpenTable(src, id, sv.Roots[id], sv.Revision) },
		func(id int) (*Table, error) { return sf2.Table(id) })
	sf2.Close()

	if st, err := os.Stat(single); err != nil || st.Size() < 2048 {
		t.Fatalf("single-file database too small: %v", err)
	}
}

// TestCompactSingleFileEmptyTables checks that an empty table stays a fake
// root when written into a single file, matching xapian-compact.
// TestCompactSingleFileEmptyTables 检查空表写入单文件后仍保持为伪根，
// 与 xapian-compact 一致。
func TestCompactSingleFileEmptyTables(t *testing.T) {
	root := t.TempDir()
	// The native fixture has no spelling table: compact it (single-file input)
	// and verify the empty table remains empty in the output.
	// 该原生固定数据没有拼写表：对其进行压缩（单文件输入），并验证空表在输出中仍为空。
	out := filepath.Join(root, "out.single")
	if err := Compact(filepath.Join("testdata", "single"), out, CompactOptions{SingleFile: true}); err != nil {
		t.Fatal(err)
	}
	sf, err := OpenSingleFile(out)
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	v := sf.Version()
	if !v.Roots[Spelling].FakeRoot || len(v.Roots[Spelling].FreeList) != 0 {
		t.Fatalf("empty spelling table = %+v", v.Roots[Spelling])
	}
	// A single-file database cannot be compacted onto itself.
	// 单文件数据库不能压缩到自身之上。
	if err := Compact(out, out, CompactOptions{SingleFile: true}); err == nil {
		t.Fatal("compacting onto itself should fail")
	}
}
