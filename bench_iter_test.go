package xapian

import "testing"

// BenchmarkAndRareCommon: "rare AND common" where common matches 90% of the
// documents (60 hits) — the iterator path drives from the rare list and skips through
// the common list instead of materialising and binary-searching it.
// BenchmarkAndRareCommon："rare AND common"，其中 common 匹配 90% 的文档
// （60 个命中）——迭代器路径从 rare 列表驱动，并在 common 列表中跳跃前进，
// 而不是将其整体物化再做二分查找。
func BenchmarkAndRareCommon(b *testing.B) {
	for _, backend := range []string{"glass", "own"} {
		b.Run(backend, func(b *testing.B) {
			var db *Database
			var err error
			path := b.TempDir() + "/and"
			if backend == "glass" {
				db, err = OpenWritableGlass(path + ".glass")
				path += ".glass"
			} else {
				db, err = OpenWritable(path + ".db")
				path += ".db"
			}
			if err != nil {
				b.Fatal(err)
			}
			for i := 1; i <= 60000; i++ {
				doc, _ := NewDocument()
				// common: 90% of the documents; rare documents always also
				// carry common (60 of them), so the AND has 60 hits.
				// common：90% 的文档；rare 文档始终也带有 common（共 60 个），
				// 所以 AND 有 60 个命中。
				if i%10 != 0 || i%1000 == 0 {
					doc.AddTerm("common", 1)
				}
				if i%1000 == 0 {
					doc.AddTerm("rare", 1)
				}
				if i%7 == 0 {
					doc.AddTerm("other", 1)
				}
				if _, err := db.AddDocument(doc); err != nil {
					b.Fatal(err)
				}
			}
			if err := db.Commit(); err != nil {
				b.Fatal(err)
			}
			db.Close()
			// Production queries run on read-only handles.
			// 生产查询运行在只读句柄上。
			if backend == "glass" {
				db, err = OpenGlass(path)
			} else {
				db, err = Open(path)
			}
			if err != nil {
				b.Fatal(err)
			}
			qp, _ := NewQueryParser()
			q, _ := qp.Parse("rare AND common", FlagBoolean)
			for _, mode := range []string{"materialised", "iterators"} {
				b.Run(mode, func(b *testing.B) {
					lazyAndIterators = mode == "iterators"
					defer func() { lazyAndIterators = false }()
					for i := 0; i < b.N; i++ {
						var st storage = db.st
						e := &Enquire{db: &Database{st: st}}
						e.SetQuery(q)
						ms, err := e.GetMSet(0, 100)
						if err != nil || ms.Len() != 60 {
							b.Fatalf("len=%d err=%v", ms.Len(), err)
						}
					}
				})
			}
			db.Close()
		})
	}
}
