package glass

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCompact tests compaction against a database with a long history: the
// output is a valid revision-1 database with the same contents, no free
// blocks and no changeset files.
// TestCompact 对一个历史较长的数据库测试压缩：输出是有效的修订号 1
// 数据库，内容相同，没有空闲块，也没有变更集文件。
func TestCompact(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "src")
	db, _ := OpenWritable(src, Options{Create: true, MaxChangesets: 50})
	// Many revisions, each replacing documents so blocks are superseded.
	// 许多修订号，每个修订号都替换文档，从而让块被取代。
	for rev := 0; rev < 6; rev++ {
		for i := 0; i < 5; i++ {
			AddDoc(db, "doc", "common", "rev"+string(rune('0'+rev)), "doc"+string(rune('0'+i)))
		}
		db.DeleteDocument(uint32(rev + 1))
		db.AddSpelling("word"+string(rune('0'+rev)), 2)
		db.Commit()
	}
	db.AddSynonym("quick", "fast")
	db.SetMetadata("k", "v")
	db.Commit()
	db.Close()
	before, _ := ReadVersionFile(src)
	if before.Revision != 7 {
		t.Fatalf("source revision = %d, want 7", before.Revision)
	}
	srcSize := dirSize(src)

	for _, level := range []CompactionLevel{CompactionStandard, CompactionFull, CompactionFuller} {
		dst := filepath.Join(root, "dst"+string(rune('0'+level)))
		if err := Compact(src, dst, CompactOptions{Level: level}); err != nil {
			t.Fatalf("level %d: %v", level, err)
		}
		after, err := ReadVersionFile(dst)
		if err != nil {
			t.Fatalf("level %d: %v", level, err)
		}
		if after.Revision != 1 || after.DocCount != before.DocCount || after.TotalLen != before.TotalLen ||
			after.LastDocID != before.LastDocID || after.UUID == before.UUID {
			t.Fatalf("level %d: output version = %+v", level, after)
		}
		// No free blocks: every table's freelist is empty.
		// 没有空闲块：每个表的 freelist 都为空。
		for id := range after.Roots {
			fl, _ := UnpackFreeList(after.Roots[id].FreeList)
			if !fl.fl.equal(fl.flEnd) {
				t.Fatalf("level %d: table %s still has free blocks: %+v", level, TableFiles[id], fl)
			}
		}
		// Same contents.
		// 内容相同。
		assertSameContents(t, src, before, dst, after)
		// No changesets carried over.
		// 没有带入任何变更集。
		if entries, _ := os.ReadDir(dst); len(entries) > 8 {
			t.Fatalf("level %d: unexpected files: %v", level, entries)
		}
		if level == CompactionFull {
			// Compacted output must not be larger than the source.
			// 压缩后的输出不得大于源数据库。
			if size := dirSize(dst); size > srcSize {
				t.Fatalf("compacted database larger than source: %d > %d", size, srcSize)
			}
		}
	}
	// Destination must not exist.
	// 目标位置必须不存在。
	if err := Compact(src, filepath.Join(root, "dst0"), CompactOptions{}); err == nil {
		t.Fatal("compacting onto an existing database should fail")
	}
	// KeepUUID keeps the uuid.
	// KeepUUID 保留 uuid。
	dst := filepath.Join(root, "kept")
	if err := Compact(src, dst, CompactOptions{KeepUUID: true}); err != nil {
		t.Fatal(err)
	}
	if kept, _ := ReadVersionFile(dst); kept.UUID != before.UUID {
		t.Fatal("KeepUUID did not keep the uuid")
	}
}

func dirSize(dir string) int64 {
	var n int64
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && !e.IsDir() {
			n += info.Size()
		}
	}
	return n
}

// assertSameContents compares every table entry of two databases.
// assertSameContents 比较两个数据库的每个表条目。
func assertSameContents(t *testing.T, a string, av *Version, b string, bv *Version) {
	t.Helper()
	for id := 0; id < NumTables; id++ {
		ea := entries(t, mustOpen(t, a, id, av))
		eb := entries(t, mustOpen(t, b, id, bv))
		if len(ea) != len(eb) {
			t.Fatalf("%s: %d entries vs %d", TableFiles[id], len(ea), len(eb))
		}
		for k, v := range ea {
			if string(eb[k]) != string(v) {
				t.Fatalf("%s: key %x differs", TableFiles[id], k)
			}
		}
	}
}

func mustOpen(t *testing.T, dir string, id int, v *Version) *Table {
	t.Helper()
	tb, err := OpenTable(dir, id, v.Roots[id], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tb.Close() })
	return tb
}
