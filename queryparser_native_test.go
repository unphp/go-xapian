package xapian

import (
	"strings"
	"testing"
)

// TestQueryParserNativeVectors checks the parser against the expected query
// descriptions from libxapian 2.2.1's own test suite (qp_native_vectors.go).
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
