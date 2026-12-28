package glass

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckCleanDatabases verifies that databases written by this package
// (including one with many replacements on a level-3 B-tree) pass Check.
// TestCheckCleanDatabases 验证本包写出的数据库（包括一个进行了大量替换、层级为 3 的 B 树数据库）都能通过 Check。
func TestCheckCleanDatabases(t *testing.T) {
	for _, bs := range []int{2048, 8192} {
		dir := filepath.Join(t.TempDir(), "clean.glass")
		db, err := OpenWritable(dir, Options{Create: true, BlockSize: bs})
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 1500; i++ {
			terms := []termPosting{{Term: "common", Wdf: 1, Pos: []uint32{1, 3}}}
			for j := 0; j < i%5; j++ {
				terms = append(terms, termPosting{Term: strings.Repeat("t", 1+i%7) + string(rune('a'+j)), Wdf: uint32(1 + j), Pos: []uint32{uint32(j + 1)}})
			}
			if _, err := db.AddDocument(docRecord{Data: "doc", Values: map[uint32]string{0: "v", 3: "x"}}, terms); err != nil {
				t.Fatal(err)
			}
			if i%3 == 0 {
				db.AddSpelling("word"+string(rune('a'+i%26)), 1)
			}
			if i%200 == 0 {
				if err := db.Commit(); err != nil {
					t.Fatal(err)
				}
			}
		}
		db.AddSynonym("common", "shared")
		db.SetMetadata("k", "v")
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
		// Replacements and deletions on the committed tree.
		// 在已提交的树上进行替换和删除。
		for id := uint32(1); id <= 1500; id += 7 {
			rec := docRecord{Data: "replaced", Values: map[uint32]string{0: "w"}}
			terms := []termPosting{{Term: "fresh", Wdf: 2, Pos: []uint32{2}}, {Term: "common", Wdf: 1}}
			if err := db.ReplaceDocument(id, rec, terms); err != nil {
				t.Fatal(err)
			}
		}
		for id := uint32(5); id <= 1500; id += 11 {
			if err := db.DeleteDocument(id); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
		db.Close()
		var report strings.Builder
		if n, err := Check(dir, &CheckOptions{Verbose: true, Out: &report}); err != nil || n != 0 {
			kinds := map[string]int{}
			for _, l := range strings.Split(report.String(), "\n") {
				if strings.HasPrefix(l, "error: ") {
					kinds[strings.SplitN(l, ":", 3)[1]]++
				}
			}
			t.Fatalf("block size %d: %d errors, %v; first lines:\n%s", bs, n, err, strings.Join(head(strings.Split(report.String(), "\n"), 12), "\n"))
		}
		if !strings.Contains(report.String(), "No errors found") {
			t.Fatalf("report: %s", report.String())
		}
	}
}

// TestCheckDetectsCorruption flips bytes in each table file of a clean
// database and expects Check to report problems rather than panic.
// TestCheckDetectsCorruption 翻转一个干净数据库中每个表文件的字节，并期望 Check 报告问题而不是 panic。
func TestCheckDetectsCorruption(t *testing.T) {
	clean := filepath.Join(t.TempDir(), "clean.glass")
	db, err := OpenWritable(clean, Options{Create: true, BlockSize: 2048})
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 400; i++ {
		rec := DocRecord{Data: "some document data that is long enough", Values: map[uint32]string{0: "group"}}
		terms := []TermPosting{{Term: "common", Wdf: 1, Pos: []uint32{1}}, {Term: "other", Wdf: 1}}
		if _, err := db.AddDocument(rec, terms); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for _, table := range []string{"postlist", "termlist", "docdata", "position"} {
		dir := filepath.Join(t.TempDir(), "broken.glass")
		if err := copyDir(clean, dir); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, table+".glass")
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		// Corrupt the item area of the root block: a byte outside every
		// item's used range (or in a free block) is invisible to any checker,
		// so try the eighth points and require at least one to be reported.
		// 破坏根块的数据项区域：位于所有数据项已用范围之外（或空闲块中）的字节对任何检查器都不可见，因此尝试八个八分点，并要求至少有一个被报告。
		detected := 0
		var report strings.Builder
		for _, frac := range []int{1, 2, 3, 5, 6, 7} {
			d := append([]byte(nil), data...)
			i := len(d) * frac / 8
			d[i] ^= 0x5a
			d[i+1] ^= 0xa5
			if err := os.WriteFile(file, d, 0o644); err != nil {
				t.Fatal(err)
			}
			report.Reset()
			n, err := Check(dir, &CheckOptions{Out: &report})
			if err != nil {
				t.Fatalf("%s: Check error: %v", table, err)
			}
			if n != 0 {
				detected++
				break
			}
		}
		if detected == 0 {
			t.Fatalf("%s: corruption not detected\n%s", table, report.String())
		}
	}
	// Truncating a table file must be reported, not crash the checker.
	// 截断表文件必须被报告出来，而不能让检查器崩溃。
	dir := filepath.Join(t.TempDir(), "truncated.glass")
	if err := copyDir(clean, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "termlist.glass"), 3000); err != nil {
		t.Fatal(err)
	}
	if n, err := Check(dir, nil); err != nil || n == 0 {
		t.Fatalf("truncated termlist: %d errors, %v", n, err)
	}
}

func copyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

func head(ls []string, n int) []string {
	if len(ls) > n {
		return ls[:n]
	}
	return ls
}
