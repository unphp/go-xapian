package glass

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
)

// newEmptyTable creates a table file for an empty (fake root) table.
// newEmptyTable 为空表（伪根）创建表文件。
func newEmptyTable(t *testing.T, dir string, id int) RootInfo {
	t.Helper()
	root := RootInfo{BlockSize: DefaultBlockSize, FakeRoot: true, Sequential: true,
		CompressMin: CompressMin}
	// The table does not exist yet: the first writeAll creates it.
	// 该表尚不存在：第一次 writeAll 会创建它。
	os.Remove(filepath.Join(dir, TableFiles[id]+".glass"))
	return root
}

// writeAll opens a writer, applies the sets and deletes and commits.
// writeAll 打开写入器，应用设置与删除，然后提交。
func writeAll(t *testing.T, dir string, id int, root RootInfo, rev uint32,
	sets [][2][]byte, dels [][]byte) RootInfo {
	t.Helper()
	w, err := NewWriter(dir, id, root, rev, rev == 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range sets {
		if err := w.Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range dels {
		if err := w.Delete(k); err != nil {
			t.Fatal(err)
		}
	}
	out, _, err := w.Commit(rev + 1)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	return out
}

func readAll(t *testing.T, dir string, id int, root RootInfo, rev uint32) map[string][]byte {
	t.Helper()
	tb, err := OpenTable(dir, id, root, rev)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	out := map[string][]byte{}
	c := tb.Cursor()
	if err := c.Rewind(); err != nil {
		t.Fatal(err)
	}
	for {
		if err := c.Next(); err != nil {
			t.Fatal(err)
		}
		if !c.Valid() {
			return out
		}
		tag, err := c.Tag()
		if err != nil {
			t.Fatal(err)
		}
		out[string(c.Key())] = tag
	}
}

func key(i int) []byte { return []byte(fmt.Sprintf("key%06d", i)) }

func TestWriterBuildsReadableTable(t *testing.T) {
	for _, n := range []int{1, 5, 50, 400, 3000} {
		dir := t.TempDir()
		root := newEmptyTable(t, dir, Postlist)
		var sets [][2][]byte
		want := map[string][]byte{}
		for i := 0; i < n; i++ {
			// A mix of short and long (compressed and multi-component) tags.
			// 短标签和长标签（可压缩的和多组件的）混合。
			var tag []byte
			switch i % 3 {
			case 0:
				tag = []byte("short")
			case 1:
				tag = bytes.Repeat([]byte(fmt.Sprintf("compressible-%d-", i)), 20)
			default:
				tag = bytes.Repeat([]byte{byte(i), 'x'}, 12000+i%7*3000)
			}
			sets = append(sets, [2][]byte{key(i), tag})
			want[string(key(i))] = tag
		}
		rng := rand.New(rand.NewSource(int64(n)))
		rng.Shuffle(len(sets), func(a, b int) { sets[a], sets[b] = sets[b], sets[a] })
		root = writeAll(t, dir, Postlist, root, 0, sets, nil)
		got := readAll(t, dir, Postlist, root, 1)
		if len(got) != n+1 { // + the null key of a non-fake root（中文：+ 非伪根的空键）
			t.Fatalf("n=%d: %d entries, want %d", n, len(got), n+1)
		}
		for k, v := range want {
			if !bytes.Equal(got[k], v) {
				t.Fatalf("n=%d key %s: tag mismatch (%d vs %d bytes)", n, k, len(got[k]), len(v))
			}
		}
		// Second revision: delete half, replace the rest, add more.
		// 第二个修订号：删除一半，替换其余部分，再新增一些。
		var dels [][]byte
		var sets2 [][2][]byte
		for i := 0; i < n; i++ {
			if i%2 == 0 {
				dels = append(dels, key(i))
				delete(want, string(key(i)))
			} else {
				nt := []byte(fmt.Sprintf("replaced-%d", i))
				sets2 = append(sets2, [2][]byte{key(i), nt})
				want[string(key(i))] = nt
			}
		}
		for i := n; i < n+37; i++ {
			sets2 = append(sets2, [2][]byte{key(i), []byte("new")})
			want[string(key(i))] = []byte("new")
		}
		root = writeAll(t, dir, Postlist, root, 1, sets2, dels)
		got = readAll(t, dir, Postlist, root, 2)
		for k, v := range want {
			if !bytes.Equal(got[k], v) {
				t.Fatalf("rev2 n=%d key %s: tag mismatch", n, k)
			}
		}
		if len(got) != len(want)+1 {
			t.Fatalf("rev2 n=%d: %d entries, want %d", n, len(got), len(want)+1)
		}
		if root.NumEntries != uint32(len(want)) {
			t.Fatalf("rev2 n=%d: NumEntries=%d, want %d", n, root.NumEntries, len(want))
		}
	}
}

// TestWriterRevisesExistingTable opens the libxapian fixture for writing and
// checks that revisions on top of it stay readable.
// TestWriterRevisesExistingTable 以写模式打开 libxapian 的测试夹具，
// 并检查在其之上产生的修订号仍可读。
func TestWriterRevisesExistingTable(t *testing.T) {
	src := fixtureDir
	dir := t.TempDir()
	entries, _ := os.ReadDir(src)
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(src, e.Name()))
		os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644)
	}
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	for id := 0; id < NumTables; id++ {
		if v.Roots[id].FakeRoot {
			continue
		}
		before := readAll(t, dir, id, v.Roots[id], v.Revision)
		root := writeAll(t, dir, id, v.Roots[id], v.Revision,
			[][2][]byte{{[]byte("zzz-new-key"), []byte("a new tag that is long enough to be compressed by the table writer")}}, [][]byte{[]byte("xapian")})
		after := readAll(t, dir, id, root, v.Revision+1)
		if _, ok := after["zzz-new-key"]; !ok {
			t.Fatalf("table %d: new key missing", id)
		}
		if _, ok := after["xapian"]; ok {
			t.Fatalf("table %d: deleted key still present", id)
		}
		for k, val := range before {
			if k == "xapian" {
				continue
			}
			if !bytes.Equal(after[k], val) {
				t.Fatalf("table %d: key %x changed", id, k)
			}
		}
	}
}

// TestWriterInsertsBeforeFirstItem locks the leaf-search convention: a key
// smaller than every key of the target leaf must be inserted before its
// first item (find_in_leaf starts at DIR_START - D2).
// TestWriterInsertsBeforeFirstItem 锁定叶子查找约定：
// 比目标叶子中所有键都小的键必须插入到它的第一个项之前
// （find_in_leaf 从 DIR_START - D2 开始）。
func TestWriterInsertsBeforeFirstItem(t *testing.T) {
	dir := t.TempDir()
	root := RootInfo{BlockSize: DefaultBlockSize, FakeRoot: true, Sequential: true, CompressMin: CompressMin}
	// Fill a leaf, then insert keys that sort before its current first key.
	// 填满一个叶子，然后插入排序位置在其当前第一个键之前的键。
	root = writeAll(t, dir, Postlist, root, 0, [][2][]byte{
		{key(500), []byte("a")}, {key(501), []byte("b")}, {key(502), []byte("c")}}, nil)
	root = writeAll(t, dir, Postlist, root, 1, [][2][]byte{
		{key(5), []byte("x")}, {key(50), []byte("y")}, {key(0), []byte("z")}}, nil)
	got := readAll(t, dir, Postlist, root, 2)
	want := []string{"", "key000000", "key000005", "key000050", "key000500", "key000501", "key000502"}
	if len(got) != len(want) {
		t.Fatalf("%d entries, want %d", len(got), len(want))
	}
	// Verify the on-disk order is sorted within each leaf (readAll iterates
	// the tree, so a mis-ordered leaf would yield a non-monotonic sequence).
	// 验证磁盘上的顺序在每个叶子内是有序的（readAll 会遍历整棵树，
	// 因此顺序错误的叶子会产生非单调的序列）。
	tb, err := OpenTable(dir, Postlist, root, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	c := tb.Cursor()
	if err := c.Rewind(); err != nil {
		t.Fatal(err)
	}
	var prev string
	for {
		if err := c.Next(); err != nil {
			t.Fatal(err)
		}
		if !c.Valid() {
			break
		}
		k := string(c.Key())
		if prev != "" && k != "" && k < prev {
			t.Fatalf("leaf order broken: %q after %q", k, prev)
		}
		if k != "" {
			prev = k
		}
	}
}

// TestWriterRandomOperations stress-tests the writer with a pseudo-random
// mix of inserts, replaces and deletes over many revisions, checking after
// every revision that the tree is sorted and complete.
// TestWriterRandomOperations 用伪随机的插入、替换和删除混合操作
// 在多个修订号上对写入器进行压力测试，并在每个修订号之后检查树
// 有序且完整。
func TestWriterRandomOperations(t *testing.T) {
	rng := rand.New(rand.NewSource(42))
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: CompressMin}
	model := map[string][]byte{}
	for rev := 0; rev < 12; rev++ {
		w, err := NewWriter(dir, Postlist, root, uint32(rev), rev == 0)
		if err != nil {
			t.Fatal(err)
		}
		for op := 0; op < 300; op++ {
			k := key(rng.Intn(600))
			switch rng.Intn(3) {
			case 0, 1:
				tag := []byte(fmt.Sprintf("v%d-%d", rev, rng.Intn(1000)))
				if rng.Intn(4) == 0 {
					tag = bytes.Repeat(tag, 2000) // multi-component（中文：多组件）
				}
				if err := w.Set(k, tag); err != nil {
					t.Fatal(err)
				}
				model[string(k)] = tag
			default:
				if err := w.Delete(k); err != nil {
					t.Fatal(err)
				}
				delete(model, string(k))
			}
			if op%97 == 0 {
				w.CheckAll("random ops")
			}
		}
		root, _, err = w.Commit(uint32(rev + 1))
		if err != nil {
			t.Fatal(err)
		}
		w.Close()
		got := readAll(t, dir, Postlist, root, uint32(rev+1))
		if len(got) != len(model)+1 {
			t.Fatalf("rev %d: %d entries, want %d", rev+1, len(got), len(model)+1)
		}
		for k, v := range model {
			if !bytes.Equal(got[k], v) {
				t.Fatalf("rev %d: key %s tag mismatch", rev+1, k)
			}
		}
	}
}

// TestWriterMultipleCommitsOnOneHandle locks a data-loss bug: after a
// Commit on the same Writer, later revisions must build on the blocks just
// written (not on the previous revision's cached blocks).
// TestWriterMultipleCommitsOnOneHandle 锁定一个数据丢失缺陷：
// 在同一个 Writer 上执行 Commit 之后，后续修订号必须基于刚刚写入的块，
// 而不是上一修订号缓存的块。
func TestWriterMultipleCommitsOnOneHandle(t *testing.T) {
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: CompressMin}
	w, err := NewWriter(dir, Docdata, root, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	model := map[string]string{}
	for rev := 0; rev < 6; rev++ {
		for i := 0; i < 5; i++ {
			k := string(rune('a'+rev)) + string(rune('0'+i))
			if err := w.Set([]byte(k), []byte("v")); err != nil {
				t.Fatal(err)
			}
			model[k] = "v"
		}
		if rev > 0 {
			d := string(rune('a'+rev-1)) + "0"
			if err := w.Delete([]byte(d)); err != nil {
				t.Fatal(err)
			}
			delete(model, d)
		}
		if _, _, err := w.Commit(uint32(rev + 1)); err != nil {
			t.Fatal(err)
		}
	}
	final := w.Root()
	w.Close()
	got := readAll(t, dir, Docdata, final, 7)
	for k := range model {
		if _, ok := got[k]; !ok {
			t.Fatalf("key %s lost after multiple commits", k)
		}
	}
	for k := range got {
		if k != "" {
			if _, ok := model[k]; !ok {
				t.Fatalf("stale key %s on disk", k)
			}
		}
	}
}

// TestWriterBranchSplitSeparator locks a branch-split bug: while entering the
// separating key the write cursor must be on the upper half, because the key
// points at that block (libxapian keeps C[j] on the new upper block).  With a
// 2 KB block size 1000 incompressible 400-byte tags build a two-level tree;
// the old code pointed the separator at the lower half when the inserted item
// went there, losing the upper leaves.
// TestWriterBranchSplitSeparator 锁定一个分支分裂缺陷：
// 在录入分隔键时，写游标必须位于上半部分，因为该键指向那个块
// （libxapian 把 C[j] 留在新的上层块中）。
// 在 2 KB 块大小下，1000 个不可压缩的 400 字节标签会构建一棵两层树；
// 旧代码在插入项落入下半部分时把分隔符指向了下半部分，
// 导致上层叶子丢失。
func TestWriterBranchSplitSeparator(t *testing.T) {
	const n = 1000
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: 0}
	w, err := NewWriter(dir, Postlist, root, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	type kv struct{ k, v []byte }
	rng := rand.New(rand.NewSource(42))
	sets := make([]kv, 0, n)
	for i := 0; i < n; i++ {
		tag := make([]byte, 400)
		rng.Read(tag)
		sets = append(sets, kv{[]byte(fmt.Sprintf("k%06d", i)), tag})
	}
	rng.Shuffle(len(sets), func(a, b int) { sets[a], sets[b] = sets[b], sets[a] })
	want := make(map[string][]byte, n)
	for _, s := range sets {
		if err := w.Set(s.k, s.v); err != nil {
			t.Fatal(err)
		}
		want[string(s.k)] = s.v
	}
	ri, _, err := w.Commit(1)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if ri.Level < 2 {
		t.Fatalf("test setup only reached level %d", ri.Level)
	}
	got := readAll(t, dir, Postlist, ri, 1)
	if len(got) != n+1 { // + the null-key entry of a non-fake root（中文：+ 非伪根的空键项）
		t.Fatalf("read %d entries, want %d", len(got), n+1)
	}
	for k, v := range want {
		if !bytes.Equal(got[k], v) {
			t.Fatalf("key %q: tag differs", k)
		}
	}
}

// TestEmptyCommitKeepsRoot locks the root-path ordering after a commit: an
// unmodified commit must report the same roots as the previous revision.
// TestEmptyCommitKeepsRoot 锁定提交后的根路径顺序：
// 未修改的提交必须报告与上一修订号相同的根。
func TestEmptyCommitKeepsRoot(t *testing.T) {
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: 0}
	w, err := NewWriter(dir, Postlist, root, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		tag := make([]byte, 100)
		if err := w.Set([]byte(fmt.Sprintf("key%06d", i)), tag); err != nil {
			t.Fatal(err)
		}
	}
	ri, _, err := w.Commit(1)
	if err != nil {
		t.Fatal(err)
	}
	if ri.Level == 0 {
		t.Fatalf("test setup did not build a multi-level tree")
	}
	// An unmodified Commit is what an empty commit calls for each table; its
	// Root() must not fall back to block 0.
	// 空提交会对每个表调用未修改的 Commit；其 Root() 不得回退到 0 号块。
	ri2, _, err := w.Commit(2)
	if err != nil {
		t.Fatal(err)
	}
	if ri2.Root != ri.Root || ri2.Level != ri.Level || ri2.FakeRoot {
		t.Fatalf("empty commit root = %+v, want root %d level %d", ri2, ri.Root, ri.Level)
	}
	w.Close()
}

// TestDeleteCollapsesRootPerStep locks a root-collapse bug: after losing a
// level the loop must look at the block that is now the root, not at the old
// root; collapsing twice from a stale block made a leaf the root and freed
// the real root.
// TestDeleteCollapsesRootPerStep 锁定一个根折叠缺陷：
// 失去一层之后，循环必须查看现在成为根的那个块，而不是旧的根；
// 从过期的块连续折叠两次会让叶子成为根，并释放真正的根。
func TestDeleteCollapsesRootPerStep(t *testing.T) {
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: 0}
	w, err := NewWriter(dir, Postlist, root, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	// Enough incompressible 400-byte tags for a two-level tree whose root
	// holds few children (just after the root split).
	// 生成足够多不可压缩的 400 字节标签，使两层树的根只包含少数几个子节点
	// （恰好在根分裂之后）。
	var keys [][]byte
	for i := 0; i < 1000; i++ {
		k := []byte(fmt.Sprintf("k%05d", i))
		tag := make([]byte, 400)
		for j := range tag {
			tag[j] = byte(i*7 + j*13)
		}
		if err := w.Set(k, tag); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	ri, _, err := w.Commit(1)
	if err != nil {
		t.Fatal(err)
	}
	if ri.Level < 2 {
		t.Fatalf("setup reached level %d", ri.Level)
	}
	// Delete keys from the front until the root has a single item; the
	// collapse must then take the root's only child as the new root.
	// 从最前面开始删除键，直到根只剩一个项；
	// 此时折叠必须取根的唯一子节点作为新根。
	deleted := 0
	for _, k := range keys {
		if err := w.Delete(k); err != nil {
			t.Fatal(err)
		}
		deleted++
		r := w.Root()
		if r.Level < ri.Level {
			break
		}
	}
	r := w.Root()
	if r.Level >= ri.Level {
		t.Fatalf("root never collapsed; level %d after %d deletes", r.Level, deleted)
	}
	// Collapsing several levels at once is legitimate when each new root
	// also holds a single item; what must hold is that the new root is a
	// real node of the remaining tree (level matches its block).
	// 当每个新根也只有一个项时，一次性折叠多层是合法的；
	// 必须满足的是：新根是剩余树中的真实节点（层级与其块相符）。
	rp, err := w.readBlock(r.Root)
	if err != nil {
		t.Fatal(err)
	}
	if levelOf(rp) != r.Level {
		t.Fatalf("root block %d has level %d but Root() says level %d", r.Root, levelOf(rp), r.Level)
	}
	if r.Level > 0 && dirEnd(rp) <= dirStart+2 {
		t.Fatalf("root still holds a single item but level is %d", r.Level)
	}
	// Every remaining key must still be readable, and only those.
	// 每个剩余的键都必须仍可读，且仅限这些键。
	remaining := map[string]bool{}
	for _, k := range keys[deleted:] {
		remaining[string(k)] = true
	}
	for k := range remaining {
		if _, ok, err := w.Get([]byte(k)); err != nil || !ok {
			t.Fatalf("key %s lost after root collapse (ok=%v err=%v)", k, ok, err)
		}
	}
	for _, k := range keys[:deleted] {
		if _, ok, _ := w.Get(k); ok {
			t.Fatalf("deleted key %s still present", k)
		}
	}
	final, _, err := w.Commit(2)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	if final.Root != r.Root || final.Level != r.Level {
		t.Fatalf("commit root %+v differs from write-view root %+v", final, r)
	}
	got := readAll(t, dir, Postlist, final, 2)
	if len(got) != len(remaining)+1 {
		t.Fatalf("read %d entries, want %d", len(got), len(remaining)+1)
	}
}

// TestDeleteTagSpanningLeaves locks a Delete bug: components of a tag can
// span leaves, and the old code advanced the cursor inside one leaf only, so
// a replaced long tag left stale trailing components behind.
// TestDeleteTagSpanningLeaves 锁定一个删除缺陷：
// 标签的各个组件可以跨越多个叶子，而旧代码只在单个叶子内推进游标，
// 因此替换长标签后会留下过期的尾部组件。
func TestDeleteTagSpanningLeaves(t *testing.T) {
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: 0}
	w, err := NewWriter(dir, Postlist, root, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	// A ~9 KB incompressible tag is ~5 components over several leaves.
	// 一个约 9 KB 的不可压缩标签约拆成 5 个组件，跨越多个叶子。
	long := make([]byte, 9000)
	for i := range long {
		long[i] = byte(i*31 + 7)
	}
	if err := w.Set([]byte("aa"), []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := w.Set([]byte("big"), long); err != nil {
		t.Fatal(err)
	}
	if err := w.Set([]byte("zz"), []byte("y")); err != nil {
		t.Fatal(err)
	}
	// Replace the long tag by a short one, delete and re-add, and read back.
	// 用短标签替换长标签，删除再重新添加，然后读回。
	if err := w.Set([]byte("big"), []byte("short")); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := w.Get([]byte("big")); err != nil || !ok || string(got) != "short" {
		t.Fatalf("after replace: ok=%v err=%v len=%d", ok, err, len(got))
	}
	if err := w.Delete([]byte("big")); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w.Get([]byte("big")); ok {
		t.Fatal("deleted key still present")
	}
	if err := w.Set([]byte("big"), []byte("readded")); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := w.Get([]byte("big")); err != nil || !ok || string(got) != "readded" {
		t.Fatalf("after re-add: ok=%v err=%v got=%q", ok, err, got)
	}
	ri, _, err := w.Commit(1)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	got := readAll(t, dir, Postlist, ri, 1)
	for k, want := range map[string]string{"aa": "x", "big": "readded", "zz": "y"} {
		if string(got[k]) != want {
			t.Fatalf("on disk %s = %q, want %q", k, got[k], want)
		}
	}
	if len(got) != 4 {
		t.Fatalf("on disk %d entries, want 4 (incl. null key)", len(got))
	}
}

// TestDeleteEdgeCases mirrors GlassTable::del: the empty key and over-long
// keys are no-ops and never touch the item count.
// TestDeleteEdgeCases 对照 GlassTable::del：空键和过长的键都是空操作，
// 且从不改动项计数。
func TestDeleteEdgeCases(t *testing.T) {
	dir := t.TempDir()
	root := RootInfo{BlockSize: 2048, FakeRoot: true, Sequential: true, CompressMin: 0}
	w, err := NewWriter(dir, Postlist, root, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Set([]byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := w.Delete(nil); err != nil {
		t.Fatalf("Delete(nil): %v", err)
	}
	if err := w.Delete(bytes.Repeat([]byte("x"), 300)); err != nil {
		t.Fatalf("Delete(over-long): %v", err)
	}
	if r := w.Root(); r.NumEntries != 1 {
		t.Fatalf("item count = %d after no-op deletes", r.NumEntries)
	}
	if _, ok, _ := w.Get([]byte("k")); !ok {
		t.Fatal("entry lost by no-op delete")
	}
	// An over-long key never matches exactly.
	// 过长的键永远不会精确匹配。
	if _, ok, _ := w.Get(bytes.Repeat([]byte("x"), 300)); ok {
		t.Fatal("over-long key reported as found")
	}
	w.Close()
}
