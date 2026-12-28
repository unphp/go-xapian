package xapian

import (
	"fmt"
	"math/rand"
	"testing"
)

// benchWideOR builds a 30k-document glass database with skewed term
// frequencies and measures a 3-term OR of frequent terms (top 10).
// benchWideOR 构建一个含 3 万篇文档、词频分布偏斜的 glass 数据库，
// 并测量三个高频词的 OR 查询（取前 10 条）的耗时。
func benchWideOR(b *testing.B) {
	dir := b.TempDir() + "/wide.glass"
	db, err := OpenWritableGlass(dir)
	if err != nil {
		b.Fatal(err)
	}
	rnd := rand.New(rand.NewSource(3))
	for i := 1; i <= 30000; i++ {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		tg.SetDocument(doc)
		text := ""
		for j := 0; j < 12; j++ {
			var w string
			switch rnd.Intn(10) {
			case 0, 1, 2:
				w = "common"
			case 3, 4:
				w = "frequent"
			case 5, 6:
				w = "popular"
			default:
				w = fmt.Sprintf("rare%d", rnd.Intn(400))
			}
			text += w + " "
		}
		tg.IndexText(text, 1)
		doc.AddValue(0, fmt.Sprintf("%c", 'a'+rnd.Intn(8)))
		if _, err := db.AddDocument(doc); err != nil {
			b.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		b.Fatal(err)
	}
	db.Close()
	ro, err := OpenGlass(dir)
	if err != nil {
		b.Fatal(err)
	}
	defer ro.Close()
	qp, _ := NewQueryParser()
	q, _ := qp.Parse("common OR frequent OR popular", FlagBoolean)
	for _, pruning := range []bool{false, true} {
		b.Run(fmt.Sprintf("pruning=%v", pruning), func(b *testing.B) {
			enq0, _ := NewEnquire(ro)
			_ = enq0
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				enq, _ := NewEnquire(ro)
				enq.SetTopKPruning(pruning)
				enq.SetQuery(q)
				ms, err := enq.GetMSet(0, 10)
				if err != nil || ms.Len() != 10 {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkWideOR(b *testing.B) { benchWideOR(b) }
