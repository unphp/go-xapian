package xapian

import (
	"path/filepath"
	"testing"
)

// TestBooleanPrefixesFiltering exercises boolean field prefixes as filters:
// exclusive fields OR within the field, non-exclusive AND, '-' excludes and
// '+' filters, and the values are never stemmed or lowercased.
// TestBooleanPrefixesFiltering 检验作为过滤器的布尔字段前缀：独占字段在
// 字段内做 OR，非独占字段做 AND，'-' 排除、'+' 过滤，并且这些值
// 从不做词干化或小写化。
func TestBooleanPrefixesFiltering(t *testing.T) {
	db, err := OpenWritable(filepath.Join(t.TempDir(), "filters.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for i, doc := range []struct {
		text   string
		site   string
		cat    string
		hidden bool
	}{
		{"xapian search engine", "xapian.org", "software", false},
		{"xapian binding golang", "github.com", "software", false},
		{"golang search", "golang.org", "software", true},
		{"search engine library", "xapian.org", "library", false},
	} {
		d, _ := NewDocument()
		tg, _ := NewTermGenerator()
		tg.SetDocument(d)
		if err := tg.IndexText(doc.text, 1); err != nil {
			t.Fatal(err)
		}
		d.AddBooleanTerm("XSITE" + doc.site)
		d.AddBooleanTerm("XCAT" + doc.cat)
		if doc.hidden {
			d.AddBooleanTerm("XHIDDENyes")
		}
		d.SetData(doc.site + "/" + doc.cat)
		if _, err := db.AddDocument(d); err != nil {
			t.Fatal(err)
		}
		_ = i
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	newQP := func() *QueryParser {
		qp, _ := NewQueryParser()
		qp.SetDatabase(db)
		if err := qp.AddBooleanPrefix("site", "XSITE", true); err != nil {
			t.Fatal(err)
		}
		if err := qp.AddBooleanPrefix("hidden", "XHIDDEN", false); err != nil {
			t.Fatal(err)
		}
		return qp
	}
	search := func(q string, flags QueryParserFlag) []string {
		qp := newQP()
		query, err := qp.Parse(q, flags)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		enq, _ := NewEnquire(db)
		enq.SetQuery(query)
		ms, _ := enq.GetMSet(0, 10)
		var out []string
		for i := 0; i < ms.Len(); i++ {
			doc, _ := ms.Document(i)
			data, _ := doc.Data()
			out = append(out, data)
		}
		return out
	}
	f := FlagDefault | FlagBoolean
	// A filter alone matches without weight.
	// 单独一个过滤器即可匹配，且不贡献权重。
	if got := search("site:xapian.org", f); len(got) != 2 {
		t.Fatalf("site:xapian.org: %v", got)
	}
	// Exclusive: same field OR'd.
	// 独占字段：同一字段内做 OR。
	if got := search("site:xapian.org site:golang.org", f); len(got) != 3 {
		t.Fatalf("exclusive OR: %v", got)
	}
	// Combined with free text as a FILTER (weights come from the text).
	// 与自由文本组合时作为 FILTER（权重来自文本）。
	if got := search("search site:xapian.org", f); len(got) != 2 {
		t.Fatalf("text + filter: %v", got)
	}
	// Case is preserved for boolean filter values.
	// 布尔过滤值保留大小写。
	if got := search("site:Xapian.org", f); len(got) != 0 {
		t.Fatalf("case preserved: %v", got)
	}
	// '-field:value' excludes.
	// '-field:value' 表示排除。
	if got := search("search -site:xapian.org", f); len(got) != 1 || got[0] != "golang.org/software" {
		t.Fatalf("-site: %v", got)
	}
	// '+field:value' filters.
	// '+field:value' 表示过滤。
	if got := search("engine +site:xapian.org", f); len(got) != 2 {
		t.Fatalf("+site: %v", got)
	}
	// A different field is AND'd with the first.
	// 不同字段之间与第一个字段做 AND。
	if got := search("site:xapian.org -hidden:yes", f); len(got) != 2 {
		t.Fatalf("two fields: %v", got)
	}
	// Quoted values keep spaces.
	// 带引号的值保留空格。
	if got := search(`site:"xapian.org"`, f); len(got) != 2 {
		t.Fatalf("quoted filter: %v", got)
	}
}

// TestFieldProcessorQuery checks FieldProcessor-backed fields: the
// processor's query replaces the term (free-text fields) or acts as a
// boolean filter (boolean fields), and errors become QueryParserError.
// TestFieldProcessorQuery 检查由 FieldProcessor 支持的字段：处理器的查询
// 替换词（自由文本字段）或作为布尔过滤器（布尔字段），错误会变成
// QueryParserError。
func TestFieldProcessorQuery(t *testing.T) {
	qp, _ := NewQueryParser()
	if err := qp.AddPrefixProcessor("title", titleFieldProcessor{}); err != nil {
		t.Fatal(err)
	}
	if err := qp.AddBooleanPrefixProcessor("host", hostFieldProcessor{}, true); err != nil {
		t.Fatal(err)
	}
	if err := qp.AddBooleanPrefixProcessor("date", dateFieldProcessor{}, true); err != nil {
		t.Fatal(err)
	}
	q, err := qp.Parse("title:test host:Xapian.org date:\"this week\"", FlagDefault)
	if err != nil {
		t.Fatal(err)
	}
	want := "(Stest FILTER (VALUE_GE 1 20120723 AND Hxapian.org))" // groupings sorted: "1" < "host"（中文：分组已排序："1" < "host"）
	if got := diffDescribe(q.node); got != want {
		t.Fatalf("got %s\nwant %s", got, want)
	}
	if _, err := qp.Parse("date:someday", FlagDefault); !IsTypeError(err, "QueryParserError") {
		t.Fatalf("date:someday: %v, want QueryParserError", err)
	}
	// Conflicting registrations are rejected like libxapian.
	// 冲突的注册像 libxapian 一样会被拒绝。
	if err := qp.AddPrefix("host", "H"); err == nil {
		t.Fatal("AddPrefix over a boolean field accepted")
	}
	if err := qp.AddBooleanPrefix("title", "T", true); err == nil {
		t.Fatal("AddBooleanPrefix over a FieldProcessor field accepted")
	}
}
