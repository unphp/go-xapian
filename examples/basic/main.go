// Command basic indexes a tiny corpus into a temporary Xapian database and
// runs a few representative queries, printing ranked results.
// basic 命令将一个小型语料库索引到临时 Xapian 数据库，
// 并运行若干有代表性的查询，打印排序后的结果。
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/unphp/go-xapian"
)

func index(doc *xapian.Document, data string, terms ...string) {
	if err := doc.SetData(data); err != nil {
		log.Fatal(err)
	}
	for _, t := range terms {
		if err := doc.AddTerm(t, 1); err != nil {
			log.Fatal(err)
		}
	}
}

func main() {
	dir, err := os.MkdirTemp("", "go-xapian-demo-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dbPath := filepath.Join(dir, "demo.db")

	db, err := xapian.OpenWritable(dbPath)
	if err != nil {
		log.Fatalf("open: %v", err)
	}
	fmt.Printf("indexing into %s (Xapian %s)\n\n", dbPath, xapian.Version())

	corpus := []struct {
		title string
		body  string
		terms []string
	}{
		{"Getting started with Go and Xapian", "Learn how to build full text search into your golang services using the xapian library through cgo bindings.", []string{"golang", "xapian", "search", "cgo", "tutorial"}},
		{"Xapian architecture overview", "Xapian is a probabilistic information retrieval library featuring BM25 style weighting, stemming and spelling suggestions.", []string{"xapian", "architecture", "bm25", "weighting", "retrieval"}},
		{"Why not Elasticsearch?", "For embedded use cases a lightweight C++ engine beats running a JVM cluster; compare trade-offs here.", []string{"elasticsearch", "embedded", "comparison", "jvm"}},
		{"Chinese full text search", "CJK text works well with n-gram parsing flags such as FlagCjkNgram when indexing Chinese documents.", []string{"chinese", "cjk", "ngram", "search"}},
	}
	for i, c := range corpus {
		doc, err := xapian.NewDocument()
		if err != nil {
			log.Fatal(err)
		}
		index(doc, fmt.Sprintf("%d. %s — %s", i+1, c.title, c.body), c.terms...)
		if err := doc.AddValue(0, c.title); err != nil { // slot 0: title (values are strings in Xapian 2.x)（中文：槽位 0 存放标题（Xapian 2.x 中的值都是字符串））
			log.Fatal(err)
		}
		id, err := db.AddDocument(doc)
		if err != nil {
			log.Fatal(err)
		}
		doc.Close()
		fmt.Printf("indexed doc %d (id=%d): %s\n", i+1, id, c.title)
	}
	if err := db.Commit(); err != nil {
		log.Fatal(err)
	}
	n, _ := db.DocCount()
	fmt.Printf("\ncommitted; database now holds %d documents\n", n)
	db.Close()

	// --- search phase: fresh read-only handle, like a separate process -----
	// --- 搜索阶段：全新只读句柄，如同独立进程 -----
	rdb, err := xapian.Open(dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer rdb.Close()
	qp, err := xapian.NewQueryParser()
	if err != nil {
		log.Fatal(err)
	}
	defer qp.Close()
	if err := qp.SetDatabase(rdb); err != nil {
		log.Fatal(err)
	}
	enq, err := xapian.NewEnquire(rdb)
	if err != nil {
		log.Fatal(err)
	}
	defer enq.Close()

	run := func(title string, qs string, flags ...xapian.QueryParserFlag) {
		q, err := qp.Parse(qs, flags...)
		if err != nil {
			fmt.Printf("\n== %s ==\nparse error: %v\n", title, err)
			return
		}
		defer q.Close()
		if err := enq.SetQuery(q); err != nil {
			log.Fatal(err)
		}
		ms, err := enq.GetMSet(0, 5)
		if err != nil {
			log.Fatal(err)
		}
		defer ms.Close()
		fmt.Printf("\n== %s ==\nquery: %q — %d hit(s)\n", title, qs, ms.Len())
		for i := 0; i < ms.Len(); i++ {
			r, err := ms.Item(i)
			if err != nil {
				log.Fatal(err)
			}
			d, err := ms.Document(i)
			if err != nil {
				log.Fatal(err)
			}
			data, _ := d.Data()
			d.Close()
			fmt.Printf("  #%d docid=%-3d weight=%.4f  %s\n", i+1, r.DocID, r.Weight, data)
		}
	}

	run("default OR relevance ranking", "xapian search")
	run("boolean AND NOT", "xapian NOT elasticsearch")
	run("wildcard + fuzzy (needs matching flags)", "searc? ~golang", xapian.FlagDefault|xapian.FlagWildcardMulti|xapian.FlagWildcardSingle|xapian.FlagFuzzy)
}
