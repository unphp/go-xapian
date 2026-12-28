package xapian

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/unphp/go-xapian/glass"
)

// TestGlassWritableKeepsChangesets exposes changeset retention through the
// public API: OpenWritableGlass keeps changesets so the database can serve
// replication clients incrementally.
// TestGlassWritableKeepsChangesets 通过公开 API 暴露变更集保留行为：OpenWritableGlass 会保留变更集，使数据库能够向复制客户端增量提供服务。
func TestGlassWritableKeepsChangesets(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "glass")
	db, err := CreateGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	doc, _ := NewDocument()
	doc.AddTerm("a", 1)
	_, _ = db.AddDocument(doc)
	db.Commit()
	// No changesets by default.
	// 默认不保留变更集。
	if _, err := os.Stat(filepath.Join(dir, "changes0")); !os.IsNotExist(err) {
		t.Fatalf("changes0 should not exist by default: %v", err)
	}
	db.Close()
	w, err := OpenWritableGlass(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetMaxChangesets(10); err != nil {
		t.Fatal(err)
	}
	doc2, _ := NewDocument()
	doc2.AddTerm("b", 1)
	w.AddDocument(doc2)
	w.Commit()
	w.Close()
	if _, err := os.Stat(filepath.Join(dir, "changes1")); err != nil {
		t.Fatalf("changeset not written after enabling retention: %v", err)
	}
}

// TestGlassReadErrorMapping checks that a reclaimed block becomes
// DatabaseModifiedError and other glass read errors stay DatabaseCorruptError.
// TestGlassReadErrorMapping 检查：被回收的块会变成 DatabaseModifiedError，其他 glass 读错误仍保持 DatabaseCorruptError。
func TestGlassReadErrorMapping(t *testing.T) {
	if err := glassReadError(nil); err != nil {
		t.Fatalf("nil error mapped to %v", err)
	}
	if err := glassReadError(glass.ErrDatabaseModified); !IsTypeError(err, "DatabaseModifiedError") {
		t.Fatalf("ErrDatabaseModified mapped to %v", err)
	}
	if err := glassReadError(os.ErrNotExist); !IsTypeError(err, "DatabaseCorruptError") {
		t.Fatalf("a plain error mapped to %v", err)
	}
}
