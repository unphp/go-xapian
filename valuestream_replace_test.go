package xapian

import (
	"fmt"

	"github.com/unphp/go-xapian/glass"
	"path/filepath"
	"strings"
	"testing"
)

// TestValueStreamReplaceAcrossTruncatedSeparator: branch keys are truncated
// to the distinguishing bytes, so a descent can land before a leaf's first
// item while the key sought is in the previous leaf.  GlassCursor::find_entry
// steps back then; the writer's find must too, or a replaced document's old
// value is not found and its chunk rewritten over a new one (duplicate
// entries, "Value stats frequency ... but recounting gives ..." from
// xapian-check).  Docids 256 and 512 (keys ...01 00, ...02 00) sit right
// after such a separator.
func TestValueStreamReplaceAcrossTruncatedSeparator(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "zz-vup")
	db, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	val := strings.Repeat("v", 60)
	newDoc := func(i int) *Document {
		doc, _ := NewDocument()
		_ = doc.AddTerm(fmt.Sprintf("id_%d", i), 1)
		_ = doc.AddTerm(fmt.Sprintf("t%d", i%7), 1)
		for sl := uint32(1); sl <= 7; sl++ {
			_ = doc.AddValue(sl, fmt.Sprintf("%03d%s", i, val))
		}
		return doc
	}
	for i := 1; i <= 600; i++ {
		if _, err := db.AddDocument(newDoc(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for i := 1; i <= 600; i++ {
		db, err := OpenWritableGlass(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ReplaceDocumentByTerm(fmt.Sprintf("id_%d", i), newDoc(i)); err != nil {
			t.Fatal(err)
		}
		if err := db.Commit(); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	v, err := glass.ReadVersionFile(dir)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := glass.OpenTable(dir, glass.Postlist, v.Roots[glass.Postlist], v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	defer pl.Close()
	vl := glass.NewValueList(pl, 2)
	seen := map[uint32]int{}
	n := 0
	for {
		if err := vl.Next(); err != nil {
			t.Fatal(err)
		}
		if vl.AtEnd() {
			break
		}
		seen[vl.GetDocID()]++
		n++
	}
	for d, c := range seen {
		if c > 1 {
			t.Fatalf("docid %d appears %d times in the slot's value stream (%d entries)", d, c, n)
		}
	}
	if n != 600 {
		t.Fatalf("entries=%d, want 600", n)
	}
}
