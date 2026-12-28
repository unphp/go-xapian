package glass

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// buildSample writes the standard six-document corpus (the same texts as the
// libxapian fixture) plus a synonym and spelling words into a new database.
// buildSample 将标准的六文档语料库（与 libxapian 夹具相同的文本）连同一条
// 同义词和若干拼写词写入一个新数据库。
func buildSample(t *testing.T, dir string) {
	t.Helper()
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	texts := []struct {
		text  string
		color string
	}{
		{"xapian search engine", "red"},
		{"golang xapian xapian binding", "blue"},
		{"xapian search engine library", "green"},
		{"golang xapian search", "teal"},
		{"library engine", "orange"},
		{"xapian", "violet"},
	}
	for _, d := range texts {
		// Manual term generation: lowercase words, position = word index + 1.
		// 手动生成词项：单词转小写，位置 = 词序号 + 1。
		terms := map[string]*termPosting{}
		var order []string
		wordStart := -1
		for i := 0; i <= len(d.text); i++ {
			isSep := i == len(d.text) || d.text[i] == ' '
			if !isSep && wordStart < 0 {
				wordStart = i
			}
			if isSep && wordStart >= 0 {
				w := d.text[wordStart:i]
				if tp, ok := terms[w]; ok {
					tp.Wdf++
					tp.Pos = append(tp.Pos, uint32(len(order)+1))
				} else {
					terms[w] = &termPosting{Term: w, Wdf: 1, Pos: []uint32{uint32(len(order) + 1)}}
					order = append(order, w)
				}
				wordStart = -1
			}
		}
		var tps []termPosting
		for _, w := range order {
			tps = append(tps, *terms[w])
		}
		_, _ = db.AddDocument(docRecord{Data: d.text, Values: map[uint32]string{0: d.color}}, tps)
	}
	db.AddSynonym("quick", "fast")
	db.AddSpelling("search", 3)
	db.AddSpelling("engine", 2)
	db.SetMetadata("author", "go-xapian-pure")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
}

func TestRoundTripThroughOwnReader(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	buildSample(t, dir)
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if v.DocCount != 6 || v.TotalLen != 17 || v.Revision != 1 {
		t.Fatalf("version = %+v", v)
	}
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := ReadPostingList(tb, "xapian")
	if err != nil || pl.TermFreq != 5 || pl.CollectionFreq != 6 || len(pl.Entries) != 5 {
		t.Fatalf("xapian list = %+v, %v", pl, err)
	}
	tb.Close()
	pt, _ := OpenTable(dir, Position, v.Roots[Position], v.Revision)
	tag, found, _ := pt.Get(PositionKey(2, "xapian"))
	pos, _ := DecodePositions(tag)
	if !found || len(pos) != 2 || pos[0] != 2 || pos[1] != 3 {
		t.Fatalf("positions of xapian in doc 2 = %v", pos)
	}
	pt.Close()
	st, _ := OpenTable(dir, Synonym, v.Roots[Synonym], v.Revision)
	if tag, _, _ := st.Get([]byte("quick")); string(DecodeSynonyms(tag)[0]) != "fast" {
		t.Fatalf("synonym = %q", tag)
	}
	st.Close()
	lt, _ := OpenTable(dir, Termlist, v.Roots[Termlist], v.Revision)
	if tag, _, _ := lt.Get(UsedSlotsKey(1)); len(DecodeUsedSlots(tag)) != 1 || DecodeUsedSlots(tag)[0] != 0 {
		t.Fatalf("used slots = %v", DecodeUsedSlots(tag))
	}
	lt.Close()
	// Metadata and value statistics live in the postlist table.
	// 元数据和值统计信息存放在 postlist 表中。
	pb, _ := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if tag, _, _ := pb.Get(MetadataKey("author")); string(tag) != "go-xapian-pure" {
		t.Fatalf("metadata = %q", tag)
	}
	vs, _, _ := pb.Get(ValueStatsKey(0))
	stats, err := DecodeValueStats(vs)
	if err != nil || stats.Freq != 6 || stats.LowerBound != "blue" || stats.UpperBound != "violet" {
		t.Fatalf("value stats = %+v %v", stats, err)
	}
	pb.Close()
	_ = os.Remove
}

// TestRevisions exercises add / replace / delete across several revisions
// and checks the statistics the version file carries.
// TestRevisions 跨越多个修订号演练添加/替换/删除，并检查 version 文件携带的
// 统计信息。
func TestRevisions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	buildSample(t, dir)
	db, err := OpenWritable(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Replace document 6 (length 1) with a longer one; delete document 5.
	// 将文档 6（长度为 1）替换为更长的文档；删除文档 5。
	db.ReplaceDocument(6, docRecord{Data: "xapian xapian xapian"}, []termPosting{
		{Term: "xapian", Wdf: 3, Pos: []uint32{1, 2, 3}}})
	db.DeleteDocument(5)
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Add a new document.
	// 添加一个新文档。
	_, _ = db.AddDocument(docRecord{Data: "brand new"}, []termPosting{{Term: "brand", Wdf: 1}, {Term: "new", Wdf: 1}})
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	rev := db.Revision()
	db.Close()
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	// buildSample commits revision 1; the two commits above make 3.
	// buildSample 提交了修订号 1；上面的两次提交使其变为 3。
	if v.Revision != 3 || rev != 3 {
		t.Fatalf("revision = %d / %d", v.Revision, rev)
	}
	// doccount: 6 - 1 (doc 5) + 1 (doc 7) = 6; total length: 17 - 2 (doc 5)
	// - 1 + 3 (doc 6) + 2 (doc 7) = 19.
	// doccount：6 - 1（文档 5）+ 1（文档 7）= 6；总长度：17 - 2（文档 5）
	// - 1 + 3（文档 6）+ 2（文档 7）= 19。
	if v.DocCount != 6 || v.TotalLen != 19 || v.LastDocID != 7 {
		t.Fatalf("stats after revisions = %+v", v)
	}
	tb, _ := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	// "xapian": docs 1,2,3,4 unchanged, doc 6 now wdf 3 -> tf 5, cf 8.
	// “xapian”：文档 1、2、3、4 未变，文档 6 现在 wdf 为 3 -> tf 5、cf 8。
	pl, _ := ReadPostingList(tb, "xapian")
	if pl.TermFreq != 5 || pl.CollectionFreq != 8 || len(pl.Entries) != 5 || pl.Entries[4].Wdf != 3 {
		t.Fatalf("xapian after revisions = %+v", pl)
	}
	if pl, _ := ReadPostingList(tb, "engine"); pl.TermFreq != 2 {
		t.Fatalf("engine after revisions = %+v", pl)
	}
	dl, _ := ReadPostingList(tb, "")
	if len(dl.Entries) != 6 || dl.Entries[5].DocID != 7 || dl.Entries[5].Wdf != 2 {
		t.Fatalf("doclen list = %+v", dl.Entries)
	}
	// Value statistics evolve like GlassValueManager's (verified against
	// libxapian 2.2.1 for this exact sequence): the frequency follows the
	// live values (4) while the bounds only ever widen, so the upper bound
	// stays "violet" from the first revision even though "orange" and
	// "violet" documents are gone.
	// 值统计的演化与 GlassValueManager 相同（已针对这一确切序列用 libxapian
	// 2.2.1 验证）：频率跟随活跃值（4），而上下界只会放宽，因此即使 "orange"
	// 和 "violet" 文档已被删除，上界从第一个修订号起就一直是 "violet"。
	if tag, _, _ := tb.Get(ValueStatsKey(0)); tag == nil {
		t.Fatal("slot 0 value statistics missing after revisions")
	} else if vs, _ := DecodeValueStats(tag); vs.Freq != 4 || vs.LowerBound != "blue" || vs.UpperBound != "violet" {
		t.Fatalf("slot 0 stats = %+v", vs)
	}
	tb.Close()
}

// TestEmptyDatabaseOperations covers commits on an empty database and
// spelling on a database that had no spelling before.
// TestEmptyDatabaseOperations 覆盖空数据库上的提交，以及之前没有拼写数据的
// 数据库上的拼写操作。
func TestEmptyDatabaseOperations(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	// An empty commit is a no-op (GlassDatabase::apply): the database stays
	// a valid revision-0 database, as libxapian leaves it.
	// 空提交是无操作（GlassDatabase::apply）：数据库保持为有效的修订号 0
	// 数据库，正如 libxapian 所留下的那样。
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	v, err := ReadVersionFile(dir)
	if err != nil || v.DocCount != 0 || v.Revision != 0 {
		t.Fatalf("empty db version = %+v, %v", v, err)
	}
	for id := range v.Roots {
		if !v.Roots[id].FakeRoot {
			t.Fatalf("table %d should have a fake root on an empty database", id)
		}
	}
	// Spelling on a fresh table.
	// 在全新的表上添加拼写。
	db.AddSpelling("word", 3)
	db.AddSpelling("world", 1)
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Then add a document and more spelling together.
	// 然后同时添加一个文档和更多拼写数据。
	_, _ = db.AddDocument(docRecord{Data: "x"}, []termPosting{{Term: "word", Wdf: 1}})
	db.AddSpelling("word", 2)
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	v, err = ReadVersionFile(dir)
	if err != nil || v.DocCount != 1 || v.Revision != 2 || v.SpellUB != 5 {
		t.Fatalf("version = %+v, %v", v, err)
	}
	st, _ := OpenTable(dir, Spelling, v.Roots[Spelling], v.Revision)
	if tag, _, _ := st.Get([]byte("Wword")); tag == nil || NewReader(tag).UintLast() != 5 {
		t.Fatalf("Wword = %x", tag)
	}
	st.Close()
}

// TestValueChunksAcrossDocuments checks that value streams with chunks that
// start before the document being looked up are decoded for every document
// (FindGE leaves the cursor on the covering chunk; stepping back to the
// previous key lost all values but the first document's).
// TestValueChunksAcrossDocuments 检查：当值流中的块起始于被查找文档之前时，
// 每个文档都能正确解码（FindGE 会把游标留在覆盖它的块上；步退到前一个键会
// 丢失除第一个文档之外的所有值）。
func TestValueChunksAcrossDocuments(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	colors := []string{"red", "blue", "green", "teal", "orange", "violet", "cyan", "magenta"}
	for i, c := range colors {
		_, _ = db.AddDocument(docRecord{Data: fmt.Sprintf("doc %d", i), Values: map[uint32]string{0: c}}, nil)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(db *DB) {
		t.Helper()
		for i, c := range colors {
			d := db.Doc(uint32(i + 1))
			if d == nil {
				t.Fatalf("doc %d missing", i+1)
			}
			if got := d.Values[0]; got != c {
				t.Fatalf("doc %d value = %q, want %q", i+1, got, c)
			}
		}
	}
	check(db)
	// A fresh handle reads the committed tables rather than the write buffers.
	// 新句柄读取已提交的表，而不是写入缓冲区。
	db.Close()
	db2, err := OpenWritable(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	check(db2)
}

// TestCreateWritesInitialVersion checks that a freshly created database is
// already a valid revision-0 glass database, as libxapian's DB_CREATE leaves:
// the version file exists and the tables libxapian creates eagerly
// (postlist, termlist) exist even as empty files.
// TestCreateWritesInitialVersion 检查新创建的数据库已经是有效的修订号 0 glass
// 数据库，正如 libxapian 的 DB_CREATE 所留下的那样：version 文件存在，且
// libxapian 主动创建的表（postlist、termlist）即使为空文件也存在。
func TestCreateWritesInitialVersion(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatalf("version file missing after Create: %v", err)
	}
	if v.Revision != 0 || v.DocCount != 0 {
		t.Fatalf("initial version = %+v", v)
	}
	for _, name := range []string{"postlist.glass", "termlist.glass"} {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("%s missing after Create: %v", name, err)
		}
		if st.Size() != 0 {
			t.Fatalf("%s = %d bytes, want an empty file", name, st.Size())
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// The revision-0 database can be reopened and committed to.
	// 修订号 0 的数据库可以被重新打开并提交。
	db, err = OpenWritable(dir, Options{})
	if err != nil {
		t.Fatalf("reopen of the initial database: %v", err)
	}
	addTestDoc(db, "hello", "hello")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	v, err = ReadVersionFile(dir)
	if err != nil || v.Revision != 1 || v.DocCount != 1 {
		t.Fatalf("after first commit: %+v, %v", v, err)
	}
}

// addTestDoc adds a small document for the tests in this file.
// addTestDoc 为本文件中的测试添加一个小文档。
func addTestDoc(db *DB, text string, terms ...string) {
	var tps []TermPosting
	for i, term := range terms {
		tps = append(tps, TermPosting{Term: term, Wdf: 1, Pos: []uint32{uint32(i + 1)}})
	}
	_, _ = db.AddDocument(docRecord{Data: text, Values: map[uint32]string{0: text}}, tps)
}

// TestStaleBlockDetected checks the reader-side stale block check: a table
// opened at an older snapshot revision reports ErrDatabaseModified when it
// reaches a block written by a newer revision (libxapian throws
// DatabaseModifiedError in this case so the caller can reopen).
// TestStaleBlockDetected 检查读取端的陈旧块检查：以较旧快照修订号打开的表在
// 遇到由较新修订号写入的块时会报告 ErrDatabaseModified（libxapian 在这种情况
// 下抛出 DatabaseModifiedError，以便调用方重新打开）。
func TestStaleBlockDetected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	buildSample(t, dir)
	db, err := OpenWritable(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	addTestDoc(db, "more xapian", "xapian", "more")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if v.Revision != 2 {
		t.Fatalf("revision = %d, want 2", v.Revision)
	}
	// The current root block was written by revision 2; opening it as a
	// revision-1 snapshot must fail with ErrDatabaseModified.
	// 当前根块由修订号 2 写入；将它作为修订号 1 的快照打开必须以
	// ErrDatabaseModified 失败。
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], 1)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	c := tb.Cursor()
	if _, err := c.FindGE([]byte("xapian")); !errors.Is(err, ErrDatabaseModified) {
		t.Fatalf("FindGE = %v, want ErrDatabaseModified", err)
	}
	// Reading at the right revision works.
	// 以正确的修订号读取可以正常工作。
	tb2, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb2.Close()
	c2 := tb2.Cursor()
	if _, err := c2.FindGE([]byte("xapian")); err != nil {
		t.Fatalf("fresh lookup: %v", err)
	}
}

// collectRevisionBlocks returns the raw blocks reachable from a table's root
// at a revision (all B-tree nodes), for the concurrent-reader invariant test.
// collectRevisionBlocks 返回某个修订号下从表根可达的原始块（所有 B 树节点），
// 供并发读不变量测试使用。
func collectRevisionBlocks(t *testing.T, dir string, id int, root RootInfo, rev uint32) map[uint32][]byte {
	t.Helper()
	tb, err := OpenTable(dir, id, root, rev)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	out := map[uint32][]byte{}
	var walk func(n uint32)
	walk = func(n uint32) {
		if _, ok := out[n]; ok {
			return
		}
		p, err := tb.readBlock(n)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = append([]byte(nil), p...)
		if levelOf(p) == 0 {
			return
		}
		for c := dirStart; c < dirEnd(p); c += 2 {
			walk(branchItemAt(p, c).block)
		}
	}
	if !root.FakeRoot {
		walk(root.Root)
	}
	return out
}

// TestCommitKeepsPreviousRevisionBlocks checks the concurrency invariant the
// lock-free replication master relies on: a commit never overwrites a block
// still referenced by the revision it replaces (blocks freed by a commit are
// not reused until a later commit).  So a reader holding the old revision —
// or a copy being sent from it — stays intact while the next revision is
// being built.
// TestCommitKeepsPreviousRevisionBlocks 检查无锁复制主节点所依赖的并发不变量：
// 提交绝不会覆盖仍被其替换的修订号引用的块（某次提交释放的块在之后的提交之前
// 不会被复用）。因此持有旧修订号（或正在从它发送副本）的读取者在构建下一个
// 修订号期间保持完好。
func TestCommitKeepsPreviousRevisionBlocks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	buildSample(t, dir)
	v1, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	type savedBlock struct {
		table int
		n     uint32
		data  []byte
	}
	var saved []savedBlock
	for id := 0; id < NumTables; id++ {
		if v1.Roots[id].FakeRoot {
			continue
		}
		for n, data := range collectRevisionBlocks(t, dir, id, v1.Roots[id], v1.Revision) {
			saved = append(saved, savedBlock{table: id, n: n, data: data})
		}
	}
	if len(saved) == 0 {
		t.Fatal("no blocks collected from the fixture")
	}
	db, err := OpenWritable(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		addTestDoc(db, fmt.Sprintf("new doc %d", i), "xapian", "new", fmt.Sprintf("t%d", i))
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	v2, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	if v2.Revision != v1.Revision+1 {
		t.Fatalf("revision = %d, want %d", v2.Revision, v1.Revision+1)
	}
	for _, b := range saved {
		data, err := os.ReadFile(filepath.Join(dir, TableFiles[b.table]+".glass"))
		if err != nil {
			t.Fatal(err)
		}
		bs := v1.Roots[b.table].BlockSize
		off := int64(b.n) * int64(bs)
		if off+int64(bs) > int64(len(data)) {
			t.Fatalf("table %s block %d is beyond the file after commit", TableFiles[b.table], b.n)
		}
		got := data[off : off+int64(bs)]
		if !bytes.Equal(got, b.data) {
			t.Fatalf("block %s/%d referenced by revision %d was overwritten by the commit",
				TableFiles[b.table], b.n, v1.Revision)
		}
	}
}

// TestChunkedValueStreamMultipleCommits locks a write-view cursor bug: with
// a small block size a value chunk or posting-list chunk tag spans several
// B-tree components and leaves.  The second commit has to read the existing
// chunked stream back through the write cursor; it used to treat continuation
// components as separate keys and loop decoding garbage (CPU/memory blowup).
// TestChunkedValueStreamMultipleCommits 锁定一个写视图游标缺陷：在小块大小下，
// 值块或倒排表块标签会跨越多个 B 树组成部分和叶子节点。第二次提交必须通过写
// 游标读回现有的分块流；过去它把后续组成部分当作独立的键，并循环解码垃圾数据
// （导致 CPU/内存暴涨）。
func TestChunkedValueStreamMultipleCommits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	const n = 2100
	for i := 0; i < n; i++ {
		_, _ = db.AddDocument(docRecord{Data: fmt.Sprintf("doc %d", i),
			Values: map[uint32]string{0: fmt.Sprintf("value-%04d", i)}},
			[]termPosting{
				{Term: "common", Wdf: 1, Pos: []uint32{1}},
				{Term: fmt.Sprintf("t%d", i%50), Wdf: 1, Pos: []uint32{2}},
			})
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// The second commit rebuilds the posting list of "common" (more than one
	// chunk) and the value stream (chunk tags larger than a leaf block).
	// 第二次提交会重建 "common" 的倒排表（超过一个块）和值流（块标签大于
	// 一个叶子块）。
	addTestDoc(db, "last", "common", "last")
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	for did := uint32(1); did <= n+1; did++ {
		d := db.Doc(did)
		if d == nil {
			t.Fatalf("doc %d missing", did)
		}
		want := fmt.Sprintf("value-%04d", int(did)-1)
		if did == n+1 {
			want = "last"
		}
		if got := d.Values[0]; got != want {
			t.Fatalf("doc %d value = %q, want %q", did, got, want)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	// A fresh handle must read the committed stream too.
	// 新句柄也必须能读取已提交的流。
	db2, err := OpenWritable(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	for _, did := range []uint32{1, 1000, n, n + 1} {
		d := db2.Doc(did)
		if d == nil {
			t.Fatalf("doc %d missing after reopen", did)
		}
	}
}

// TestStaleContinuationChunksRemoved locks a corrupt-db bug: a posting list
// (or the doclen list) with more than one chunk keeps its continuation
// chunks under separate keys (<term>\0<did>); rewriting the list has to
// delete those too, else libxapian rejects the database ("First chunk for
// term is a continuation chunk").  Every commit on a database with more than
// 2000 documents used to hit this.
// TestStaleContinuationChunksRemoved 锁定一个数据库损坏缺陷：具有多个块的倒排表
// （或 doclen 列表）会把后续块保存在独立的键（<term>\0<did>）下；重写该列表时
// 必须一并删除这些键，否则 libxapian 会拒绝该数据库（"First chunk for term is
// a continuation chunk"）。过去在超过 2000 个文档的数据库上每次提交都会触发
// 此问题。
func TestStaleContinuationChunksRemoved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2300; i++ {
		_, _ = db.AddDocument(docRecord{Data: fmt.Sprintf("doc %d", i)}, []termPosting{{Term: "b", Wdf: 1}})
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.DeleteDocument(1)
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Exactly: null key, doclen chunks, and "b" chunks — nothing from the
	// previous revision's chunking may remain.
	// 恰好保留：null 键、doclen 块和 "b" 块——前一个修订号分块的任何残留都
	// 不得留下。
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	var keys []string
	c := tb.Cursor()
	c.Rewind()
	for c.Next() == nil && c.Valid() {
		if k := c.Key(); len(k) > 0 {
			keys = append(keys, string(k))
		}
	}
	// libxapian flushes a chunk once its entry data reaches 2000 bytes:
	// each of the two lists (doclen, term "b") holds 2299 two-byte entries,
	// giving three chunks each (first dids 1, 1002, 2003).
	// libxapian 在块的条目数据达到 2000 字节时刷新一个块：两个列表（doclen、
	// 词项 "b"）各持有 2299 个两字节条目，各产生三个块（首 did 分别为 1、
	// 1002、2003）。
	if len(keys) != 6 {
		t.Fatalf("postlist keys = %d (%q), want 6", len(keys), keys)
	}
	if got := string(PostlistChunkKey("b", 1002)); keys[4] != got {
		t.Fatalf("second chunk key = %q, want %q", keys[4], got)
	}
	if got := string(PostlistChunkKey("b", 2003)); keys[5] != got {
		t.Fatalf("third chunk key = %q, want %q", keys[5], got)
	}
	pl, err := ReadPostingList(tb, "b")
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Entries) != 2299 || pl.TermFreq != 2299 {
		t.Fatalf("b: tf=%d entries=%d, want 2299", pl.TermFreq, len(pl.Entries))
	}
	dl, err := ReadPostingList(tb, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(dl.Entries) != 2299 {
		t.Fatalf("doclen list entries = %d, want 2299", len(dl.Entries))
	}
}

// TestDeleteLastValuedDocumentCommits locks a hang: deleting the last
// document that has a value left the value chunk as the table's last key and
// the stream rebuild looped forever on it.
// TestDeleteLastValuedDocumentCommits 锁定一个挂起缺陷：删除最后一个带值的文档
// 后，值块成为表的最后一个键，流重建会在其上无限循环。
func TestDeleteLastValuedDocumentCommits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.AddDocument(docRecord{Data: "x", Values: map[uint32]string{0: "v"}}, []termPosting{{Term: "t", Wdf: 1}})
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.DeleteDocument(1)
	done := make(chan error, 1)
	go func() { done <- db.Commit() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Commit hung after deleting the last valued document")
	}
	if rev := db.Revision(); rev != 2 {
		t.Fatalf("revision = %d, want 2", rev)
	}
	v, err := ReadVersionFile(dir)
	if err != nil || v.DocCount != 0 {
		t.Fatalf("version = %+v %v", v, err)
	}
	db.Close()
}

// TestLibxapianSemantics pins behaviours measured against libxapian 2.2.1
// (see the native probes in this session's verification): terms with wdf 0
// are indexed in termlist and posting list, term length is limited to 245,
// replace of an unused docid adds, delete of a missing docid is
// DocNotFoundError, single-character spelling words are not stored, and
// version statistics are updated monotonically like GlassVersion.
// TestLibxapianSemantics 固定了针对 libxapian 2.2.1 测得的行为（见本次会话验证
// 中的原生探针）：wdf 为 0 的词项会索引到词表和倒排表中，词项长度上限为 245，
// 替换未使用的 docid 等同于添加，删除不存在的 docid 为 DocNotFoundError，
// 单字符拼写词不被存储，版本统计像 GlassVersion 一样单调更新。
func TestLibxapianSemantics(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	// wdf-0 term: termfreq 1, in termlist with wdf 0, in posting list wdf 0,
	// unique terms 1, doclen 1, wdf_ubound unaffected (stays 0 until a
	// non-zero wdf is seen; here "normal" has wdf 1 so it becomes 1).
	// wdf 为 0 的词项：termfreq 为 1，在词表中 wdf 为 0，在倒排表中 wdf 为 0，
	// unique terms 为 1，doclen 为 1，wdf_ubound 不受影响（在看到非零 wdf 之前
	// 保持 0；这里 "normal" 的 wdf 为 1，所以它变为 1）。
	_, _ = db.AddDocument(docRecord{Data: "x"}, []termPosting{{Term: "zwdf0", Wdf: 0}, {Term: "normal", Wdf: 1}})
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if wu := db.version.WdfUB; wu != 1 {
		t.Fatalf("wdf_ubound = %d, want 1", wu)
	}
	db.Close()
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	tb, _ := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	pl, _ := ReadPostingList(tb, "zwdf0")
	if pl.TermFreq != 1 || len(pl.Entries) != 1 || pl.Entries[0].Wdf != 0 || pl.Entries[0].DocID != 1 {
		t.Fatalf("zwdf0 posting list = %+v", pl)
	}
	tb.Close()
	tlt, _ := OpenTable(dir, Termlist, v.Roots[Termlist], v.Revision)
	tag, found, _ := tlt.Get(TermlistKey(1))
	tlt.Close()
	if !found {
		t.Fatal("termlist missing")
	}
	tl, err := DecodeTermList(tag)
	if err != nil {
		t.Fatal(err)
	}
	if tl.DocLen != 1 || len(tl.Entries) != 2 {
		t.Fatalf("termlist = %+v", tl)
	}
	for _, e := range tl.Entries {
		if e.Term == "zwdf0" && e.Wdf != 0 {
			t.Fatalf("zwdf0 termlist wdf = %d", e.Wdf)
		}
	}

	// Term too long.
	// 词项过长。
	db, _ = OpenWritable(dir, Options{})
	long := make([]byte, 246)
	for i := range long {
		long[i] = 't'
	}
	// An over-long term is rejected by AddDocument itself (libxapian's
	// add_document throws), consuming no docid; exactly 245 is accepted.
	// 过长的词项会被 AddDocument 本身拒绝（libxapian 的 add_document 会抛出
	// 异常），不消耗 docid；恰好 245 字节则被接受。
	if _, err := db.AddDocument(docRecord{Data: "y"}, []termPosting{{Term: string(long), Wdf: 1}}); !errors.Is(err, ErrTermTooLong) {
		t.Fatalf("over-long term: AddDocument = %v, want ErrTermTooLong", err)
	}
	if _, err := db.AddDocument(docRecord{Data: "z"}, []termPosting{{Term: string(long[:245]), Wdf: 1}}); err != nil {
		t.Fatalf("245-byte term rejected: %v", err)
	}
	if err := db.Commit(); err != nil {
		t.Fatalf("commit with a 245-byte term: %v", err)
	}
	// Delete of a missing docid is DocNotFoundError; replace of an unused
	// docid adds.
	// 删除不存在的 docid 是 DocNotFoundError；替换未使用的 docid 等同于添加。
	if err := db.DeleteDocument(99); err == nil {
		t.Fatal("DeleteDocument(99) on a missing document should fail")
	}
	if err := db.ReplaceDocument(50, docRecord{Data: "r50"}, []termPosting{{Term: "r50", Wdf: 1}}); err != nil {
		t.Fatalf("ReplaceDocument on an unused id: %v", err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if v, _ := ReadVersionFile(dir); v.LastDocID != 50 || v.DocCount != 3 {
		t.Fatalf("after replace-add: lastdocid=%d doccount=%d, want 50/3", v.LastDocID, v.DocCount)
	}
	// Single-character spelling words are not stored.
	// 单字符拼写词不被存储。
	db.AddSpelling("a", 1)
	db.AddSpelling("ab", 2)
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if f := db.Spellings(); len(f) != 1 || f["ab"] != 2 {
		t.Fatalf("spellings = %+v, want only 'ab' (2)", f)
	}
	db.Close()
}

// TestStagedReplaceSemantics pins the Go semantics for operations staged
// within one commit on the same docid: the last staged state wins and the
// document is written exactly once with self-consistent termlist, values
// and doclen.  (libxapian 2.2.1 takes an add_document_ shortcut for a
// staged-but-uncommitted docid and accumulates values from each staged
// replacement instead; both databases pass xapian-check, libxapian reads
// Go's output identically for terms, positions, doclens and statistics.)
// TestStagedReplaceSemantics 固定了在同一个提交内对同一 docid 暂存多个操作时
// Go 的语义：最后暂存的状态生效，文档恰好写入一次，词表、值和 doclen 自洽。
// （libxapian 2.2.1 对已暂存但未提交的 docid 走 add_document_ 捷径，并改为从
// 每次暂存的替换中累积值；两个数据库都能通过 xapian-check，libxapian 对 Go
// 输出的词项、位置、doclen 和统计的读取结果完全相同。）
func TestStagedReplaceSemantics(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	// Add, replace, delete, replace again — all before one commit.
	// 添加、替换、删除、再次替换——全部在一次提交之前。
	did, _ := db.AddDocument(docRecord{Data: "v1", Values: map[uint32]string{1: "one"}},
		[]termPosting{{Term: "a", Wdf: 1}})
	if err := db.ReplaceDocument(did, docRecord{Data: "v2", Values: map[uint32]string{2: "two"}},
		[]termPosting{{Term: "b", Wdf: 2}}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteDocument(did); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceDocument(did, docRecord{Data: "v3", Values: map[uint32]string{3: "three"}},
		[]termPosting{{Term: "c", Wdf: 3}, {Term: "d", Wdf: 4}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	v, err := ReadVersionFile(dir)
	if err != nil || v.DocCount != 1 || v.TotalLen != 7 || v.LastDocID != 1 {
		t.Fatalf("version = %+v %v", v, err)
	}
	d := db.Doc(did)
	if d == nil || d.Data != "v3" || d.DocLen != 7 || len(d.Terms) != 2 {
		t.Fatalf("doc = %+v", d)
	}
	if len(d.Values) != 1 || d.Values[3] != "three" {
		t.Fatalf("values = %+v, want only slot 3", d.Values)
	}
	for _, term := range []string{"a", "b"} {
		pl, _ := db.PostingList(term)
		if pl.TermFreq != 0 {
			t.Fatalf("term %q survived (tf %d)", term, pl.TermFreq)
		}
	}
	if pl, _ := db.PostingList("c"); pl.TermFreq != 1 {
		t.Fatalf("term c tf = %d", pl.TermFreq)
	}
	db.Close()
}

// TestCommitRollsBackOnFailure mirrors GlassWritableDatabase's
// modifications_failed(): a commit that fails part-way leaves no partial
// table modifications behind; the database stays at its previous revision
// and a later commit works normally.  (An over-long term is rejected at
// AddDocument like libxapian's add_document, so it never reaches Commit.)
// TestCommitRollsBackOnFailure 对应 GlassWritableDatabase 的
// modifications_failed()：中途失败的提交不会留下部分表修改；数据库停留在
// 之前的修订号，之后的提交正常工作。（过长的词项会像 libxapian 的
// add_document 那样在 AddDocument 时被拒绝，因此永远不会到达 Commit。）
func TestCommitRollsBackOnFailure(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddDocument(docRecord{Data: "good"}, []termPosting{{Term: "good", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// Over-long term: rejected at add time, nothing staged, no docid used.
	// 过长词项：在添加时被拒绝，没有暂存任何内容，也不消耗 docid。
	long := make([]byte, 300)
	for i := range long {
		long[i] = 'x'
	}
	if _, err := db.AddDocument(docRecord{Data: "bad"}, []termPosting{{Term: string(long), Wdf: 1}}); !errors.Is(err, ErrTermTooLong) {
		t.Fatalf("AddDocument = %v, want ErrTermTooLong", err)
	}
	if _, err := db.AddDocument(docRecord{Data: "ok"}, []termPosting{{Term: "ok", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if v, _ := ReadVersionFile(dir); v.Revision != 2 || v.DocCount != 2 || v.LastDocID != 2 {
		t.Fatalf("version = rev %d doccount %d lastdocid %d, want 2/2/2", v.Revision, v.DocCount, v.LastDocID)
	}
	// rollback() must also leave a clean writer after a failed write:
	// simulate one by closing the table files under the writer.
	// rollback() 还必须在写入失败后留下干净的写入器：通过关闭写入器下的表文件
	// 来模拟一次失败。
	if _, err := db.AddDocument(docRecord{Data: "later"}, []termPosting{{Term: "later", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	for _, w := range db.writers {
		if w != nil && w.f != nil {
			w.f.Close()
			w.f = nil
		}
	}
	db.rollback()
	if rev := db.Revision(); rev != 2 {
		t.Fatalf("revision = %d after rollback, want 2", rev)
	}
	if pl, _ := db.PostingList("later"); pl.TermFreq != 0 {
		t.Fatalf("rolled-back commit left term later (tf %d)", pl.TermFreq)
	}
	// The writer is usable again afterwards.
	// 之后写入器可再次使用。
	if _, err := db.AddDocument(docRecord{Data: "again"}, []termPosting{{Term: "again", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	if v, _ := ReadVersionFile(dir); v.Revision != 3 || v.DocCount != 3 {
		t.Fatalf("after rollback+commit: rev %d doccount %d", v.Revision, v.DocCount)
	}
	db.Close()
}

// TestValueStreamChunksStayDisjoint locks a corrupt-db bug found by randomised
// differential testing against libxapian: when a commit updated a document
// whose docid preceded the slot's first chunk (e.g. a deletion), the updater
// failed to bound its reader by the next chunk and later rewrote chunks
// with overlapping docid ranges, so reads could return stale values.  After
// any sequence of commits the chunks of a slot must partition the stream.
// TestValueStreamChunksStayDisjoint 锁定在对 libxapian 的随机差分测试中发现的
// 一个数据库损坏缺陷：当一次提交更新的文档 docid 早于该槽的第一个块（例如
// 删除操作）时，更新器未能用下一个块来约束其读取器，之后又重写了 docid 范围
// 重叠的块，导致读取可能返回过期值。在任何提交序列之后，一个槽的各块都必须
// 划分整个流。
func TestValueStreamChunksStayDisjoint(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	val := func(i int) string { return fmt.Sprintf("%03d-%s", i, strings.Repeat("v", 40)) }
	check := func(rev string) {
		w := db.writers[Postlist]
		exact, err := w.FindGE(ValueChunkKey(0, 0))
		if err != nil {
			t.Fatal(err)
		}
		if !exact {
			if _, err := w.Next(); err != nil {
				t.Fatal(err)
			}
		}
		prev := uint32(0)
		chunks := 0
		for {
			first, err := docidFromKey(0, w.Key())
			if err != nil || first == 0 {
				break
			}
			tag, err := w.Tag()
			if err != nil {
				t.Fatal(err)
			}
			vc, err := DecodeValueChunk(tag, first)
			if err != nil {
				t.Fatal(err)
			}
			last := vc.Entries[len(vc.Entries)-1].DocID
			if first <= prev {
				t.Fatalf("%s: slot 0 chunk [%d..%d] overlaps the previous chunk (ends at %d)", rev, first, last, prev)
			}
			for i, e := range vc.Entries {
				if i > 0 && e.DocID <= vc.Entries[i-1].DocID {
					t.Fatalf("%s: chunk entries not increasing at %d", rev, e.DocID)
				}
			}
			prev = last
			chunks++
			nk, err := w.Next()
			if err != nil {
				t.Fatal(err)
			}
			if nk == nil {
				break
			}
		}
		_ = chunks
	}
	// Revision 1: three chunks.
	// 修订号 1：三个块。
	for i := 1; i <= 120; i++ {
		if _, err := db.AddDocument(docRecord{Data: "x", Values: map[uint32]string{0: val(i)}}, []termPosting{{Term: "t", Wdf: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	check("rev1")
	// Revision 2: a commit whose first value change is a deletion below the
	// first chunk's range, followed by updates in later chunks.
	// 修订号 2：一次提交，其第一个值变更是在第一个块范围之下的删除，随后是
	// 后续块中的更新。
	for _, d := range []uint32{1, 50, 100} {
		db.DeleteDocument(d)
	}
	for i := 121; i <= 130; i++ {
		if _, err := db.AddDocument(docRecord{Data: "x", Values: map[uint32]string{0: val(i)}}, []termPosting{{Term: "t", Wdf: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	check("rev2")
	// Every live value must be readable exactly once.
	// 每个活跃值必须恰好可读一次。
	seen := map[uint32]int{}
	// Walk slot 0's value stream with the ported reader over the
	// committed table.
	// 在已提交的表中用移植的读取器遍历槽 0 的值流。
	db.Close()
	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	vl := NewValueList(tb, 0)
	for {
		if err := vl.Next(); err != nil {
			t.Fatal(err)
		}
		if vl.AtEnd() {
			break
		}
		seen[vl.GetDocID()]++
	}
	for did, n := range seen {
		if n != 1 {
			t.Fatalf("doc %d appears %d times", did, n)
		}
	}
	db.Close()
}

// TestValueStatsMonotone pins GlassValueManager's statistics semantics
// (verified against libxapian 2.2.1 for this sequence): bounds only widen,
// never tighten on deletion, and are reset only when the slot empties.
// TestValueStatsMonotone 固定 GlassValueManager 的统计语义（已针对这一序列用
// libxapian 2.2.1 验证）：边界只会放宽，不会因删除而收紧，且仅在槽为空时重置。
func TestValueStatsMonotone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	add := func(v string) uint32 {
		d, err := db.AddDocument(docRecord{Data: v, Values: map[uint32]string{0: v}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	stats := func() ValueStats {
		tag, found, _ := db.writers[Postlist].Get(ValueStatsKey(0))
		if !found {
			return ValueStats{}
		}
		vs, _ := DecodeValueStats(tag)
		return vs
	}
	beta := add("beta")
	add("delta")
	db.Commit()
	if vs := stats(); vs.Freq != 2 || vs.LowerBound != "beta" || vs.UpperBound != "delta" {
		t.Fatalf("commit1: %+v", vs)
	}
	// Deleting the "beta" document must not raise the lower bound.
	// 删除 "beta" 文档不得提高下界。
	if err := db.DeleteDocument(beta); err != nil {
		t.Fatal(err)
	}
	add("gamma")
	db.Commit()
	if vs := stats(); vs.LowerBound != "beta" {
		t.Fatalf("commit2 tightened the lower bound: %+v", vs)
	}
	add("alpha")
	add("zeta")
	db.Commit()
	if vs := stats(); vs.LowerBound != "alpha" || vs.UpperBound != "zeta" || vs.Freq != 4 {
		t.Fatalf("commit3: %+v", vs)
	}
	// Delete everything but "gamma": bounds stay (stale but valid).
	// 删除除 "gamma" 之外的所有文档：边界保持不变（陈旧但有效）。
	for _, d := range db.DocIDs() {
		if v := db.Doc(d).Values[0]; v != "gamma" {
			if err := db.DeleteDocument(d); err != nil {
				t.Fatal(err)
			}
		}
	}
	db.Commit()
	if vs := stats(); vs.Freq != 1 || vs.LowerBound != "alpha" || vs.UpperBound != "zeta" {
		t.Fatalf("commit4: %+v", vs)
	}
	db.Close()
}

// TestValueLookupAcrossChunks locks a B-tree lookup bug: branch separator
// keys are truncated to their shortest distinguishing prefix, so a search
// key can be routed to a leaf whose first key is greater than the search
// key.  findInLeaf must report "before the first item" and the cursor must
// step back to the previous leaf's last entry (libxapian's
// GlassCursor::find_entry does).  Before that fix, value lookups returned
// missing values for documents in some chunks once a slot's value stream had
// several chunks.
// TestValueLookupAcrossChunks 锁定一个 B 树查找缺陷：分支分隔键被截断为最短的
// 区分前缀，因此搜索键可能被路由到一个其首个键大于搜索键的叶子。findInLeaf
// 必须报告 "before the first item"，游标必须回退到前一个叶子的最后一个条目
// （libxapian 的 GlassCursor::find_entry 即如此）。在此修复之前，一旦一个槽的
// 值流有多个块，某些块中的文档值查找就会返回缺失值。
func TestValueLookupAcrossChunks(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	const n = 1500
	for i := 1; i <= n; i++ {
		if _, err := db.AddDocument(docRecord{
			Data:   fmt.Sprintf("doc %d", i),
			Values: map[uint32]string{0: fmt.Sprintf("v%04d", i), 1: fmt.Sprintf("w%04d", i)},
		}, []termPosting{{Term: "t", Wdf: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	missing := 0
	for i := 1; i <= n; i++ {
		d := db.Doc(uint32(i))
		if d == nil {
			t.Fatalf("doc %d missing", i)
		}
		if d.Values[0] != fmt.Sprintf("v%04d", i) || d.Values[1] != fmt.Sprintf("w%04d", i) {
			missing++
			if missing <= 3 {
				t.Errorf("doc %d values = %v", i, d.Values)
			}
		}
	}
	if missing != 0 {
		t.Fatalf("%d of %d documents had unreadable values", missing, n)
	}
	db.Close()
}

// TestIncrementalPostlistChunking locks libxapian's chunk-size rule (a chunk
// is flushed once its entry data reaches 2000 bytes) across incremental
// commits: appending to a posting list must split chunks at the same first
// docids a full encode would, and update the first chunk's frequencies.
// TestIncrementalPostlistChunking 在增量提交间锁定 libxapian 的块大小规则
// （条目数据达到 2000 字节时刷新一个块）：向倒排表追加时，分割出的块首 docid
// 必须与完整编码相同，并更新第一个块的频率。
func TestIncrementalPostlistChunking(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	add := func(from, to int) {
		for i := from; i <= to; i++ {
			if _, err := db.AddDocument(docRecord{Data: fmt.Sprintf("doc %d", i)}, []termPosting{{Term: "b", Wdf: 1}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	// Each entry is 2 bytes (did delta 0 + wdf 1), so 1001 entries fit in a
	// chunk (1 + 2*1000 = 2001 bytes >= 2000); the next chunks start at
	// dids 1002 and 2003.
	// 每个条目 2 字节（did 增量 0 + wdf 1），因此一个块可容纳 1001 个条目
	// （1 + 2*1000 = 2001 字节 >= 2000）；后续块起始于 did 1002 和 2003。
	add(1, 700)
	add(701, 2000)
	add(2001, 2500)

	v, err := ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	tb, err := OpenTable(dir, Postlist, v.Roots[Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Close()
	var keys []string
	c := tb.Cursor()
	c.Rewind()
	for c.Next() == nil && c.Valid() {
		if k := c.Key(); len(k) > 0 {
			keys = append(keys, string(k))
		}
	}
	want := []string{
		string(PostlistKey("")), string(PostlistChunkKey("", 1002)), string(PostlistChunkKey("", 2003)),
		string(PostlistKey("b")), string(PostlistChunkKey("b", 1002)), string(PostlistChunkKey("b", 2003)),
	}
	sort.Strings(want)
	if len(keys) != len(want) {
		t.Fatalf("postlist keys = %q, want %q", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("postlist keys = %q, want %q", keys, want)
		}
	}
	pl, err := ReadPostingList(tb, "b")
	if err != nil {
		t.Fatal(err)
	}
	if pl.TermFreq != 2500 || pl.CollectionFreq != 2500 || len(pl.Entries) != 2500 {
		t.Fatalf("b: tf=%d cf=%d entries=%d", pl.TermFreq, pl.CollectionFreq, len(pl.Entries))
	}
	if tag, _, _ := tb.Get(PostlistKey("b")); tag == nil || NewReader(tag).Uint() != 2500 {
		t.Fatalf("first chunk termfreq not updated: %x", tag)
	}
	dl, err := ReadPostingList(tb, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(dl.Entries) != 2500 {
		t.Fatalf("doclen list entries = %d", len(dl.Entries))
	}
	db.Close()
}

// TestStagedInputsAreCopied locks the contract that AddDocument and
// ReplaceDocument copy the record and terms they stage: callers (including
// the benchmarks and the main package's wrappers) reuse slices and maps
// between calls.  An aliased terms slice silently mixed documents' terms.
// TestStagedInputsAreCopied 锁定一条契约：AddDocument 和 ReplaceDocument 会复制
// 它们暂存的记录和词项；调用方（包括基准测试和主包的包装器）会在调用之间重用
// 切片和映射。被别名的词项切片会悄悄混入多个文档的词项。
func TestStagedInputsAreCopied(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "db")
	db, err := OpenWritable(dir, Options{Create: true})
	if err != nil {
		t.Fatal(err)
	}
	vals := map[uint32]string{0: "first", 1: "one"}
	terms := []termPosting{{Term: "alpha", Wdf: 2, Pos: []uint32{1, 2}}, {Term: "beta", Wdf: 1}}
	if _, err := db.AddDocument(docRecord{Data: "doc one", Values: vals}, terms); err != nil {
		t.Fatal(err)
	}
	// Mutate everything the caller passed in before committing.
	// 在提交之前修改调用方传入的所有内容。
	vals[0] = "changed"
	vals[2] = "added"
	terms[0].Term = "gamma"
	terms[0].Wdf = 9
	terms[0].Pos[0] = 99
	terms[1].Term = "delta"
	terms = append(terms, termPosting{Term: "epsilon", Wdf: 1})
	if _, err := db.AddDocument(docRecord{Data: "doc two"}, []termPosting{{Term: "zeta", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	d := db.Doc(1)
	if d == nil {
		t.Fatal("doc 1 missing")
	}
	if d.Data != "doc one" {
		t.Errorf("data = %q", d.Data)
	}
	if d.Values[0] != "first" || d.Values[1] != "one" || len(d.Values) != 2 {
		t.Errorf("values = %v", d.Values)
	}
	if d.DocLen != 3 || len(d.Terms) != 2 || d.Terms[0].Term != "alpha" || d.Terms[1].Term != "beta" {
		t.Errorf("terms = %+v (doclen %d)", d.Terms, d.DocLen)
	}
	pos, err := db.Positions(1, "alpha")
	if err != nil || len(pos) != 2 || pos[0] != 1 || pos[1] != 2 {
		t.Errorf("positions = %v, %v", pos, err)
	}
	d2 := db.Doc(2)
	if d2 == nil || d2.Data != "doc two" || len(d2.Terms) != 1 || d2.Terms[0].Term != "zeta" {
		t.Errorf("doc 2 = %+v", d2)
	}
	db.Close()
}
