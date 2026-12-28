package glass

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// TestBTreeInvariantsUnderDebugChecks runs a write-heavy workload with the
// exhaustive block invariant scan enabled on every block the writer touches:
// directory bounds and every item's extent must hold after each add, delete,
// split, compaction and root collapse.
// TestBTreeInvariantsUnderDebugChecks 运行写密集型负载，并对写入器接触的每个块
// 启用穷举式块不变量扫描：
// 在每次添加、删除、拆分、合并和根折叠之后，目录边界以及每个条目的
// 范围都必须成立。
func TestBTreeInvariantsUnderDebugChecks(t *testing.T) {
	SetDebugChecks(true)
	defer SetDebugChecks(false)
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("x", 40)
	for i := 1; i <= 600; i++ {
		terms := []TermPosting{
			{Term: "common", Wdf: 1, Pos: []uint32{1}},
			{Term: fmt.Sprintf("t%d", i%37), Wdf: 2, Pos: []uint32{1, 2}},
		}
		if _, err := db.AddDocument(DocRecord{Data: fmt.Sprintf("doc %d %s", i, pad), Values: map[uint32]string{0: fmt.Sprintf("v%03d-%s", i, pad)}}, terms); err != nil {
			t.Fatal(err)
		}
		if i%97 == 0 {
			if err := db.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Delete a swathe so leaves underflow, merge and the root collapses.
	// 删除一大片文档，使叶子节点下溢、合并，并让根节点折叠。
	for d := 1; d <= 450; d += 2 {
		if err := db.DeleteDocument(uint32(d)); err != nil {
			t.Fatal(err)
		}
		if d%50 == 1 {
			if err := db.Commit(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadVersionFile(dir); err != nil || v.DocCount != 375 {
		t.Fatalf("version = %+v %v", v, err)
	}
	db.Close()
}
