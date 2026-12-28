package glass

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// buildLevel3Table fills a table until its B-tree has at least three levels
// using the sequential (bulk-load) path, then returns the writer.
//
// buildLevel3Table 使用顺序（批量装载）路径填充一张表，直到它的
// B 树至少有三层，然后返回写者。
func buildLevel3Table(t *testing.T, blockSize int, docs int) (*DB, *Writer) {
	t.Helper()
	SetDebugChecks(true)
	t.Cleanup(func() { SetDebugChecks(false) })
	db, err := OpenWritable(t.TempDir(), Options{Create: true, BlockSize: blockSize})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// Terms of many different lengths above 120 bytes: position keys then
	// fill a 2048-byte leaf in single digits, so a few thousand documents
	// make a three-level tree (the position lists are flushed in (term,
	// docid) order, the natural order of the inverter's std::map).
	//
	// 许多长度各异且都超过 120 字节的词项：这样位置键只用个位数个
	// 就能填满一个 2048 字节的叶子，因此几千个文档就能形成三层树
	// （位置列表按 (term, docid) 顺序刷新，这正是逆变器
	// std::map 的自然顺序）。
	vocab := make([]string, 0, 64)
	for i := 0; i < 64; i++ {
		vocab = append(vocab, strings.Repeat("L", 120+i)+fmt.Sprint(i))
	}
	for i := 0; i < docs; i++ {
		term := vocab[i%len(vocab)]
		db.AddDocument(docRecord{Data: "d"}, []termPosting{{Term: term, Wdf: 1, Pos: []uint32{1}}})
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	w := db.writers[Position]
	if w.level < 3 {
		t.Fatalf("expected a level>=3 position table, got level %d (%d entries)", w.level, w.itemCount)
	}
	return db, w
}

// scanKeys walks the whole B-tree through a cursor and returns its keys.
//
// scanKeys 通过游标遍历整棵 B 树并返回其中的键。
func scanKeys(t *testing.T, w *Writer) [][]byte {
	t.Helper()
	var keys [][]byte
	if !w.fakedRoot {
		if _, err := w.FindGE(nil); err != nil {
			t.Fatal(err)
		}
		for {
			k := append([]byte(nil), w.Key()...)
			if len(k) > 0 && (len(keys) == 0 || !bytes.Equal(keys[len(keys)-1], k)) {
				keys = append(keys, k)
			}
			k, err := w.Next()
			if err != nil {
				t.Fatal(err)
			}
			if k == nil {
				break
			}
			if len(k) > 0 && (len(keys) == 0 || !bytes.Equal(keys[len(keys)-1], k)) {
				keys = append(keys, append([]byte(nil), k...))
			}
		}
	}
	return keys
}

// TestWriterLevel3RandomUpdates is a regression test for a lost-write bug:
// after a bulk load the position table had three levels, and Set() into it
// copied the root path without updating the grandparent's block pointer, so
// the new entry (and every later one) was written to an unreachable block.
//
// TestWriterLevel3RandomUpdates 是针对丢失写入缺陷的回归测试：
// 批量装载后位置表有三层，而向其调用 Set() 时
// 复制了根路径却没有更新祖父节点的块指针，因此
// 新条目（以及之后的每个条目）都被写到了无法到达的块中。
func TestWriterLevel3RandomUpdates(t *testing.T) {
	for _, bs := range []struct {
		blockSize int
		docs      int
		sets      int
	}{{2048, 30000, 300}, {8192, 250000, 200}} {
		_, w := buildLevel3Table(t, bs.blockSize, bs.docs)
		before := scanKeys(t, w)
		rnd := rand.New(rand.NewSource(7))
		model := make(map[string][]byte, len(before))
		for _, k := range before {
			model[string(k)] = nil
		}
		// Existing keys plus fresh ones, in random order: replacements,
		// inserts at block boundaries, appends and prepends.
		//
		// 已有键加上新键，按随机顺序：覆盖、块边界处的
		// 插入、追加与前置插入。
		var all []string
		for _, k := range before {
			all = append(all, string(k))
		}
		for i := 0; i < bs.sets; i++ {
			all = append(all, string(PositionKey(uint32(rnd.Intn(bs.docs+50)), []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta"}[rnd.Intn(7)])))
		}
		rnd.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
		for i, k := range all {
			if i >= bs.sets {
				break
			}
			tag := EncodePositions([]uint32{1, uint32(i%200) + 2, 300})
			if err := w.Set([]byte(k), tag); err != nil {
				t.Fatalf("block size %d: Set %q: %v", bs.blockSize, k, err)
			}
			model[k] = tag
			// Every tenth write also deletes an arbitrary existing key.
			//
			// 每十次写入还会删除一个任意已有的键。
			if i%10 == 9 {
				d := all[(i*13)%len(all)]
				if err := w.Delete([]byte(d)); err != nil {
					t.Fatal(err)
				}
				delete(model, d)
			}
		}
		after := scanKeys(t, w)
		if len(after) != len(model) {
			t.Fatalf("block size %d: tree holds %d keys, model has %d", bs.blockSize, len(after), len(model))
		}
		for i := 1; i < len(after); i++ {
			if bytes.Compare(after[i-1], after[i]) >= 0 {
				t.Fatalf("block size %d: keys out of order at %d: %q >= %q", bs.blockSize, i, after[i-1], after[i])
			}
		}
		for k, tag := range model {
			got, found, err := w.Get([]byte(k))
			if err != nil {
				t.Fatal(err)
			}
			if !found {
				t.Fatalf("block size %d: key %q lost after updates", bs.blockSize, k)
			}
			if tag != nil && !bytes.Equal(got, tag) {
				t.Fatalf("block size %d: key %q: tag not updated", bs.blockSize, k)
			}
		}
		// The committed revision must be readable through a fresh cursor.
		//
		// 提交后的修订号必须能通过一个新的游标读取。
		if _, _, err := w.Commit(w.newRev); err != nil {
			t.Fatal(err)
		}
		for k := range model {
			if _, found, err := w.Get([]byte(k)); err != nil || !found {
				t.Fatalf("block size %d: key %q lost after commit (found=%v err=%v)", bs.blockSize, k, found, err)
			}
		}
	}
}

// TestWriterLevel3DBReplace covers the user-visible symptom: replacing one
// document after a bulk load must not disturb any other document's data.
//
// TestWriterLevel3DBReplace 覆盖用户可见的症状：批量装载后替换一个
// 文档不得影响任何其他文档的数据。
func TestWriterLevel3DBReplace(t *testing.T) {
	SetDebugChecks(true)
	t.Cleanup(func() { SetDebugChecks(false) })
	db, err := OpenWritable(t.TempDir(), Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const N = 3000
	for i := 1; i <= N; i++ {
		db.AddDocument(docRecord{Data: fmt.Sprintf("d%d", i)},
			[]termPosting{{Term: fmt.Sprintf("t%d", i%20), Wdf: 1, Pos: []uint32{1, 5}}})
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 20; round++ {
		id := uint32(1 + round*97)
		doc := docRecord{Data: "replaced"}
		var terms []termPosting
		for j := 0; j < 5; j++ {
			terms = append(terms, termPosting{Term: fmt.Sprintf("t%d", (int(id)+j)%20), Wdf: 1, Pos: []uint32{uint32(j + 1)}})
		}
		if err := db.ReplaceDocument(id, doc, terms); err != nil {
			t.Fatal(err)
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	// Every document must still be fully readable.
	//
	// 每个文档仍必须能被完整读取。
	for i := uint32(1); i <= N; i++ {
		rec := db.Doc(i)
		if rec == nil {
			t.Fatalf("doc %d missing", i)
		}
		if (int(i)-1)%97 == 0 && int(i) <= 1+19*97 {
			// replaced documents carry 5 terms with one position each
			//
			// 被替换的文档带有 5 个词项，每个词项各有一个位置
			if len(rec.Terms) != 5 {
				t.Fatalf("replaced doc %d: %d terms, want 5", i, len(rec.Terms))
			}
			continue
		}
		if len(rec.Terms) != 1 || rec.Terms[0].Wdf != 1 {
			t.Fatalf("doc %d: terms %+v", i, rec.Terms)
		}
		pos, err := db.Positions(i, fmt.Sprintf("t%d", int(i)%20))
		if err != nil {
			t.Fatal(err)
		}
		if len(pos) != 2 || pos[0] != 1 || pos[1] != 5 {
			t.Fatalf("doc %d: positions %v, want [1 5]", i, pos)
		}
	}
}
