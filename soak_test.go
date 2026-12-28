package xapian

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/unphp/go-xapian/glass"
)

// soakWords is the small deterministic vocabulary of the soak corpus.
// soakWords 是 soak 语料库使用的小型确定性词表。
var soakWords = []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta", "eta", "theta"}

// soakValue is a value long enough that a slot's value stream spans many
// chunks (CHUNK_SIZE_THRESHOLD is 2000 bytes) and changes every round, so the
// rewrite path has to delete old chunk entries.
// soakValue 生成的值足够长，使一个槽位的值流跨越多块（CHUNK_SIZE_THRESHOLD 为
// 2000 字节），并且每轮都会变化，因此重写路径必须删除旧的块条目。
func soakValue(round, i int) string {
	return fmt.Sprintf("r%03d-d%06d-%s", round, i, strings.Repeat("v", 48))
}

// soakDocument builds the document written for doc i in rewrite round round.
// Every round changes the data, the values and part of the term set, so
// replace-by-term exercises termlist/posting/value/docdata rewriting; the
// "id_<i>" term is the unique term the replace is keyed on.
// soakDocument 构造重写轮次 round 中为文档 i 写入的文档。每轮都会改变数据、值
// 以及词集合的一部分，因此按词替换会覆盖词表/倒排/值/文档数据的重写；
// "id_<i>" 词是替换所依据的唯一词。
func soakDocument(round, i int) (*Document, error) {
	doc, err := NewDocument()
	if err != nil {
		return nil, err
	}
	if err := doc.SetData(fmt.Sprintf("doc=%d round=%d", i, round)); err != nil {
		doc.Close()
		return nil, err
	}
	if err := doc.AddTerm(fmt.Sprintf("id_%d", i), 1); err != nil {
		doc.Close()
		return nil, err
	}
	if err := doc.AddTerm("common", 1); err != nil {
		doc.Close()
		return nil, err
	}
	for k := 0; k < 2; k++ {
		term := soakWords[(i+round+k)%len(soakWords)]
		if err := doc.AddTerm(term, uint32(1+k)); err != nil {
			doc.Close()
			return nil, err
		}
	}
	for slot := uint32(1); slot <= 3; slot++ {
		if err := doc.AddValue(slot, soakValue(round+int(slot), i)); err != nil {
			doc.Close()
			return nil, err
		}
	}
	return doc, nil
}

// nativeXapianCheck locates libxapian's own xapian-check when the
// verification tree is present next to this checkout (the test runs from the
// repository root).  XAPIAN_NATIVE_CHECK overrides the path.  Without the
// tool the test still runs its internal checks and says so.
// nativeXapianCheck 在验证树位于本检出目录旁边时找到 libxapian 自带的
// xapian-check（测试从仓库根目录运行）。XAPIAN_NATIVE_CHECK 可覆盖该路径。
// 没有该工具时，测试仍会执行内部检查并给出提示。
func nativeXapianCheck() string {
	if p := os.Getenv("XAPIAN_NATIVE_CHECK"); p != "" {
		return p
	}
	for _, p := range []string{
		filepath.Join("..", "xapian-verify", "native-tools", "xapian-check"),
		filepath.Join("..", "..", "xapian-verify", "native-tools", "xapian-check"),
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// soakCheck validates the database after one write round: the internal
// glass.Check, libxapian's xapian-check when available, the value streams
// (no duplicate docids, exactly one entry per document) and the documents'
// data and values.
// soakCheck 在一轮写入之后校验数据库：内部的 glass.Check、可用时 libxapian 的
// xapian-check、值流（不出现重复 docid，每个文档恰好一个条目）以及文档的数据和值。
func soakCheck(t *testing.T, dir string, nDocs, round int) {
	t.Helper()
	if problems, err := glass.Check(dir, nil); err != nil {
		t.Fatalf("glass.Check: %v", err)
	} else if problems != 0 {
		t.Fatalf("glass.Check found %d problems after round %d", problems, round)
	}
	if check := nativeXapianCheck(); check != "" {
		out, err := exec.Command(check, dir).CombinedOutput()
		if err != nil {
			t.Fatalf("native xapian-check failed after round %d: %v\n%s", round, err, out)
		}
		if !strings.Contains(string(out), "No errors found") {
			t.Fatalf("native xapian-check after round %d:\n%s", round, out)
		}
	} else if round == 0 {
		t.Log("libxapian xapian-check not found (set XAPIAN_NATIVE_CHECK); using glass.Check only")
	}
	v, err := glass.ReadVersionFile(dir)
	if err != nil {
		t.Fatalf("ReadVersionFile: %v", err)
	}
	tbl, err := glass.OpenTable(dir, glass.Postlist, v.Roots[glass.Postlist], v.Revision)
	if err != nil {
		t.Fatalf("OpenTable: %v", err)
	}
	for slot := uint32(1); slot <= 3; slot++ {
		vl := glass.NewValueList(tbl, slot)
		seen := make(map[uint32]int, nDocs)
		count := 0
		for {
			if err := vl.Next(); err != nil {
				tbl.Close()
				t.Fatalf("value stream slot %d after round %d: %v", slot, round, err)
			}
			if vl.AtEnd() {
				break
			}
			seen[vl.GetDocID()]++
			count++
		}
		if count != nDocs {
			tbl.Close()
			t.Fatalf("slot %d: %d stream entries after round %d, want %d", slot, count, round, nDocs)
		}
		for did, c := range seen {
			if c > 1 {
				tbl.Close()
				t.Fatalf("slot %d: docid %d appears %d times after round %d", slot, did, c, round)
			}
		}
	}
	tbl.Close()
	db, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after round %d: %v", round, err)
	}
	defer db.Close()
	if n, err := db.DocCount(); err != nil || int(n) != nDocs {
		t.Fatalf("DocCount after round %d: %d (%v), want %d", round, n, err, nDocs)
	}
	for _, i := range []int{1, 2, nDocs / 2, nDocs} {
		doc, err := db.GetDocument(uint(i))
		if err != nil {
			t.Fatalf("GetDocument(%d) after round %d: %v", i, round, err)
		}
		data, err := doc.Data()
		if err != nil {
			doc.Close()
			t.Fatalf("Data(%d): %v", i, err)
		}
		if want := fmt.Sprintf("doc=%d round=%d", i, round); data != want {
			doc.Close()
			t.Fatalf("document %d data after round %d = %q, want %q", i, round, data, want)
		}
		for slot := uint32(1); slot <= 3; slot++ {
			got, err := doc.Value(slot)
			if err != nil {
				doc.Close()
				t.Fatalf("Value(%d,%d): %v", i, slot, err)
			}
			if want := soakValue(round+int(slot), i); got != want {
				doc.Close()
				t.Fatalf("document %d value slot %d after round %d = %q, want %q", i, slot, round, got, want)
			}
		}
		doc.Close()
	}
	// Matching against the concurrently rewritten database must work and find
	// the documents the round's term set contains.
	// 针对同时被重写的数据库进行匹配必须能正常工作，并找到该轮词集合包含的文档。
	qp, err := NewQueryParser()
	if err != nil {
		t.Fatal(err)
	}
	defer qp.Close()
	if err := qp.SetDatabase(db); err != nil {
		t.Fatal(err)
	}
	q, err := qp.Parse("common")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	enq, err := NewEnquire(db)
	if err != nil {
		t.Fatal(err)
	}
	defer enq.Close()
	if err := enq.SetQuery(q); err != nil {
		t.Fatal(err)
	}
	ms, err := enq.GetMSet(0, 5)
	if err != nil {
		t.Fatalf("GetMSet after round %d: %v", round, err)
	}
	defer ms.Close()
	if ms.Len() != 5 {
		t.Fatalf("query common after round %d: Len=%d, want 5", round, ms.Len())
	}
}

// TestWriteRewriteSoakWithConcurrentReads rewrites the whole corpus several
// times (replace-by-term in batches, one open/commit/close per batch) while
// reader goroutines keep opening their own handles and searching, and
// validates the database after every round with glass.Check and libxapian's
// xapian-check.
//
// The corpus is large enough (300 documents) for the slot value streams to
// span many chunks and for docids to cross the truncated branch separator at
// 256 — the shapes whose rewrite path produced duplicate value entries before
// Writer.findEntry learned find_entry's step back.
//
// XAPIAN_SOAK_DOCS / XAPIAN_SOAK_ROUNDS / XAPIAN_SOAK_READERS scale it up
// for longer soak runs; XAPIAN_NATIVE_CHECK names the native xapian-check.
// TestWriteRewriteSoakWithConcurrentReads 在读取 goroutine 持续打开各自的句柄并
// 搜索的同时，多次重写整个语料库（按词批量替换，每批一次 open/commit/close），
// 并在每一轮之后用 glass.Check 和 libxapian 的 xapian-check 校验数据库。
//
// 语料库足够大（300 个文档），使各槽位的值流跨越多个块，docid 也会越过 256 处的
// 截断分支分隔符——在 Writer.findEntry 学会 find_entry 的回退步进之前，正是这些
// 形态的重写路径会产生重复的值条目。
//
// XAPIAN_SOAK_DOCS / XAPIAN_SOAK_ROUNDS / XAPIAN_SOAK_READERS 可放大规模以进行
// 更长的 soak 运行；XAPIAN_NATIVE_CHECK 指定原生 xapian-check 的路径。
func TestWriteRewriteSoakWithConcurrentReads(t *testing.T) {
	if testing.Short() {
		t.Skip("soak test skipped with -short")
	}
	nDocs := 300
	if v := os.Getenv("XAPIAN_SOAK_DOCS"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &nDocs); err != nil || nDocs < 10 {
			t.Fatalf("bad XAPIAN_SOAK_DOCS %q", v)
		}
	}
	rounds := 2 // rewrite passes; the corpus is written 1 + rounds times（中文：重写遍数；语料库总共被写入 1 + rounds 次）
	if v := os.Getenv("XAPIAN_SOAK_ROUNDS"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &rounds); err != nil || rounds < 1 {
			t.Fatalf("bad XAPIAN_SOAK_ROUNDS %q", v)
		}
	}
	nReaders := 4
	if v := os.Getenv("XAPIAN_SOAK_READERS"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &nReaders); err != nil || nReaders < 1 {
			t.Fatalf("bad XAPIAN_SOAK_READERS %q", v)
		}
	}
	// One commit per batch of documents in the rewrite rounds.  A reader
	// handle that a writer overtakes by two revisions can see a block that
	// was reclaimed and reused (libxapian reports DatabaseCorruptError there
	// too); batching keeps the window between commits far wider than a
	// reader's query, so a reader never gets that stale except through a
	// multi-second pause.
	// 重写轮次中每批文档提交一次。被写者拉开两个修订号的读取句柄可能看到已被回收并
	// 复用的块（libxapian 在那里也会报告 DatabaseCorruptError）；分批使两次提交之间的
	// 窗口远大于一次读取查询，因此除非暂停数秒，读者不会遇到这种过期情况。
	batch := 20
	if v := os.Getenv("XAPIAN_SOAK_BATCH"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &batch); err != nil || batch < 1 {
			t.Fatalf("bad XAPIAN_SOAK_BATCH %q", v)
		}
	}
	dir := filepath.Join(t.TempDir(), "soak.glass")
	start := time.Now()

	// Round -1: the initial corpus.  One writable handle per document, as the
	// consumer's indexer does.
	// 第 -1 轮：初始语料库。与消费者的索引器一样，每个文档使用一个可写句柄。
	for i := 1; i <= nDocs; i++ {
		db, err := OpenWritableGlass(dir)
		if err != nil {
			t.Fatalf("OpenWritableGlass: %v", err)
		}
		doc, err := soakDocument(-1, i)
		if err != nil {
			db.Close()
			t.Fatalf("soakDocument: %v", err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			doc.Close()
			db.Close()
			t.Fatalf("AddDocument(%d): %v", i, err)
		}
		if err := db.Commit(); err != nil {
			doc.Close()
			db.Close()
			t.Fatalf("Commit(%d): %v", i, err)
		}
		doc.Close()
		db.Close()
	}
	soakCheck(t, dir, nDocs, -1)

	// Concurrent readers: each iteration is one request's pattern — open a
	// read-only handle, parse, match, read a result document, close.  A
	// database revision change made under us surfaces as
	// DatabaseModifiedError (libxapian's contract: reopen and retry), which
	// the readers retry; any other error fails the test.
	// 并发读取者：每次迭代是一次请求的模式——打开只读句柄、解析、匹配、读取结果
	// 文档、关闭。在我们操作期间发生的数据库修订号变化会表现为
	// DatabaseModifiedError（libxapian 的约定：重新打开并重试），读者会重试它；
	// 其他任何错误都会使测试失败。
	stop := make(chan struct{})
	errs := make(chan error, nReaders)
	var reads, retries int64
	var wg sync.WaitGroup
	queries := []struct {
		text  string
		flags []QueryParserFlag
	}{
		{text: "common"},
		{text: "alpha OR beta"},
		{text: "gam*", flags: []QueryParserFlag{FlagWildcard}},
		{text: "id_7"},
	}
	for r := 0; r < nReaders; r++ {
		wg.Add(1)
		go func(r int) {
			defer wg.Done()
			attempt := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				attempt++
				qq := queries[(r+attempt)%len(queries)]
				err := func() error {
					db, err := Open(dir)
					if err != nil {
						return err
					}
					defer db.Close()
					qp, err := NewQueryParser()
					if err != nil {
						return err
					}
					defer qp.Close()
					if err := qp.SetDatabase(db); err != nil {
						return err
					}
					q, err := qp.Parse(qq.text, qq.flags...)
					if err != nil {
						return err
					}
					defer q.Close()
					enq, err := NewEnquire(db)
					if err != nil {
						return err
					}
					defer enq.Close()
					if err := enq.SetQuery(q); err != nil {
						return err
					}
					ms, err := enq.GetMSet(0, 5)
					if err != nil {
						return err
					}
					defer ms.Close()
					if ms.Len() > 5 {
						return fmt.Errorf("Len=%d > 5", ms.Len())
					}
					if ms.Len() > 0 {
						res, err := ms.Item(0)
						if err != nil {
							return err
						}
						if res.DocID == 0 {
							return fmt.Errorf("result with docid 0")
						}
						doc, err := ms.Document(0)
						if err != nil {
							return err
						}
						if _, err := doc.Data(); err != nil {
							doc.Close()
							return err
						}
						doc.Close()
					}
					return nil
				}()
				if err != nil {
					if IsTypeError(err, "DatabaseModifiedError") {
						atomic.AddInt64(&retries, 1)
						continue
					}
					select {
					case errs <- fmt.Errorf("reader %d: %w", r, err):
					default:
					}
					return
				}
				atomic.AddInt64(&reads, 1)
			}
		}(r)
	}

	// Rewrite rounds: every document is replaced by term in batches (one
	// open → replacements → commit → close per batch); readers run
	// throughout.
	// 重写轮次：每个文档都按词批量替换（每批一次 open → 替换 → 提交 → 关闭）；
	// 读取者全程运行。
	for round := 0; round < rounds; round++ {
		for start := 1; start <= nDocs; start += batch {
			end := start + batch - 1
			if end > nDocs {
				end = nDocs
			}
			db, err := OpenWritableGlass(dir)
			if err != nil {
				t.Fatalf("OpenWritableGlass (round %d): %v", round, err)
			}
			for i := start; i <= end; i++ {
				doc, err := soakDocument(round, i)
				if err != nil {
					db.Close()
					t.Fatalf("soakDocument: %v", err)
				}
				docID, err := db.ReplaceDocumentByTerm(fmt.Sprintf("id_%d", i), doc)
				if err != nil {
					doc.Close()
					db.Close()
					t.Fatalf("ReplaceDocumentByTerm(%d, round %d): %v", i, round, err)
				}
				if docID != uint(i) {
					doc.Close()
					db.Close()
					t.Fatalf("ReplaceDocumentByTerm(%d, round %d) = docid %d, want %d", i, round, docID, i)
				}
				doc.Close()
			}
			if err := db.Commit(); err != nil {
				db.Close()
				t.Fatalf("Commit(batch %d..%d, round %d): %v", start, end, round, err)
			}
			db.Close()
		}
		soakCheck(t, dir, nDocs, round)
	}

	close(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if reads == 0 {
		t.Fatal("readers completed no reads")
	}
	t.Logf("soak: %d docs, %d rewrite rounds, %d readers: %d reads, %d DatabaseModifiedError retries, %v",
		nDocs, rounds, nReaders, reads, retries, time.Since(start).Round(time.Millisecond))
}
