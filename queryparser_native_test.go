package xapian

import (
	"strings"
	"testing"
)

// TestQueryParserNativeVectors checks the parser against the expected query
// descriptions from libxapian 2.2.1's own test suite (qp_native_vectors.go).
// TestQueryParserNativeVectors 用 libxapian 2.2.1 自有测试集中的期望查询
// 描述（qp_native_vectors.go）来校验解析器。
func TestQueryParserNativeVectors(t *testing.T) {
	var failures []string
	for _, v := range nativeQPVectors {
		qp, err := NewQueryParser()
		if err != nil {
			t.Fatal(err)
		}
		if v.stemStrategy != StemNone {
			stem, _ := NewStem("english")
			if err := qp.SetStemmer(stem); err != nil {
				t.Fatal(err)
			}
		}
		if err := qp.SetStemmingStrategy(v.stemStrategy); err != nil {
			t.Fatal(err)
		}
		for f, p := range v.prefixes {
			if err := qp.AddPrefix(f, p); err != nil {
				t.Fatal(err)
			}
		}
		if err := qp.SetDefaultOp(v.defaultOp); err != nil {
			t.Fatal(err)
		}
		// Suites that need a stopper or value-range processors (see
		// gen_native_vectors.py for the matching native test cases).
		// 需要停用词或值范围处理器的测试套件（对应原生测试用例见
		// gen_native_vectors.py）。
		switch v.name {
		case "stop":
			if err := qp.SetStopper([]string{"a", "an", "the"}); err != nil {
				t.Fatal(err)
			}
		case "date":
			dp := NewDateValueRangeProcessor(1, "")
			dp.PreferMDY = true
			dp.EpochYear = 1960
			if err := qp.AddValueRangeProcessor(dp); err != nil {
				t.Fatal(err)
			}
		case "string":
			if err := qp.AddValueRangeProcessor(NewStringValueRangeProcessor(1, "tag:")); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddValueRangeProcessor(NewStringValueRangeProcessor(0, "")); err != nil {
				t.Fatal(err)
			}
		case "range2":
			// qp_range2.
			// 对应原生测试 qp_range2。
			if err := qp.AddBooleanPrefix("test", "XTEST", true); err != nil {
				t.Fatal(err)
			}
			add := func(proc ValueRangeProcessor) {
				if err := qp.AddValueRangeProcessor(proc); err != nil {
					t.Fatal(err)
				}
			}
			add(NewDateValueRangeProcessor(1, ""))
			add(NewDateValueRangeProcessor(1, "date:"))
			add(NewNumberValueRangeProcessor(2, ""))
			cash := NewNumberValueRangeProcessor(4, "$")
			cash.Repeated = true
			add(cash)
			weight := NewNumberValueRangeProcessor(5, "kg")
			weight.Suffix, weight.Repeated = true, true
			add(weight)
			bang := NewNumberValueRangeProcessor(6, "!")
			bang.Suffix = true
			add(bang)
			add(NewStringValueRangeProcessor(3, ""))
		case "range4":
			// qp_range4.
			// 对应原生测试 qp_range4。
			if err := qp.AddBooleanPrefix("id", "Q", true); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddBooleanPrefix("hello", "XHELLO", true); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddValueRangeProcessor(NewStringValueRangeProcessor(1, "hello:")); err != nil {
				t.Fatal(err)
			}
		case "fieldproc1":
			// qp_fieldproc1.
			// 对应原生测试 qp_fieldproc1。
			if err := qp.AddPrefixProcessor("title", titleFieldProcessor{}); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddPrefixProcessor("subject", titleFieldProcessor{}); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddBooleanPrefixProcessor("host", hostFieldProcessor{}, true); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddBooleanPrefixProcessor("host2", hostFieldProcessor{}, true); err != nil {
				t.Fatal(err)
			}
		case "fieldproc3":
			// qp_fieldproc3.
			// 对应原生测试 qp_fieldproc3。
			if err := qp.AddBooleanPrefixProcessor("date", dateFieldProcessor{}, true); err != nil {
				t.Fatal(err)
			}
			if err := qp.AddValueRangeProcessor(NewDateValueRangeProcessor(1, "date:")); err != nil {
				t.Fatal(err)
			}
		}
		node, err := qp.parse(v.query, v.flags)
		var got string
		if err != nil {
			got = strings.TrimPrefix(err.Error(), "xapian: QueryParserError: ")
			got = strings.TrimPrefix(got, "xapian: QueryParserError: ")
		} else {
			got = diffDescribe(node)
		}
		if got == "()" && v.expect == "" {
			got = ""
		}
		if got != v.expect {
			failures = append(failures, v.name+" | "+v.query+"\n    want: "+v.expect+"\n    got:  "+got)
		}
		qp.Close()
	}
	for i, f := range failures {
		if i < 40 {
			t.Log(f)
		}
	}
	if len(failures) > 0 {
		t.Fatalf("%d of %d native QueryParser vectors differ", len(failures), len(nativeQPVectors))
	}
}

// Field processors of libxapian's api_queryparser.cc tests.
// libxapian api_queryparser.cc 测试中的字段处理器。

type titleFieldProcessor struct{}

func (titleFieldProcessor) ProcessField(word string) (*Query, error) {
	if word == "all" {
		return &Query{node: &queryNode{op: opTerm}}, nil // MatchAll（中文：匹配所有）
	}
	return &Query{node: qTerm("S" + word)}, nil
}

type hostFieldProcessor struct{}

func (hostFieldProcessor) ProcessField(word string) (*Query, error) {
	if word == "*" {
		return &Query{node: &queryNode{op: opTerm}}, nil
	}
	return &Query{node: qTerm("H" + strings.ToLower(word))}, nil
}

type dateFieldProcessor struct{}

func (dateFieldProcessor) ProcessField(word string) (*Query, error) {
	switch word {
	case "today":
		return valueGe(1, "20120725"), nil
	case "this week":
		return valueGe(1, "20120723"), nil
	case "this month":
		return valueGe(1, "20120701"), nil
	case "this year":
		return valueGe(1, "20120101"), nil
	case "this decade":
		return valueGe(1, "20100101"), nil
	case "this century":
		return valueGe(1, "20000101"), nil
	}
	return nil, newError("QueryParserError", "Didn't understand date specification '%s'", word)
}

func valueGe(slot ValueSlot, v string) *Query {
	return &Query{node: &queryNode{op: OpValueGe, slot: slot, value: v}}
}
