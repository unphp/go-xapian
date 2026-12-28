// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Original implementation; not a port of a libxapian source file.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 原始实现；并非对 libxapian 源文件的移植。

package xapian

import (
	"path/filepath"
	"testing"
)

// TestGlassMatchSpyFacetsAndFetch checks a match spy on a read-only glass
// database: the spy must see lazy values (ValueCountMatchSpy reads them via
// Document.Value) and the documents must still be fetchable after the match
// (the cached doclength postlist is not released by EndMatch).
// TestGlassMatchSpyFacetsAndFetch 检查只读 glass 库上的 match spy：spy 必须
// 能看到惰性值（ValueCountMatchSpy 通过 Document.Value 读取），并且匹配结束后
// 文档仍可读取（缓存的文档长度倒排表不会被 EndMatch 释放）。
func TestGlassMatchSpyFacetsAndFetch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spy.glass")
	wdb, err := OpenWritableGlass(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"alpha one", "beta two"} {
		doc, err := NewDocument()
		if err != nil {
			t.Fatal(err)
		}
		if err := doc.AddTerm("common", 1); err != nil {
			t.Fatal(err)
		}
		if err := doc.SetData(title); err != nil {
			t.Fatal(err)
		}
		if err := doc.AddValue(1, title); err != nil {
			t.Fatal(err)
		}
		if _, err := wdb.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
		doc.Close()
	}
	if err := wdb.Commit(); err != nil {
		t.Fatal(err)
	}
	wdb.Close()

	rdb, err := OpenGlass(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()

	qp, err := NewQueryParser()
	if err != nil {
		t.Fatal(err)
	}
	defer qp.Close()
	q, err := qp.Parse("common")
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()

	enq, err := NewEnquire(rdb)
	if err != nil {
		t.Fatal(err)
	}
	defer enq.Close()
	if err := enq.SetQuery(q); err != nil {
		t.Fatal(err)
	}
	spy := NewValueCountMatchSpy(1)
	if err := enq.AddMatchSpy(spy); err != nil {
		t.Fatal(err)
	}
	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer ms.Close()

	if spy.Total() != 2 {
		t.Fatalf("spy total = %d, want 2", spy.Total())
	}
	facets := spy.TopValues(10)
	if len(facets) != 2 || facets[0].Value != "alpha one" || facets[1].Value != "beta two" {
		t.Fatalf("facets = %+v, want alpha one and beta two", facets)
	}
	if got := spy.Values(); len(got) != 2 {
		t.Fatalf("values = %+v, want 2 entries", got)
	}

	for i := 0; i < ms.Len(); i++ {
		r, err := ms.Item(i)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := rdb.GetDocument(r.DocID)
		if err != nil {
			t.Fatalf("GetDocument(%d) after match: %v", r.DocID, err)
		}
		value, err := doc.Value(1)
		doc.Close()
		if err != nil || value == "" {
			t.Fatalf("Document(%d).Value(1) = %q, %v", r.DocID, value, err)
		}
		hit, err := ms.Document(i)
		if err != nil {
			t.Fatalf("MSet.Document(%d) after match: %v", i, err)
		}
		hit.Close()
	}
}
