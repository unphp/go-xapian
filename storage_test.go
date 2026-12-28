package xapian

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
)

func doc(id uint32, data string, values map[ValueSlot]string, docLen uint32) *docRecord {
	return &docRecord{DocID: id, Data: data, Values: values, DocLen: docLen}
}

func assertDoc(t *testing.T, got, want *docRecord) {
	t.Helper()
	if want == nil {
		if got != nil {
			t.Fatalf("expected absent doc, got %+v", got)
		}
		return
	}
	if got == nil {
		t.Fatalf("expected doc %d, got nil", want.DocID)
	}
	if got.DocID != want.DocID || got.Data != want.Data || got.DocLen != want.DocLen {
		t.Fatalf("doc mismatch:\n got %+v\nwant %+v", got, want)
	}
	gotVals := map[ValueSlot]string{}
	for k, v := range got.Values {
		if v != "" {
			gotVals[k] = v
		}
	}
	wantVals := map[ValueSlot]string{}
	for k, v := range want.Values {
		if v != "" {
			wantVals[k] = v
		}
	}
	if !reflect.DeepEqual(gotVals, wantVals) {
		t.Fatalf("doc %d values mismatch: got %v, want %v", want.DocID, gotVals, wantVals)
	}
}

func assertPostings(t *testing.T, got, want []posting) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("postings count mismatch: got %d (%+v), want %d (%+v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i].DocID != want[i].DocID || got[i].Wdf != want[i].Wdf {
			t.Fatalf("posting %d mismatch: got %+v, want %+v", i, got[i], want[i])
		}
		if len(got[i].Pos) != len(want[i].Pos) {
			t.Fatalf("posting %d positions mismatch: got %v, want %v", i, got[i].Pos, want[i].Pos)
		}
		for j := range want[i].Pos {
			if got[i].Pos[j] != want[i].Pos[j] {
				t.Fatalf("posting %d position %d mismatch: got %v, want %v", i, j, got[i].Pos, want[i].Pos)
			}
		}
	}
}

func assertTermInfo(t *testing.T, st storage, term string, wantDocFreq uint32, wantTotalWdf uint64) {
	t.Helper()
	ti, ok := st.TermInfo(term)
	if !ok {
		t.Fatalf("TermInfo(%q): expected present", term)
	}
	if ti.DocFreq != wantDocFreq || ti.TotalWdf != wantTotalWdf {
		t.Fatalf("TermInfo(%q) = {df:%d, wdf:%d}, want {df:%d, wdf:%d}",
			term, ti.DocFreq, ti.TotalWdf, wantDocFreq, wantTotalWdf)
	}
}

func TestOpenModes(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "db")

	// Read-only open of a missing database.
	// 对不存在的数据库做只读打开。
	_, err := openStorage(path, false, dbOpen)
	if !IsTypeError(err, "DatabaseNotFoundError") {
		t.Fatalf("expected DatabaseNotFoundError, got %v", err)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unexpected error text: %v", err)
	}

	// DB_CREATE_OR_OPEN creates a writable database.
	// DB_CREATE_OR_OPEN 创建一个可写数据库。
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatalf("create-or-open failed: %v", err)
	}
	if !writableType(st) {
		t.Fatal("mode 0 should produce a writable handle")
	}
	if st.DocCount() != 0 || st.NextDocID() != 1 || st.TotalDocLen() != 0 || st.AvgDocLen() != 0 {
		t.Fatalf("unexpected empty DB counters: count=%d next=%d len=%d avg=%v",
			st.DocCount(), st.NextDocID(), st.TotalDocLen(), st.AvgDocLen())
	}

	// DB_CREATE on an existing database fails.
	// 在已存在的数据库上使用 DB_CREATE 会失败。
	_, err = openStorage(path, true, dbCreate)
	if !IsTypeError(err, "DatabaseExistsError") {
		t.Fatalf("expected DatabaseExistsError, got %v", err)
	}

	// DB_OPEN opens existing read-only.
	// DB_OPEN 以只读方式打开已有数据库。
	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatalf("read-only open failed: %v", err)
	}
	if _, err := ro.Add(doc(1, "x", nil, 0), nil); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on read-only Add, got %v", err)
	}
	if err := ro.Replace(1, doc(1, "x", nil, 0), nil); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on read-only Replace, got %v", err)
	}
	if err := ro.Delete(1); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on read-only Delete, got %v", err)
	}
	if err := ro.Commit(); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly on read-only Commit, got %v", err)
	}
	_ = ro.Close()

	// Mode 3 enforces read-only even if writable=true was passed.
	// 模式 3 即使传入 writable=true 也强制只读。
	ro2, err := openStorage(path, true, dbOpen)
	if err != nil {
		t.Fatalf("dbOpen with writable=true failed: %v", err)
	}
	if _, err := ro2.Add(doc(1, "x", nil, 0), nil); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("expected ErrReadOnly for mode 3, got %v", err)
	}
	_ = ro2.Close()
	_ = st.Close()

	// Modes 0/2 enforce writable even if writable=false was passed.
	// 模式 0/2 即使传入 writable=false 也强制可写。
	st2, err := openStorage(path, false, dbCreateOrOpen)
	if err != nil {
		t.Fatalf("dbCreateOrOpen with writable=false failed: %v", err)
	}
	if _, err := st2.Add(doc(1, "x", nil, 0), nil); err != nil {
		t.Fatalf("mode 0 should be writable: %v", err)
	}
	_ = st2.Close()

	fresh := filepath.Join(base, "fresh")
	st3, err := openStorage(fresh, false, dbCreate)
	if err != nil {
		t.Fatalf("dbCreate with writable=false failed: %v", err)
	}
	if _, err := st3.Add(doc(1, "x", nil, 0), nil); err != nil {
		t.Fatalf("mode 2 should be writable: %v", err)
	}
	_ = st3.Close()

	// Closed handle errors.
	// 已关闭句柄报错。
	if _, err := st3.GetDoc(1); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed on closed GetDoc, got %v", err)
	}
	if _, err := st3.Add(doc(1, "x", nil, 0), nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed on closed Add, got %v", err)
	}
	if err := st3.Close(); err != nil {
		t.Fatalf("second Close should be a no-op: %v", err)
	}
}

// writableType is a small test helper for *diskStorage.
// writableType 是用于 *diskStorage 的小测试辅助函数。
func writableType(s storage) bool { return s.(*diskStorage).writable }

func TestGlassFormatDetection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "glass")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "iamglass"), []byte("not a glass db"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A directory that claims to be glass is never written to: writable
	// opens refuse it, and a read-only open reports that it is not a valid
	// glass database instead of creating this package's format there.
	// 声称是 glass 的目录绝不会被写入：可写打开会拒绝它，只读打开则报告它
	// 不是一个有效的 glass 数据库，而不会在那里创建本包的格式。
	for _, mode := range []int{dbCreateOrOpen, dbCreate} {
		_, err := openStorage(path, true, mode)
		if !IsTypeError(err, "DatabaseLockError") {
			t.Fatalf("mode %d: expected DatabaseLockError, got %v", mode, err)
		}
	}
	if _, err := openStorage(path, false, dbOpen); err == nil {
		t.Fatal("read-only open of an invalid glass directory should fail")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "iamglass" {
		t.Fatalf("glass database was modified: %v", entries)
	}
}

func TestFlockConflict(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	w1, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatalf("first writable open failed: %v", err)
	}
	w2, err := openStorage(path, true, dbCreateOrOpen)
	if !IsTypeError(err, "DatabaseLockError") {
		t.Fatalf("expected DatabaseLockError on double writable open, got %v", err)
	}
	if w2 != nil {
		_ = w2.Close()
	}
	// A read-only open while a writer holds the lock must not hang or fail;
	// it sees the last committed snapshot.
	// 在写入者持有锁期间进行只读打开不得挂起或失败；它看到最后提交的快照。
	if _, err := w1.Add(doc(0, "pending", nil, 1), nil); err != nil {
		t.Fatal(err)
	}
	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatalf("read-only open while writer active failed: %v", err)
	}
	if ro.DocCount() != 0 {
		t.Fatalf("read-only handle observed uncommitted data: %d", ro.DocCount())
	}
	_ = ro.Close()

	if err := w1.Close(); err != nil {
		t.Fatal(err)
	}
	w3, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatalf("writable open after close failed: %v", err)
	}
	_ = w3.Close()
}

func TestAddCommitReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreate)
	if err != nil {
		t.Fatal(err)
	}

	d1 := doc(0, "hello world", map[ValueSlot]string{0: "sortable\x00binary", 1: "\xff\xfe\x00"}, 7)
	t1 := []termPosting{
		{Term: "hello", Wdf: 2, Pos: []uint32{1, 4}},
		{Term: "world", Wdf: 1, Pos: []uint32{2}},
		{Term: "Z", Wdf: 0}, // boolean term（中文：布尔词项）
	}
	d2 := doc(0, "", map[ValueSlot]string{0: ""}, 3)
	t2 := []termPosting{
		{Term: "hello", Wdf: 3, Pos: []uint32{0, 2, 5}},
		{Term: "Z", Wdf: 0},
	}
	d3 := doc(0, "third", map[ValueSlot]string{2: "v2"}, 1)
	t3 := []termPosting{{Term: "third", Wdf: 1, Pos: []uint32{0}}}

	id1, err := st.Add(d1, t1)
	if err != nil || id1 != 1 {
		t.Fatalf("Add d1 = %d, %v; want 1", id1, err)
	}
	id2, err := st.Add(d2, t2)
	if err != nil || id2 != 2 {
		t.Fatalf("Add d2 = %d, %v; want 2", id2, err)
	}
	id3, err := st.Add(d3, t3)
	if err != nil || id3 != 3 {
		t.Fatalf("Add d3 = %d, %v; want 3", id3, err)
	}

	check := func(s storage, label string) {
		t.Helper()
		if s.DocCount() != 3 || s.NextDocID() != 4 || s.TotalDocLen() != 11 {
			t.Fatalf("%s: counters = count:%d next:%d len:%d, want 3/4/11",
				label, s.DocCount(), s.NextDocID(), s.TotalDocLen())
		}
		if math.Abs(s.AvgDocLen()-11.0/3.0) > 1e-9 {
			t.Fatalf("%s: AvgDocLen = %v, want %v", label, s.AvgDocLen(), 11.0/3.0)
		}
		g1, err := s.GetDoc(1)
		if err != nil {
			t.Fatal(err)
		}
		assertDoc(t, g1, doc(1, "hello world", d1.Values, 7))
		g2, err := s.GetDoc(2)
		if err != nil {
			t.Fatal(err)
		}
		assertDoc(t, g2, doc(2, "", nil, 3))
		g3, err := s.GetDoc(3)
		if err != nil {
			t.Fatal(err)
		}
		assertDoc(t, g3, doc(3, "third", d3.Values, 1))
		g4, err := s.GetDoc(4)
		if err != nil || g4 != nil {
			t.Fatalf("%s: GetDoc(4) = %+v, %v; want nil", label, g4, err)
		}

		pl, err := s.Postings("hello")
		if err != nil {
			t.Fatal(err)
		}
		assertPostings(t, pl, []posting{
			{DocID: 1, Wdf: 2, Pos: []uint32{1, 4}},
			{DocID: 2, Wdf: 3, Pos: []uint32{0, 2, 5}},
		})
		pl, err = s.Postings("Z")
		if err != nil {
			t.Fatal(err)
		}
		assertPostings(t, pl, []posting{{DocID: 1, Wdf: 0}, {DocID: 2, Wdf: 0}})
		pl, err = s.Postings("missing")
		if err != nil || len(pl) != 0 {
			t.Fatalf("%s: Postings(missing) = %+v, %v", label, pl, err)
		}
		assertTermInfo(t, s, "hello", 2, 5)
		assertTermInfo(t, s, "Z", 2, 0)
		assertTermInfo(t, s, "third", 1, 1)
		if _, ok := s.TermInfo("missing"); ok {
			t.Fatalf("%s: TermInfo(missing) should not be found", label)
		}
		wantTerms := []string{"Z", "hello", "third", "world"}
		if got := s.AllTerms(); !reflect.DeepEqual(got, wantTerms) {
			t.Fatalf("%s: AllTerms = %v, want %v", label, got, wantTerms)
		}
	}

	check(st, "pending")
	if err := st.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	check(st, "committed")
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Verify the expected on-disk artefacts exist.
	// 验证预期的磁盘产物存在。
	if _, err := os.Stat(filepath.Join(path, "gx.meta")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, "gx.lock")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, "delta-1.gx")); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"terms", "postings", "docs", "docindex"} {
		if _, err := os.Stat(filepath.Join(path, "gen-0", f)); err != nil {
			t.Fatalf("missing gen-0/%s: %v", f, err)
		}
	}

	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatalf("reopen read-only: %v", err)
	}
	check(ro, "reopened")
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceDeleteCommitReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	id1, _ := st.Add(doc(0, "one", map[ValueSlot]string{0: "1"}, 4), []termPosting{
		{Term: "shared", Wdf: 2, Pos: []uint32{0, 1}},
		{Term: "only1", Wdf: 2, Pos: []uint32{2, 3}},
	})
	id2, _ := st.Add(doc(0, "two", nil, 3), []termPosting{
		{Term: "shared", Wdf: 3, Pos: []uint32{0, 1, 2}},
		{Term: "uid:2", Wdf: 0},
	})
	id3, _ := st.Add(doc(0, "three", nil, 1), []termPosting{
		{Term: "only3", Wdf: 1, Pos: []uint32{0}},
	})
	if id1 != 1 || id2 != 2 || id3 != 3 {
		t.Fatalf("unexpected docids: %d %d %d", id1, id2, id3)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}

	// Replace doc 2 from base segment.
	// 替换基础段中的文档 2。
	err = st.Replace(2, doc(0, "two-new", map[ValueSlot]string{1: "new"}, 5), []termPosting{
		{Term: "newterm", Wdf: 5, Pos: []uint32{0, 1, 2, 3, 4}},
		{Term: "uid:2", Wdf: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.DocCount() != 3 || st.TotalDocLen() != 4+5+1 || st.NextDocID() != 4 {
		t.Fatalf("after replace: count=%d len=%d next=%d", st.DocCount(), st.TotalDocLen(), st.NextDocID())
	}
	g, _ := st.GetDoc(2)
	assertDoc(t, g, doc(2, "two-new", map[ValueSlot]string{1: "new"}, 5))
	pl, _ := st.Postings("shared")
	assertPostings(t, pl, []posting{{DocID: 1, Wdf: 2, Pos: []uint32{0, 1}}})
	assertTermInfo(t, st, "shared", 1, 2)
	assertTermInfo(t, st, "newterm", 1, 5)

	// Replace an arbitrary docID beyond NextDocID (Xapian allows this).
	// 替换一个超出 NextDocID 的任意 docID（Xapian 允许这样做）。
	err = st.Replace(10, doc(0, "ten", nil, 6), []termPosting{
		{Term: "shared", Wdf: 6, Pos: []uint32{0, 1, 2, 3, 4, 5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.DocCount() != 4 || st.NextDocID() != 11 || st.TotalDocLen() != 4+5+1+6 {
		t.Fatalf("after high replace: count=%d len=%d next=%d", st.DocCount(), st.TotalDocLen(), st.NextDocID())
	}

	// Delete doc 1; deleting absent docids is a no-op.
	// 删除文档 1；删除不存在的 docid 是无操作。
	if err := st.Delete(1); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(1); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(999); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(0); err != nil {
		t.Fatal(err)
	}
	if st.DocCount() != 3 || st.TotalDocLen() != 5+1+6 {
		t.Fatalf("after delete: count=%d len=%d", st.DocCount(), st.TotalDocLen())
	}
	g, _ = st.GetDoc(1)
	assertDoc(t, g, nil)
	pl, _ = st.Postings("only1")
	if len(pl) != 0 {
		t.Fatalf("only1 postings should be empty, got %+v", pl)
	}
	if _, ok := st.TermInfo("only1"); ok {
		t.Fatal("deleted term only1 should not have TermInfo")
	}
	assertTermInfo(t, st, "shared", 1, 6)
	terms := st.AllTerms()
	for _, gone := range []string{"only1"} {
		for _, term := range terms {
			if term == gone {
				t.Fatalf("deleted term %q still in AllTerms: %v", gone, terms)
			}
		}
	}

	// DeleteDocumentByTerm-style lookup via Postings.
	// 通过 Postings 进行 DeleteDocumentByTerm 风格的查找。
	pl, err = st.Postings("uid:2")
	if err != nil || len(pl) != 1 || pl[0].DocID != 2 {
		t.Fatalf("Postings(uid:2) = %+v, %v; want single doc 2", pl, err)
	}
	if err := st.Delete(pl[0].DocID); err != nil {
		t.Fatal(err)
	}
	if st.DocCount() != 2 || st.TotalDocLen() != 1+6 {
		t.Fatalf("after delete by term: count=%d len=%d", st.DocCount(), st.TotalDocLen())
	}

	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(s storage) {
		t.Helper()
		if s.DocCount() != 2 || s.NextDocID() != 11 || s.TotalDocLen() != 7 {
			t.Fatalf("counters = %d/%d/%d, want 2/11/7", s.DocCount(), s.NextDocID(), s.TotalDocLen())
		}
		for _, id := range []uint32{1, 2} {
			g, err := s.GetDoc(id)
			if err != nil || g != nil {
				t.Fatalf("GetDoc(%d) = %v, %v; want nil", id, g, err)
			}
		}
		g, _ := s.GetDoc(10)
		assertDoc(t, g, doc(10, "ten", nil, 6))
		pl, _ := s.Postings("shared")
		assertPostings(t, pl, []posting{{DocID: 10, Wdf: 6, Pos: []uint32{0, 1, 2, 3, 4, 5}}})
		assertTermInfo(t, s, "shared", 1, 6)
		if _, ok := s.TermInfo("uid:2"); ok {
			t.Fatal("uid:2 should be gone")
		}
	}
	check(st)
	_ = st.Close()

	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	check(ro)
	_ = ro.Close()

	// Uncommitted changes must not survive Close.
	// 未提交的更改不得在 Close 后保留。
	st, err = openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.Add(doc(0, "uncommitted", nil, 9), []termPosting{{Term: "ghost", Wdf: 9, Pos: []uint32{0}}})
	if err != nil || id != 11 {
		t.Fatalf("Add = %d, %v; want 11", id, err)
	}
	if st.DocCount() != 3 {
		t.Fatalf("pending Add not visible: count=%d", st.DocCount())
	}
	_ = st.Close()
	ro, err = openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	if ro.DocCount() != 2 || ro.NextDocID() != 11 {
		t.Fatalf("uncommitted change leaked: count=%d next=%d", ro.DocCount(), ro.NextDocID())
	}
	g, _ = ro.GetDoc(11)
	assertDoc(t, g, nil)
	if _, ok := ro.TermInfo("ghost"); ok {
		t.Fatal("uncommitted term leaked")
	}
	_ = ro.Close()
}

func TestDocValuesBinarySafe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	bin := string([]byte{0x00, 0xff, 0xfe, 0x01, 0x80, 0x00, 'a', 0x00})
	vals := map[ValueSlot]string{
		0:            bin,
		1:            "plain",
		7:            "\x00",
		100:          strings.Repeat("\x00\xff", 512),
		BadValueSlot: "reserved-slot-value",
	}
	if _, err := st.Add(doc(0, "data\x00binary\xff", vals, 2), nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	g, err := ro.GetDoc(1)
	if err != nil {
		t.Fatal(err)
	}
	assertDoc(t, g, doc(1, "data\x00binary\xff", vals, 2))
	_ = ro.Close()

	// Clearing a value with the empty string.
	// 用空字符串清除一个值。
	st, err = openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	g.Values[0] = ""
	g.Values[100] = ""
	if err := st.Replace(1, g, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	ro, err = openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	g, err = ro.GetDoc(1)
	if err != nil {
		t.Fatal(err)
	}
	want := map[ValueSlot]string{1: "plain", 7: "\x00", BadValueSlot: "reserved-slot-value"}
	assertDoc(t, g, doc(1, "data\x00binary\xff", want, 2))
	if _, ok := g.Values[0]; ok {
		t.Fatal("empty value should be cleared from slot 0")
	}
	_ = ro.Close()
}

func TestPostingsPositionsAndBoolean(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Add(doc(0, "alpha beta alpha", nil, 3), []termPosting{
		{Term: "alpha", Wdf: 2, Pos: []uint32{0, 2}},
		{Term: "beta", Wdf: 1, Pos: []uint32{1}},
		{Term: "flag", Wdf: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Add(doc(0, "beta alpha", nil, 2), []termPosting{
		{Term: "alpha", Wdf: 1, Pos: []uint32{1}},
		{Term: "beta", Wdf: 1, Pos: []uint32{0}},
		{Term: "flag", Wdf: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}

	wantAlpha := []posting{
		{DocID: 1, Wdf: 2, Pos: []uint32{0, 2}},
		{DocID: 2, Wdf: 1, Pos: []uint32{1}},
	}
	pl, err := st.Postings("alpha")
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, pl, wantAlpha)
	assertTermInfo(t, st, "alpha", 2, 3)
	assertTermInfo(t, st, "flag", 2, 0)
	_ = st.Close()

	// Reopen writable: delta replay + new delta appends.
	// 以可写方式重新打开：重放增量并追加新增量。
	st, err = openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	pl, err = st.Postings("alpha")
	if err != nil {
		t.Fatal(err)
	}
	assertPostings(t, pl, wantAlpha)

	// Replace doc 1 with different terms; delta overlay must shadow base postings.
	// 用不同的词项替换文档 1；增量覆盖必须遮蔽基础倒排表。
	err = st.Replace(1, doc(0, "gamma", nil, 1), []termPosting{
		{Term: "gamma", Wdf: 1, Pos: []uint32{0}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pl, _ = st.Postings("alpha")
	assertPostings(t, pl, []posting{{DocID: 2, Wdf: 1, Pos: []uint32{1}}})
	assertTermInfo(t, st, "alpha", 1, 1)
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	pl, _ = ro.Postings("alpha")
	assertPostings(t, pl, []posting{{DocID: 2, Wdf: 1, Pos: []uint32{1}}})
	assertTermInfo(t, ro, "alpha", 1, 1)
	assertTermInfo(t, ro, "flag", 1, 0)
	assertTermInfo(t, ro, "gamma", 1, 1)
	_ = ro.Close()
}

func TestCompaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	ds := st.(*diskStorage)
	ds.compactDeltaCount = 3
	ds.compactDeltaBytes = 1 << 30

	// Commit 1: add 2 docs.
	// 提交 1：添加 2 个文档。
	_, err = st.Add(doc(0, "doc-one", map[ValueSlot]string{0: "v1"}, 3), []termPosting{
		{Term: "common", Wdf: 2, Pos: []uint32{0, 1}},
		{Term: "one", Wdf: 1, Pos: []uint32{2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Add(doc(0, "doc-two", nil, 2), []termPosting{
		{Term: "common", Wdf: 1, Pos: []uint32{0}},
		{Term: "two", Wdf: 1, Pos: []uint32{1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	// Delta-size rotation: force a fresh delta on every commit.
	// 增量大小轮转：每次提交都强制新建增量。
	ds.maxDeltaFileSize = 0

	// Commit 2: replace doc 1 and add doc 3.
	// 提交 2：替换文档 1 并添加文档 3。
	err = st.Replace(1, doc(0, "doc-one-v2", map[ValueSlot]string{0: "v1b"}, 4), []termPosting{
		{Term: "common", Wdf: 3, Pos: []uint32{0, 1, 2}},
		{Term: "one", Wdf: 1, Pos: []uint32{3}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Add(doc(0, "doc-three", nil, 1), []termPosting{
		{Term: "three", Wdf: 1, Pos: []uint32{0}},
		{Term: "flag", Wdf: 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 0 {
		t.Fatalf("unexpected early compaction: generation=%d", ds.meta.Generation)
	}

	// Commit 3: delete doc 2 → 3 deltas → compaction.
	// 提交 3：删除文档 2 → 3 个增量 → 压缩。
	if err := st.Delete(2); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 1 {
		t.Fatalf("expected compaction to generation 1, got %d", ds.meta.Generation)
	}
	if len(ds.meta.Deltas) != 0 {
		t.Fatalf("expected empty deltas after compaction, got %+v", ds.meta.Deltas)
	}
	// The superseded generation and deltas are retired (kept until the next
	// compaction so readers that loaded the previous gx.meta can still open
	// them); gx.meta records them.
	// 被取代的代和增量被标记为退役（保留到下一次压缩，以便加载了先前
	// gx.meta 的读取者仍能打开它们）；gx.meta 会记录它们。
	if ds.meta.RetiredGen != 1 || len(ds.meta.RetiredDeltas) == 0 {
		t.Fatalf("expected generation 0 and its deltas to be retired, got %+v", ds.meta)
	}
	if _, err := os.Stat(filepath.Join(path, "gen-0")); err != nil {
		t.Fatalf("retired generation gen-0 must survive until the next compaction: %v", err)
	}
	retired := 0
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "delta-") {
			retired++
		}
	}
	if retired != len(ds.meta.RetiredDeltas) {
		t.Fatalf("%d delta files on disk, %d retired", retired, len(ds.meta.RetiredDeltas))
	}

	verify := func(s storage) {
		t.Helper()
		if s.DocCount() != 2 || s.NextDocID() != 4 || s.TotalDocLen() != 4+1 {
			t.Fatalf("counters after compaction = %d/%d/%d, want 2/4/5",
				s.DocCount(), s.NextDocID(), s.TotalDocLen())
		}
		g, err := s.GetDoc(1)
		if err != nil {
			t.Fatal(err)
		}
		assertDoc(t, g, doc(1, "doc-one-v2", map[ValueSlot]string{0: "v1b"}, 4))
		g, err = s.GetDoc(2)
		if err != nil || g != nil {
			t.Fatalf("doc 2 should be deleted: %+v, %v", g, err)
		}
		g, err = s.GetDoc(3)
		if err != nil {
			t.Fatal(err)
		}
		assertDoc(t, g, doc(3, "doc-three", nil, 1))
		pl, err := s.Postings("common")
		if err != nil {
			t.Fatal(err)
		}
		assertPostings(t, pl, []posting{{DocID: 1, Wdf: 3, Pos: []uint32{0, 1, 2}}})
		assertTermInfo(t, s, "common", 1, 3)
		assertTermInfo(t, s, "one", 1, 1)
		assertTermInfo(t, s, "three", 1, 1)
		assertTermInfo(t, s, "flag", 1, 0)
		if _, ok := s.TermInfo("two"); ok {
			t.Fatal("term 'two' should be gone after deleting doc 2")
		}
		wantTerms := []string{"common", "flag", "one", "three"}
		if got := s.AllTerms(); !reflect.DeepEqual(got, wantTerms) {
			t.Fatalf("AllTerms = %v, want %v", got, wantTerms)
		}
	}
	verify(st)
	_ = st.Close()

	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	verify(ro)
	_ = ro.Close()

	// Byte threshold compaction: next commit should compact into gen-2.
	// 字节阈值压缩：下一次提交应压缩到 gen-2。
	st, err = openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	ds = st.(*diskStorage)
	ds.compactDeltaCount = 100
	ds.compactDeltaBytes = 1 // force compaction on the next commit（中文：强制在下一次提交时压缩）
	_, err = st.Add(doc(0, "post-compaction", nil, 2), []termPosting{
		{Term: "fresh", Wdf: 2, Pos: []uint32{0, 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 2 || len(ds.meta.Deltas) != 0 {
		t.Fatalf("expected byte-triggered compaction to gen 2, got gen=%d deltas=%v",
			ds.meta.Generation, ds.meta.Deltas)
	}
	if ds.meta.RetiredGen != 2 {
		t.Fatalf("expected generation 1 to be retired until the next compaction, got %+v", ds.meta)
	}
	_ = st.Close()

	ro, err = openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	assertTermInfo(t, ro, "fresh", 1, 2)
	assertTermInfo(t, ro, "common", 1, 3)
	if ro.DocCount() != 3 || ro.TotalDocLen() != 7 {
		t.Fatalf("counters = %d/%d, want 3/7", ro.DocCount(), ro.TotalDocLen())
	}
	_ = ro.Close()

	// Further writes after compaction (fresh delta on top of gen-2).
	// 压缩后的进一步写入（在 gen-2 之上新建增量）。
	st, err = openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Replace(3, doc(0, "doc-three-v2", nil, 3), []termPosting{
		{Term: "three", Wdf: 2, Pos: []uint32{0, 1}},
		{Term: "fresh", Wdf: 1, Pos: []uint32{2}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Delete(1); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	ro, err = openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	if ro.DocCount() != 2 || ro.TotalDocLen() != 5 || ro.NextDocID() != 5 {
		t.Fatalf("post-compaction counters = %d/%d/%d, want 2/5/5",
			ro.DocCount(), ro.TotalDocLen(), ro.NextDocID())
	}
	assertTermInfo(t, ro, "fresh", 2, 3)
	assertTermInfo(t, ro, "three", 1, 2)
	if _, ok := ro.TermInfo("one"); ok {
		t.Fatal("term 'one' should be gone after deleting doc 1")
	}
	_ = ro.Close()
}

func TestConcurrentReaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	for i := uint32(1); i <= 20; i++ {
		data := fmt.Sprintf("doc-%d", i)
		_, err := st.Add(doc(0, data, map[ValueSlot]string{0: data}, 2), []termPosting{
			{Term: "common", Wdf: 1, Pos: []uint32{0}},
			{Term: data, Wdf: 1, Pos: []uint32{1}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}

	const goroutines = 8
	const iterations = 200
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines*iterations)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				id := uint32(1 + j%20)
				rec, err := st.GetDoc(id)
				if err != nil {
					errCh <- err
					return
				}
				if rec == nil || rec.DocID != id || rec.Data != fmt.Sprintf("doc-%d", id) {
					errCh <- fmt.Errorf("bad doc %d: %+v", id, rec)
					return
				}
				pl, err := st.Postings("common")
				if err != nil || len(pl) != 20 {
					errCh <- fmt.Errorf("bad postings: %v, %v", pl, err)
					return
				}
				if ti, ok := st.TermInfo("common"); !ok || ti.DocFreq != 20 || ti.TotalWdf != 20 {
					errCh <- fmt.Errorf("bad TermInfo: %+v, %v", ti, ok)
					return
				}
				_ = st.AllTerms()
				if st.DocCount() != 20 || st.NextDocID() != 21 || st.TotalDocLen() != 40 {
					errCh <- fmt.Errorf("bad counters")
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	_ = st.Close()
}

func TestCorruptData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Add(doc(0, "hello", nil, 1), []termPosting{{Term: "hello", Wdf: 1, Pos: []uint32{0}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	metaPath := filepath.Join(path, "gx.meta")
	orig, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the CRC footer.
	// 破坏 CRC 尾部。
	bad := append([]byte(nil), orig...)
	bad[len(bad)-1] ^= 0xff
	if err := os.WriteFile(metaPath, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = openStorage(path, false, dbOpen)
	if !IsTypeError(err, "SerialisationError") && !IsTypeError(err, "DatabaseError") {
		t.Fatalf("expected corruption error for bad meta CRC, got %v", err)
	}

	// Restore meta, then corrupt the delta payload CRC.
	// 恢复 meta，然后破坏增量负载的 CRC。
	if err := os.WriteFile(metaPath, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	deltaPath := filepath.Join(path, "delta-1.gx")
	d, err := os.ReadFile(deltaPath)
	if err != nil {
		t.Fatal(err)
	}
	n := binary.LittleEndian.Uint32(d[:4])
	crcOff := 4 + int(n) - 1
	d[crcOff] ^= 0x01
	if err := os.WriteFile(deltaPath, d, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = openStorage(path, false, dbOpen)
	if !IsTypeError(err, "SerialisationError") && !IsTypeError(err, "DatabaseError") {
		t.Fatalf("expected corruption error for bad delta CRC, got %v", err)
	}

	// Also verify a clean reopen works after restoration.
	// 还要验证恢复后可以干净地重新打开。
	_ = os.WriteFile(deltaPath, d[:4], 0o644) // intentionally truncated（中文：故意截断）
	// Verify meta CRC of original file matches helper expectations.
	// 验证原始文件的 meta CRC 与辅助函数的预期一致。
	if crc32.ChecksumIEEE(orig[12:len(orig)-4]) != binary.LittleEndian.Uint32(orig[len(orig)-4:]) {
		t.Fatal("meta CRC helper check failed")
	}
}

func TestDeltaRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreateOrOpen)
	if err != nil {
		t.Fatal(err)
	}
	ds := st.(*diskStorage)
	ds.maxDeltaFileSize = 0 // always start a fresh delta file（中文：总是新建增量文件）
	for i := 0; i < 5; i++ {
		if _, err := st.Add(doc(0, fmt.Sprintf("d%d", i), nil, 1), []termPosting{
			{Term: fmt.Sprintf("t%d", i), Wdf: 1, Pos: []uint32{0}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if len(ds.meta.Deltas) != 5 || ds.meta.NextDeltaID != 6 {
		t.Fatalf("expected 5 deltas and nextDeltaID 6, got %+v / %d", ds.meta.Deltas, ds.meta.NextDeltaID)
	}
	_ = st.Close()

	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	if ro.DocCount() != 5 || ro.TotalDocLen() != 5 {
		t.Fatalf("reopened counters = %d/%d, want 5/5", ro.DocCount(), ro.TotalDocLen())
	}
	terms := ro.AllTerms()
	want := []string{"t0", "t1", "t2", "t3", "t4"}
	sort.Strings(want)
	if !reflect.DeepEqual(terms, want) {
		t.Fatalf("AllTerms = %v, want %v", terms, want)
	}
	_ = ro.Close()
}

// openExtraStorage opens the pure-Go database and returns the concrete
// *diskStorage, which implements extraStorage.
// openExtraStorage 打开纯 Go 数据库并返回实现了 extraStorage 的具体类型
// *diskStorage。
func openExtraStorage(t *testing.T, path string, writable bool, mode int) *diskStorage {
	t.Helper()
	st, err := openStorage(path, writable, mode)
	if err != nil {
		t.Fatal(err)
	}
	ds, ok := st.(*diskStorage)
	if !ok {
		t.Fatalf("storage is %T, want *diskStorage", st)
	}
	return ds
}

func assertSpellingsEqual(t *testing.T, st extraStorage, want []spellingEntry) {
	t.Helper()
	got := st.Spellings()
	if len(got) != len(want) {
		t.Fatalf("Spellings = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Word != want[i].Word || got[i].Freq != want[i].Freq {
			t.Fatalf("Spellings = %+v, want %+v", got, want)
		}
	}
}

func assertSynonymsEqual(t *testing.T, st extraStorage, term string, want []string) {
	t.Helper()
	got := st.Synonyms(term)
	if len(got) != len(want) {
		t.Fatalf("Synonyms(%q) = %v, want %v", term, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Synonyms(%q) = %v, want %v", term, got, want)
		}
	}
}

func assertSynonymKeysEqual(t *testing.T, st extraStorage, want []string) {
	t.Helper()
	got := st.SynonymKeys()
	if len(got) != len(want) {
		t.Fatalf("SynonymKeys = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SynonymKeys = %v, want %v", got, want)
		}
	}
}

func TestSpellingAddReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)

	if err := ds.AddSpelling("", 5); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("zero", 0); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("beta", 2); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("alpha", 3); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("alpha", 2); err != nil {
		t.Fatal(err)
	}

	// Pending frequencies are immediately visible to reads on this handle.
	// 待提交的频率在此句柄上的读取中立即可见。
	if got := ds.SpellingFreq("alpha"); got != 5 {
		t.Fatalf("SpellingFreq(alpha) = %d, want 5", got)
	}
	if got := ds.SpellingFreq("beta"); got != 2 {
		t.Fatalf("SpellingFreq(beta) = %d, want 2", got)
	}
	if got := ds.SpellingFreq("zero"); got != 0 {
		t.Fatalf("SpellingFreq(zero) = %d, want 0", got)
	}
	if got := ds.SpellingFreq("missing"); got != 0 {
		t.Fatalf("SpellingFreq(missing) = %d, want 0", got)
	}
	assertSpellingsEqual(t, ds, []spellingEntry{{Word: "alpha", Freq: 5}, {Word: "beta", Freq: 2}})

	// A separate read-only handle sees only committed state: nothing yet.
	// 独立的只读句柄只看到已提交状态：此时尚无内容。
	ro := openExtraStorage(t, path, false, dbOpen)
	assertSpellingsEqual(t, ro, nil)
	if err := ro.AddSpelling("alpha", 1); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AddSpelling on read-only handle = %v, want ErrReadOnly", err)
	}
	if _, err := ro.RemoveSpelling("alpha", 1); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("RemoveSpelling on read-only handle = %v, want ErrReadOnly", err)
	}
	if err := ro.AddSynonym("term", "syn"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AddSynonym on read-only handle = %v, want ErrReadOnly", err)
	}
	if err := ro.RemoveSynonym("term", "syn"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("RemoveSynonym on read-only handle = %v, want ErrReadOnly", err)
	}
	if err := ro.ClearSynonyms("term"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("ClearSynonyms on read-only handle = %v, want ErrReadOnly", err)
	}
	_ = ro.Close()

	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(ds.pendingOps) != 0 || len(ds.pendingSpelling) != 0 || len(ds.pendingSynOps) != 0 {
		t.Fatalf("pending state not cleared after commit: ops=%d spelling=%v syn=%v",
			len(ds.pendingOps), ds.pendingSpelling, ds.pendingSynOps)
	}
	assertSpellingsEqual(t, ds, []spellingEntry{{Word: "alpha", Freq: 5}, {Word: "beta", Freq: 2}})
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen read-only: the committed delta is replayed.
	// 以只读方式重新打开：重放已提交的增量。
	ro = openExtraStorage(t, path, false, dbOpen)
	if got := ro.SpellingFreq("alpha"); got != 5 {
		t.Fatalf("reopened SpellingFreq(alpha) = %d, want 5", got)
	}
	if got := ro.SpellingFreq("beta"); got != 2 {
		t.Fatalf("reopened SpellingFreq(beta) = %d, want 2", got)
	}
	assertSpellingsEqual(t, ro, []spellingEntry{{Word: "alpha", Freq: 5}, {Word: "beta", Freq: 2}})
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveSpellingUnusedFreq(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)

	if err := ds.AddSpelling("word", 10); err != nil {
		t.Fatal(err)
	}
	// Partial removal: no unused frequency.
	// 部分移除：没有未使用的频率。
	if unused, err := ds.RemoveSpelling("word", 4); err != nil || unused != 0 {
		t.Fatalf("RemoveSpelling(4) = (%d, %v), want (0, nil)", unused, err)
	}
	if got := ds.SpellingFreq("word"); got != 6 {
		t.Fatalf("SpellingFreq after partial removal = %d, want 6", got)
	}
	// Removing more than the current frequency reports the excess as unused,
	// applies only what exists, and deletes the entry.
	// 移除超过当前频率的数量时，会把超出部分作为未使用频率报告，只应用实际
	// 存在的部分，并删除该条目。
	if unused, err := ds.RemoveSpelling("word", 10); err != nil || unused != 4 {
		t.Fatalf("RemoveSpelling(10) = (%d, %v), want (4, nil)", unused, err)
	}
	if got := ds.SpellingFreq("word"); got != 0 {
		t.Fatalf("SpellingFreq after full removal = %d, want 0", got)
	}
	// Removing an absent word reports all of freqdec as unused.
	// 移除不存在的词会把 freqdec 全部作为未使用频率报告。
	if unused, err := ds.RemoveSpelling("absent", 7); err != nil || unused != 7 {
		t.Fatalf("RemoveSpelling(absent) = (%d, %v), want (7, nil)", unused, err)
	}
	// Re-adding and removing within the same transaction works.
	// 在同一事务内重新添加再移除可以正常工作。
	if err := ds.AddSpelling("word", 5); err != nil {
		t.Fatal(err)
	}
	if unused, err := ds.RemoveSpelling("word", 5); err != nil || unused != 0 {
		t.Fatalf("RemoveSpelling readded = (%d, %v), want (0, nil)", unused, err)
	}
	assertSpellingsEqual(t, ds, nil)

	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	assertSpellingsEqual(t, ds, nil)
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	// Repeat the unused-frequency checks against committed (base/delta) state.
	// 针对已提交（基础/增量）状态重复未使用频率检查。
	ds = openExtraStorage(t, path, true, dbCreateOrOpen)
	if err := ds.AddSpelling("persist", 3); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if unused, err := ds.RemoveSpelling("persist", 5); err != nil || unused != 2 {
		t.Fatalf("committed RemoveSpelling(5) = (%d, %v), want (2, nil)", unused, err)
	}
	if got := ds.SpellingFreq("persist"); got != 0 {
		t.Fatalf("SpellingFreq after committed removal = %d, want 0", got)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	ro := openExtraStorage(t, path, false, dbOpen)
	assertSpellingsEqual(t, ro, nil)
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSynonymAddRemoveClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)

	// Empty terms/synonyms are no-ops.
	// 空的 term/同义词是无操作。
	if err := ds.AddSynonym("", "x"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("x", ""); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("color", "colour"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("color", "hue"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("color", "hue"); err != nil { // duplicate（中文：重复项）
		t.Fatal(err)
	}
	if err := ds.AddSynonym("size", "size"); err != nil {
		t.Fatal(err)
	}
	assertSynonymsEqual(t, ds, "color", []string{"colour", "hue"})
	assertSynonymsEqual(t, ds, "missing", nil)
	assertSynonymKeysEqual(t, ds, []string{"color", "size"})

	// Remove is idempotent.
	// 移除是幂等的。
	if err := ds.RemoveSynonym("color", "hue"); err != nil {
		t.Fatal(err)
	}
	if err := ds.RemoveSynonym("color", "hue"); err != nil {
		t.Fatal(err)
	}
	assertSynonymsEqual(t, ds, "color", []string{"colour"})
	assertSynonymKeysEqual(t, ds, []string{"color", "size"})

	// Clearing an unknown term changes nothing.
	// 清除未知词项不改变任何内容。
	if err := ds.ClearSynonyms("unknown"); err != nil {
		t.Fatal(err)
	}
	assertSynonymKeysEqual(t, ds, []string{"color", "size"})
	// Clear then re-add in the same pending transaction.
	// 在同一待提交事务中先清除再重新添加。
	if err := ds.ClearSynonyms("color"); err != nil {
		t.Fatal(err)
	}
	assertSynonymsEqual(t, ds, "color", nil)
	assertSynonymKeysEqual(t, ds, []string{"size"})
	if err := ds.AddSynonym("color", "tone"); err != nil {
		t.Fatal(err)
	}
	assertSynonymsEqual(t, ds, "color", []string{"tone"})
	assertSynonymKeysEqual(t, ds, []string{"color", "size"})

	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	// Committed removal/clear semantics.
	// 已提交的移除/清除语义。
	if err := ds.RemoveSynonym("size", "size"); err != nil {
		t.Fatal(err)
	}
	if err := ds.ClearSynonyms("color"); err != nil {
		t.Fatal(err)
	}
	assertSynonymKeysEqual(t, ds, nil)
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen read-only: removal and clear were replayed.
	// 以只读方式重新打开：重放了移除和清除操作。
	ro := openExtraStorage(t, path, false, dbOpen)
	assertSynonymKeysEqual(t, ro, nil)
	assertSynonymsEqual(t, ro, "color", nil)
	assertSynonymsEqual(t, ro, "size", nil)
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}

	// Add synonyms again and verify they persist through Close/Open.
	// 再次添加同义词，并验证它们能跨 Close/Open 持久化。
	ds = openExtraStorage(t, path, true, dbCreateOrOpen)
	if err := ds.AddSynonym("term", "syn1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("term", "syn2"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	ro = openExtraStorage(t, path, false, dbOpen)
	if err := ro.AddSynonym("term", "syn3"); !errors.Is(err, ErrReadOnly) {
		t.Fatalf("AddSynonym on read-only handle = %v, want ErrReadOnly", err)
	}
	assertSynonymsEqual(t, ro, "term", []string{"syn1", "syn2"})
	assertSynonymKeysEqual(t, ro, []string{"term"})
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestPendingExtrasDiscardedWithoutCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)
	if err := ds.AddSpelling("pending", 4); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("term", "syn"); err != nil {
		t.Fatal(err)
	}
	// Visible on the writing handle before Commit.
	// 在 Commit 之前于写入句柄上可见。
	if got := ds.SpellingFreq("pending"); got != 4 {
		t.Fatalf("SpellingFreq(pending) = %d, want 4", got)
	}
	assertSynonymsEqual(t, ds, "term", []string{"syn"})
	// Close without Commit: the staged extras must disappear.
	// 不提交就 Close：暂存的附加数据必须消失。
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	ro := openExtraStorage(t, path, false, dbOpen)
	assertSpellingsEqual(t, ro, nil)
	assertSynonymKeysEqual(t, ro, nil)
	if got := ro.SpellingFreq("pending"); got != 0 {
		t.Fatalf("reopened SpellingFreq(pending) = %d, want 0", got)
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExtraCompactionAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)
	ds.compactDeltaCount = 3
	ds.compactDeltaBytes = 1 << 30
	ds.maxDeltaFileSize = 0 // force a fresh delta file on every commit（中文：每次提交都强制新建增量文件）

	// Commit 1.
	// 提交 1。
	if _, err := ds.Add(doc(0, "doc-one", nil, 1), []termPosting{{Term: "one", Wdf: 1, Pos: []uint32{0}}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("alpha", 3); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("beta", 2); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("alpha", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 0 {
		t.Fatalf("unexpected early compaction: generation=%d", ds.meta.Generation)
	}

	// Commit 2.
	// 提交 2。
	if err := ds.AddSpelling("alpha", 4); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.RemoveSpelling("beta", 1); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("alpha", "a2"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("beta", "b1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 0 {
		t.Fatalf("unexpected early compaction: generation=%d", ds.meta.Generation)
	}

	// Commit 3: third delta triggers compaction into generation 1.
	// 提交 3：第三个增量触发压缩到代 1。
	if err := ds.RemoveSynonym("alpha", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("gamma", 6); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.RemoveSpelling("gamma", 2); err != nil {
		t.Fatal(err)
	}
	if err := ds.ClearSynonyms("beta"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 1 || len(ds.meta.Deltas) != 0 {
		t.Fatalf("expected compaction to generation 1 with no deltas, got gen=%d deltas=%v",
			ds.meta.Generation, ds.meta.Deltas)
	}
	if len(ds.pendingOps) != 0 || len(ds.pendingSpelling) != 0 || len(ds.pendingSynOps) != 0 {
		t.Fatalf("pending state not cleared after compaction: ops=%d spelling=%v syn=%v",
			len(ds.pendingOps), ds.pendingSpelling, ds.pendingSynOps)
	}
	assertSpellingsEqual(t, ds, []spellingEntry{
		{Word: "alpha", Freq: 7},
		{Word: "beta", Freq: 1},
		{Word: "gamma", Freq: 4},
	})
	assertSynonymsEqual(t, ds, "alpha", []string{"a2"})
	assertSynonymsEqual(t, ds, "beta", nil)
	assertSynonymKeysEqual(t, ds, []string{"alpha"})

	// Commits 4-6: replay a delta after compaction, then compact again into
	// generation 2.
	// 提交 4-6：压缩后重放一个增量，然后再次压缩到代 2。
	if err := ds.AddSpelling("alpha", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.RemoveSpelling("beta", 1); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("alpha", "a3"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(ds.meta.Deltas) != 1 || len(ds.meta.Deltas[0].Name) == 0 {
		t.Fatalf("expected one delta after compaction, got %v", ds.meta.Deltas)
	}
	if err := ds.AddSpelling("gamma", 2); err != nil {
		t.Fatal(err)
	}
	if err := ds.RemoveSynonym("alpha", "a2"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("delta", "d1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("alpha", "a4"); err != nil {
		t.Fatal(err)
	}
	if _, err := ds.RemoveSpelling("gamma", 3); err != nil {
		t.Fatal(err)
	}
	if err := ds.ClearSynonyms("alpha"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 2 || len(ds.meta.Deltas) != 0 {
		t.Fatalf("expected second compaction to generation 2, got gen=%d deltas=%v",
			ds.meta.Generation, ds.meta.Deltas)
	}
	assertSpellingsEqual(t, ds, []spellingEntry{
		{Word: "alpha", Freq: 8},
		{Word: "gamma", Freq: 3},
	})
	assertSynonymsEqual(t, ds, "alpha", nil)
	assertSynonymsEqual(t, ds, "delta", []string{"d1"})
	assertSynonymKeysEqual(t, ds, []string{"delta"})
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	// Both base generation files exist after compaction.
	// 压缩后两个基础代文件都存在。
	for _, name := range []string{"spelling", "synonyms"} {
		if _, err := os.Stat(filepath.Join(path, "gen-2", name)); err != nil {
			t.Fatalf("missing gen-2/%s after compaction: %v", name, err)
		}
	}

	// Reopen read-only and verify the compacted base plus delta replay.
	// 以只读方式重新打开，验证压缩后的基础数据加增量重放。
	ro := openExtraStorage(t, path, false, dbOpen)
	assertSpellingsEqual(t, ro, []spellingEntry{
		{Word: "alpha", Freq: 8},
		{Word: "gamma", Freq: 3},
	})
	assertSynonymsEqual(t, ro, "alpha", nil)
	assertSynonymsEqual(t, ro, "delta", []string{"d1"})
	assertSynonymKeysEqual(t, ro, []string{"delta"})
	if ro.DocCount() != 1 || ro.NextDocID() != 2 || ro.TotalDocLen() != 1 {
		t.Fatalf("document counters after compaction = %d/%d/%d, want 1/2/1",
			ro.DocCount(), ro.NextDocID(), ro.TotalDocLen())
	}
	g, err := ro.GetDoc(1)
	if err != nil {
		t.Fatal(err)
	}
	assertDoc(t, g, doc(1, "doc-one", nil, 1))
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOldFormatWithoutExtraFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)
	if _, err := ds.Add(doc(0, "doc", nil, 1), []termPosting{{Term: "doc", Wdf: 1, Pos: []uint32{0}}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	// Simulate a generation written by an older engine that had no extras.
	// 模拟由没有附加数据的旧引擎写出的代。
	for _, name := range []string{"spelling", "synonyms"} {
		if err := os.Remove(filepath.Join(path, "gen-0", name)); err != nil {
			t.Fatalf("remove gen-0/%s: %v", name, err)
		}
	}
	ro := openExtraStorage(t, path, false, dbOpen)
	assertSpellingsEqual(t, ro, nil)
	assertSynonymKeysEqual(t, ro, nil)
	if got := ro.SpellingFreq("doc"); got != 0 {
		t.Fatalf("SpellingFreq on old-format database = %d, want 0", got)
	}
	assertSynonymsEqual(t, ro, "doc", nil)
	if ro.DocCount() != 1 {
		t.Fatalf("DocCount = %d, want 1", ro.DocCount())
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentExtraReaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	ds := openExtraStorage(t, path, true, dbCreateOrOpen)
	if err := ds.AddSpelling("alpha", 5); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSpelling("beta", 2); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("alpha", "a1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("alpha", "a2"); err != nil {
		t.Fatal(err)
	}
	if err := ds.AddSynonym("beta", "b1"); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit(); err != nil {
		t.Fatal(err)
	}

	const goroutines = 8
	const iterations = 200
	var wg sync.WaitGroup
	errCh := make(chan error, goroutines*iterations)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				if got := ds.SpellingFreq("alpha"); got != 5 {
					errCh <- fmt.Errorf("SpellingFreq(alpha) = %d, want 5", got)
					return
				}
				sp := ds.Spellings()
				if len(sp) != 2 || sp[0].Word != "alpha" || sp[0].Freq != 5 ||
					sp[1].Word != "beta" || sp[1].Freq != 2 {
					errCh <- fmt.Errorf("Spellings = %+v", sp)
					return
				}
				syn := ds.Synonyms("alpha")
				if len(syn) != 2 || syn[0] != "a1" || syn[1] != "a2" {
					errCh <- fmt.Errorf("Synonyms(alpha) = %v", syn)
					return
				}
				keys := ds.SynonymKeys()
				if len(keys) != 2 || keys[0] != "alpha" || keys[1] != "beta" {
					errCh <- fmt.Errorf("SynonymKeys = %v", keys)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestCompactionRetiresPreviousGeneration checks the two-step cleanup: a
// compaction keeps the superseded generation and deltas on disk (retired,
// recorded in gx.meta) so a reader that loaded the previous gx.meta can
// still open them; the next compaction removes them.
// TestCompactionRetiresPreviousGeneration 检查两步清理：一次压缩会把被取代的
// 代和增量留在磁盘上（退役，记录在 gx.meta 中），以便加载了先前 gx.meta 的
// 读取者仍能打开它们；下一次压缩会移除它们。
func TestCompactionRetiresPreviousGeneration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreate)
	if err != nil {
		t.Fatal(err)
	}
	ds := st.(*diskStorage)
	ds.compactDeltaCount = 1 // compact on every commit（中文：每次提交都压缩）
	if _, err := st.Add(doc(0, "one", nil, 1), []termPosting{{Term: "one", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 1 || ds.meta.RetiredGen != 1 || len(ds.meta.RetiredDeltas) != 1 {
		t.Fatalf("first compaction: %+v", ds.meta)
	}
	if _, err := os.Stat(filepath.Join(path, "gen-0")); err != nil {
		t.Fatalf("retired gen-0 must still exist: %v", err)
	}
	oldDelta := ds.meta.RetiredDeltas[0].Name
	if _, err := os.Stat(filepath.Join(path, oldDelta)); err != nil {
		t.Fatalf("retired delta must still exist: %v", err)
	}
	if _, err := st.Add(doc(0, "two", nil, 1), []termPosting{{Term: "two", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if ds.meta.Generation != 2 || ds.meta.RetiredGen != 2 {
		t.Fatalf("second compaction: %+v", ds.meta)
	}
	if _, err := os.Stat(filepath.Join(path, "gen-0")); !os.IsNotExist(err) {
		t.Fatalf("gen-0 must be gone after the second compaction: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, oldDelta)); !os.IsNotExist(err) {
		t.Fatalf("%s must be gone after the second compaction: %v", oldDelta, err)
	}
	if _, err := os.Stat(filepath.Join(path, "gen-1")); err != nil {
		t.Fatalf("gen-1 is now the retired generation and must exist: %v", err)
	}
	_ = st.Close()
}

// TestOrphanDeltaDoesNotBlockCommit: a delta file left by a crashed commit
// (present on disk but not referenced by gx.meta) must be reused, not make
// every later commit fail.
// TestOrphanDeltaDoesNotBlockCommit：崩溃的提交留下的增量文件（在磁盘上存在
// 但未被 gx.meta 引用）必须被复用，而不是让之后的每次提交都失败。
func TestOrphanDeltaDoesNotBlockCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreate)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "delta-1.gx"), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Add(doc(0, "one", nil, 1), []termPosting{{Term: "one", Wdf: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := st.Commit(); err != nil {
		t.Fatalf("commit must recover from an orphan delta: %v", err)
	}
	_ = st.Close()
	ro, err := openStorage(path, false, dbOpen)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if ro.DocCount() != 1 {
		t.Fatalf("doccount = %d, want 1", ro.DocCount())
	}
}

// TestDocIDOverflowRejected: docid MaxUint32 would overflow NextDocID.
// TestDocIDOverflowRejected：docid MaxUint32 会使 NextDocID 溢出。
func TestDocIDOverflowRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db")
	st, err := openStorage(path, true, dbCreate)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Replace(math.MaxUint32, doc(0, "x", nil, 1), []termPosting{{Term: "x", Wdf: 1}}); !IsTypeError(err, "DatabaseError") {
		t.Fatalf("Replace(MaxUint32) error = %v, want DatabaseError", err)
	}
	id, err := st.Add(doc(0, "y", nil, 1), []termPosting{{Term: "y", Wdf: 1}})
	if err != nil || id != 1 {
		t.Fatalf("Add after rejected replace = %d, %v", id, err)
	}
}
