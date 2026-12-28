package xapian

import (
	"strings"
	"testing"
)

// Golden vectors produced with OpenCC 1.1.9 (`opencc -c t2s`); the full-width
// line is our own extension (OpenCC leaves it alone).
// 基准向量由 OpenCC 1.1.9（`opencc -c t2s`）生成；其中全角一行是我们自己的
// 扩展（OpenCC 不会处理它）。
func TestChineseNormaliserGolden(t *testing.T) {
	for _, c := range [][2]string{
		{"繁體中文", "繁体中文"},
		{"臺灣繁體軟體開發", "台湾繁体软体开发"},
		{"電腦與互聯網", "电脑与互联网"},
		{"簡體与繁體混用 Running", "简体与繁体混用 Running"},
		{"龍鳳龜齡鶴壽", "龙凤龟龄鹤寿"},
		{"香港嘅天氣好熱", "香港嘅天气好热"},
		{"歡迎來到本店選購商品", "欢迎来到本店选购商品"},
		{"晶瑩剔透的水晶飾品", "晶莹剔透的水晶饰品"},
		{"週邊商品：鍵盤、滑鼠、螢幕", "周边商品:键盘、滑鼠、萤幕"},
		{"ＡＢＣ１２３　ｘａｐｉａｎ", "ABC123 xapian"},
	} {
		if got := normalizeChinese(c[0]); got != c[1] {
			t.Errorf("normalize(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	// Latin words and already-simplified text are untouched, and the result is
	// stable (idempotent).
	// 拉丁词与已是简体的文本保持不变，且结果稳定（幂等）。
	for _, s := range []string{"Running quickly", "简体中文", "x86_64 3.14", ""} {
		if got := normalizeChinese(s); got != s {
			t.Errorf("normalize(%q) = %q, want unchanged", s, got)
		}
	}
	if normalizeChinese("ＸＡＰＩＡＮ") != "XAPIAN" {
		t.Fatal("full-width capitals")
	}
	stem, err := NewStem("chinese")
	if err != nil {
		t.Fatal(err)
	}
	if got := stem.stem("簡體"); got != "简体" {
		t.Fatalf("Stem(\"chinese\").stem = %q", got)
	}
	// Unknown languages still fail like libxapian.
	// 未知语言仍会像 libxapian 一样失败。
	if _, err := NewStem("klingon"); !IsTypeError(err, "InvalidArgumentError") {
		t.Fatalf("NewStem(klingon) = %v, want InvalidArgumentError", err)
	}
}

// TestChineseNormaliserIndexAndQuery indexes traditional-Chinese product
// names and finds them with simplified and full-width queries.
// TestChineseNormaliserIndexAndQuery 索引繁体中文商品名，并用简体与全角
// 查询将其找出。
func TestChineseNormaliserIndexAndQuery(t *testing.T) {
	db, err := OpenWritable(t.TempDir() + "/zh.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stem, err := NewStem("chinese")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"繁體中文電腦詞典", "臺灣美食：珍珠奶茶", "晶瑩剔透的水晶飾品", "Running shoes 跑鞋"} {
		doc, _ := NewDocument()
		tg, _ := NewTermGenerator()
		tg.SetStemmer(stem)
		tg.SetFlags(TermGeneratorCjkNgram)
		tg.SetDocument(doc)
		if err := tg.IndexText(name, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	// No "Z" terms were generated for the Chinese stemmer.
	// 中文词干器没有生成 "Z" 词项。
	for _, term := range db.AllTerms() {
		if strings.HasPrefix(term, "Z跑") || strings.HasPrefix(term, "Z繁") {
			t.Fatalf("unexpected Z term %q", term)
		}
	}
	search := func(q string) []string {
		qp, _ := NewQueryParser()
		qp.SetStemmer(stem)
		qp.SetStemmingStrategy(StemSome)
		qp.SetDatabase(db)
		query, err := qp.Parse(q, FlagDefault|FlagCjkNgram)
		if err != nil {
			t.Fatal(err)
		}
		enq, _ := NewEnquire(db)
		enq.SetQuery(query)
		ms, err := enq.GetMSet(0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for i := 0; i < ms.Len(); i++ {
			doc, _ := ms.Document(i)
			data, _ := doc.Data()
			out = append(out, data)
		}
		return out
	}
	// CJK n-gram queries are ANDs of every unigram/bigram, so a simplified
	// query matches where the grams survive normalisation ("電腦詞典" ->
	// "电脑词典"); the 繁/简 unigrams themselves differ and are not shared.
	// CJK n-gram 查询是每个 unigram/bigram 的 AND，因此简体查询只有在 n-gram
	// 经归一化后仍存留时才会匹配（"電腦詞典" -> "电脑词典"）；繁/简 unigram
	// 本身不同，不会被共享。
	if got := search("电脑词典"); len(got) != 1 {
		t.Fatalf("simplified query for traditional name: %v", got)
	}
	if got := search("繁體中文"); len(got) != 1 {
		t.Fatalf("traditional query: %v", got)
	}
	if got := search("台湾美食"); len(got) != 1 {
		t.Fatalf("simplified query 台湾: %v", got)
	}
	if got := search("ＲＵＮＮＩＮＧ"); len(got) != 1 {
		t.Fatalf("full-width Latin query: %v", got)
	}
	// English stemming is not applied by the Chinese stemmer: the raw term
	// "running" is indexed and matched as-is.
	// 中文词干器不应用英文词干化：原词 "running" 按原样索引和匹配。
	if got := search("running"); len(got) != 1 {
		t.Fatalf("latin word under chinese stemmer: %v", got)
	}
}
