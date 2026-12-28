package glass

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestFailedBranchReadLeavesNoCacheEntry: blockFor must not register a branch
// block in the table's shared branchBlocks cache before the read succeeded.
// The cache lookup does not repeat the revision check, so a failed read (a
// block of a newer revision, i.e. DatabaseModifiedError) would otherwise leave
// the newer block cached for the rest of the snapshot's life, and a later
// lookup would accept it and parse a different block's contents as a branch.
// TestFailedBranchReadLeavesNoCacheEntry：读取成功之前，blockFor 不得把
// 分支块登记到表共享的 branchBlocks 缓存中。缓存查询不会重复修订号检查，
// 所以一次失败的读取（属于更新修订号的块，即 DatabaseModifiedError）
// 会让较新的块在快照的整个生命周期内留在缓存中，之后的一次查询
// 会接受它并把另一个块的内容当作分支来解析。
func TestFailedBranchReadLeavesNoCacheEntry(t *testing.T) {
	dir := t.TempDir()
	block := make([]byte, DefaultBlockSize)
	setRevision(block, 2)
	setLevel(block, 1)
	if err := os.WriteFile(filepath.Join(dir, "postlist.glass"), block, 0o644); err != nil {
		t.Fatal(err)
	}
	root := RootInfo{BlockSize: DefaultBlockSize, Level: 1, Root: 0, Sequential: true}
	tbl, err := OpenTable(dir, Postlist, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer tbl.Close()
	c := tbl.Cursor()
	for attempt := 0; attempt < 3; attempt++ {
		if _, err := c.FindGE([]byte("k")); !errors.Is(err, ErrDatabaseModified) {
			t.Fatalf("attempt %d: FindGE = %v, want ErrDatabaseModified", attempt, err)
		}
		if len(tbl.branchBlocks) != 0 {
			t.Fatalf("attempt %d: a failed branch read left %d cached block(s)", attempt, len(tbl.branchBlocks))
		}
	}
}
