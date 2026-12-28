package xapian

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNumberRangeProcessorSearch replicates libxapian's qp_range3: every
// "start..end" window over a -10..20 step 0.5 number line returns exactly the
// values in the window.
// TestNumberRangeProcessorSearch 复现 libxapian 的 qp_range3：在 -10..20、步长 0.5
// 的数轴上，每个 "start..end" 窗口都恰好返回窗口内的值。
func TestNumberRangeProcessorSearch(t *testing.T) {
	db, err := OpenWritable(filepath.Join(t.TempDir(), "range.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	low, step, steps := -10.0, 0.5, 60
	for j := 0; j <= steps; j++ {
		v := low + float64(j)*step
		ser, _ := SortableSerialise(v)
		doc, _ := NewDocument()
		doc.AddValue(1, string(ser))
		doc.AddTerm("v", 1)
		if _, err := db.AddDocument(doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Commit(); err != nil {
		t.Fatal(err)
	}
	qp, _ := NewQueryParser()
	if err := qp.AddValueRangeProcessor(NewNumberValueRangeProcessor(1, "")); err != nil {
		t.Fatal(err)
	}
	for j := 0; j <= steps; j++ {
		for k := 0; k <= steps; k++ {
			start, end := low+float64(j)*step, low+float64(k)*step
			q, err := qp.Parse(strconv.FormatFloat(start, 'g', -1, 64)+".."+strconv.FormatFloat(end, 'g', -1, 64), FlagDefault)
			if err != nil {
				t.Fatalf("%v..%v: %v", start, end, err)
			}
			enq, _ := NewEnquire(db)
			enq.SetQuery(q)
			ms, _ := enq.GetMSet(0, 100)
			want := 0
			if end >= start {
				want = 1 + (k - j)
			}
			if ms.Len() != want {
				t.Fatalf("%v..%v: %d hits, want %d", start, end, ms.Len(), want)
			}
			for m := 0; m < ms.Len(); m++ {
				it, _ := ms.Item(m)
				doc, _ := ms.Document(m)
				ser, _ := SortableSerialise(start + float64(m)*step)
				got, _ := doc.Value(1)
				if got != string(ser) {
					t.Fatalf("%v..%v hit %d value %q, want %q", start, end, m, got, ser)
				}
				if it.Weight != 0 {
					t.Fatalf("range filter must weigh 0, got %v", it.Weight)
				}
			}
		}
	}
	// A prefix ("size:1..5") and open ends ("5..", "..5") follow
	// Xapian::NumberValueRangeProcessor semantics.
	// 带前缀（"size:1..5"）和开放端点（"5.."、"..5"）遵循
	// Xapian::NumberValueRangeProcessor 语义。
	qp2, _ := NewQueryParser()
	qp2.AddValueRangeProcessor(NewNumberValueRangeProcessor(1, "size:"))
	for q, want := range map[string]int{"size:-10..-8": 5, "size:19.5..": 2, "size:..-9.5": 2, "size:5..1": 0} {
		n, err := qp2.Parse(q, FlagDefault)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		enq, _ := NewEnquire(db)
		enq.SetQuery(n)
		ms, _ := enq.GetMSet(0, 100)
		if ms.Len() != want {
			t.Fatalf("%q: %d hits, want %d", q, ms.Len(), want)
		}
	}
	// Ranges combine as filters with free text.
	// 范围与自由文本结合为过滤条件。
	n, _ := qp2.Parse("v size:-1..1", FlagDefault)
	// The bounds are sortable-serialised numbers; the shape must be
	// "v FILTER VALUE_RANGE 1 ..".
	// 边界是经 sortable 序列化的数字；其形状必须是 "v FILTER VALUE_RANGE 1 .."。
	if got := diffDescribe(n.node); !strings.HasPrefix(got, "(v@1 FILTER VALUE_RANGE 1 ") {
		t.Fatalf("combined = %q", got)
	}
	enq, _ := NewEnquire(db)
	enq.SetQuery(n)
	if ms, _ := enq.GetMSet(0, 100); ms.Len() != 5 {
		t.Fatalf("v size:-1..1: %d hits, want 5", ms.Len())
	}
	// A value with a ':' that no range processor accepts is lexed as
	// ordinary text (libxapian: "Might be a boolean filter with .. in"),
	// not an error.
	// 含有 ':' 但不被任何范围处理器接受的值会按普通文本做词法分析
	// （libxapian："Might be a boolean filter with .. in"），而不是报错。
	for _, q := range []string{"size:1..x", "size:abc..5"} {
		n, err := qp2.Parse(q, FlagDefault)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if strings.Contains(diffDescribe(n.node), "VALUE_") {
			t.Fatalf("%q produced a value range: %s", q, diffDescribe(n.node))
		}
	}
	if _, err := qp.Parse("1999-03-12..2001", FlagDefault); err == nil {
		t.Fatal("unprefixed malformed range accepted")
	}
}

func TestDateRangeProcessorForms(t *testing.T) {
	dp := NewDateValueRangeProcessor(3, "date:")
	dp.PreferMDY = true
	dp.EpochYear = 1960
	qp, _ := NewQueryParser()
	qp.AddValueRangeProcessor(dp)
	cases := map[string]string{
		"date:1999-03-12..2001-04-14": "VALUE_RANGE 3 19990312 20010414",
		"date:19990312..20010414":     "VALUE_RANGE 3 19990312 20010414",
		"date:12/03/99..12/04/01":     "VALUE_RANGE 3 19991203 20011204",
		"date:1999-03-12..":           "VALUE_GE 3 19990312",
		"date:..2001-04-14":           "VALUE_LE 3 20010414",
		"date:..":                     "0 * <alldocuments>",
	}
	for q, want := range cases {
		n, err := qp.Parse(q, FlagDefault)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if got := diffDescribe(n.node); got != want {
			t.Errorf("%q = %s, want %s", q, got, want)
		}
	}
	// Mixed date forms are not a range; the lexer falls back to text.
	// 混合日期格式不构成范围；词法分析器回退为文本。
	for _, q := range []string{"date:1999-03-12..2001", "date:2002..2001-04-14"} {
		n, err := qp.Parse(q, FlagDefault)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if strings.Contains(diffDescribe(n.node), "VALUE_") {
			t.Fatalf("%q produced a value range: %s", q, diffDescribe(n.node))
		}
	}
}

func TestStopperStrategies(t *testing.T) {
	mk := func(strategy StopStrategy) *QueryParser {
		qp, _ := NewQueryParser()
		qp.SetStopper([]string{"the", "a"})
		qp.SetStemmingStrategy(StemNone)
		qp.SetStopperStrategy(strategy)
		return qp
	}
	parse := func(qp *QueryParser, q string) string {
		n, err := qp.Parse(q, FlagDefault)
		if err != nil {
			return "ERR"
		}
		return diffDescribe(n.node)
	}
	// Default (StopStemmed): stop words vanish from free text but not from
	// phrases or boolean operands; an all-stop-word group is kept.
	// 默认（StopStemmed）：停用词从自由文本中消失，但在短语或布尔操作数中保留；
	// 全为停用词的一组会被保留。
	if got := parse(mk(StopStemmed), "the cat a dog"); got != "(cat@2 OR dog@4)" {
		t.Errorf("stemmed: %s", got)
	}
	if got := parse(mk(StopStemmed), "\"the cat\""); got != "(the@1 PHRASE 2 cat@2)" {
		t.Errorf("stemmed phrase: %s", got)
	}
	if got := parse(mk(StopStemmed), "cat AND the"); got != "(cat@1 AND the@2)" {
		t.Errorf("stemmed operand: %s", got)
	}
	if got := parse(mk(StopStemmed), "the a the"); got != "(the@1 OR a@2 OR the@3)" {
		t.Errorf("stemmed all-stop group: %s", got)
	}
	// StopAll removes stop words everywhere.
	// StopAll 在所有位置移除停用词。
	if got := parse(mk(StopAll), "the cat a dog"); got != "(cat@2 OR dog@4)" {
		t.Errorf("all: %s", got)
	}
	if got := parse(mk(StopAll), "\"the cat\""); got != "cat@2" {
		t.Errorf("all phrase: %s", got)
	}
	if got := parse(mk(StopAll), "the a the"); got != "()" {
		t.Errorf("all group: %s", got)
	}
	// StopNone ignores the stopper.
	// StopNone 忽略停用词处理器。
	if got := parse(mk(StopNone), "the cat a dog"); got != "(the@1 OR cat@2 OR a@3 OR dog@4)" {
		t.Errorf("none: %s", got)
	}
}
