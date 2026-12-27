// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/queryparser.cc (RangeProcessor, NumberRangeProcessor, DateRangeProcessor)); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"strconv"
	"strings"
)

// ValueRangeProcessor decides whether a "lo..hi" token from a query belongs
// to it and turns it into a value-range query (Xapian::ValueRangeProcessor).
// CheckRange returns ok=false when the range is not theirs.
type ValueRangeProcessor interface {
	CheckRange(lo, hi string) (op QueryOp, slot ValueSlot, loVal, hiVal string, ok bool)
}

// RangeProcessor is the plain string processor: an optional prefix (or
// suffix when suffix=true) must be present and is stripped before the
// bounds are compared as strings (Xapian::StringValueRangeProcessor).
type RangeProcessor struct {
	Slot ValueSlot
	Str  string // prefix (or suffix when Suffix is set)
	// Suffix matches Str at the end of the bounds (Xapian::RP_SUFFIX).
	Suffix bool
	// Repeated lets both bounds carry the prefix/suffix
	// (Xapian::RP_REPEATED); without it only the lower bound is stripped.
	Repeated bool
}

// NewStringValueRangeProcessor mirrors Xapian::StringValueRangeProcessor.
func NewStringValueRangeProcessor(slot ValueSlot, str string) *RangeProcessor {
	return &RangeProcessor{Slot: slot, Str: str}
}

// strip removes the processor's prefix or suffix from the bounds exactly as
// RangeProcessor::check_range does; ok is false when the range is not ours.
func (rp *RangeProcessor) strip(b, e string) (string, string, bool) {
	str := rp.Str
	if str == "" {
		return b, e, true
	}
	prefix := !rp.Suffix
	repeated := rp.Repeated
	var offB, offE int
	lenB, lenE := -1, -1
	switch {
	case repeated && prefix && b == "":
		if !strings.HasPrefix(e, str) {
			return "", "", false
		}
		offE = len(str)
	case repeated && !prefix && e == "":
		if !strings.HasSuffix(b, str) {
			return "", "", false
		}
		lenB = len(b) - len(str)
	case prefix:
		if !strings.HasPrefix(b, str) {
			return "", "", false
		}
		offB = len(str)
		if repeated && strings.HasPrefix(e, str) {
			offE = offB
		}
	default:
		if !strings.HasSuffix(e, str) {
			return "", "", false
		}
		lenE = len(e) - len(str)
		if repeated && strings.HasSuffix(b, str) {
			lenB = len(b) - len(str)
		}
	}
	if lenB >= 0 {
		b = b[:lenB]
	} else {
		b = b[offB:]
	}
	if lenE >= 0 {
		e = e[:lenE]
	} else {
		e = e[offE:]
	}
	return b, e, true
}

// CheckRange implements ValueRangeProcessor (RangeProcessor::check_range).
func (rp *RangeProcessor) CheckRange(b, e string) (QueryOp, ValueSlot, string, string, bool) {
	b, e, ok := rp.strip(b, e)
	if !ok {
		return 0, 0, "", "", false
	}
	return rp.plainRange(b, e)
}

func (rp *RangeProcessor) plainRange(b, e string) (QueryOp, ValueSlot, string, string, bool) {
	if e == "" {
		return OpValueGe, rp.Slot, b, "", true
	}
	return OpValueRange, rp.Slot, b, e, true
}

// NumberRangeProcessor compares numeric bounds through
// SortableSerialise (Xapian::NumberValueRangeProcessor).
type NumberRangeProcessor struct {
	Slot     ValueSlot
	Str      string
	Suffix   bool
	Repeated bool
}

// NewNumberValueRangeProcessor mirrors Xapian::NumberValueRangeProcessor.
func NewNumberValueRangeProcessor(slot ValueSlot, str string) *NumberRangeProcessor {
	return &NumberRangeProcessor{Slot: slot, Str: str}
}

// CheckRange implements ValueRangeProcessor.
func (np *NumberRangeProcessor) CheckRange(b, e string) (QueryOp, ValueSlot, string, string, bool) {
	base := RangeProcessor{Slot: np.Slot, Str: np.Str, Suffix: np.Suffix, Repeated: np.Repeated}
	b, e, ok := base.strip(b, e)
	if !ok {
		return 0, 0, "", "", false
	}
	if b != "" {
		v, ok := parseRangeNumber(b)
		if !ok {
			return 0, 0, "", "", false
		}
		b = v
	}
	if e != "" {
		v, ok := parseRangeNumber(e)
		if !ok {
			return 0, 0, "", "", false
		}
		e = v
	}
	if e == "" {
		return OpValueGe, np.Slot, b, "", true
	}
	return OpValueRange, np.Slot, b, e, true
}

// parseRangeNumber mirrors strtod over the whole string followed by
// sortable_serialise.
func parseRangeNumber(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	// Go's ParseFloat accepts the same decimal/hex forms; reject inputs it
	// accepts but strtod does not (underscores are rejected by strconv
	// unless the string is cleaned, and Inf/NaN spellings are the same).
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return "", false
	}
	// Go accepts "1_0"?  No (underscores only with base prefix).  It also
	// accepts "0x1p-2" like strtod.
	ser, err := SortableSerialise(f)
	if err != nil {
		return "", false
	}
	return string(ser), true
}

// DateRangeProcessor accepts dates as YYYYMMDD, YYYY-MM-DD (or '.', '/'),
// or DMY / MDY forms (Xapian::DateRangeProcessor).
type DateRangeProcessor struct {
	Slot      ValueSlot
	Str       string
	Suffix    bool
	Repeated  bool
	PreferMDY bool
	EpochYear int
}

// NewDateValueRangeProcessor mirrors Xapian::DateValueRangeProcessor.
func NewDateValueRangeProcessor(slot ValueSlot, str string) *DateRangeProcessor {
	return &DateRangeProcessor{Slot: slot, Str: str, EpochYear: 1970}
}

func allDigits(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}

func isYYYYMMDD(s string) bool {
	if len(s) != 10 || !allDigits(s[0:4]) || !allDigits(s[5:7]) || !allDigits(s[8:]) {
		return false
	}
	return s[4] == s[7] && (s[4] == '-' || s[4] == '.' || s[4] == '/')
}

func decodeXXY(s string) (x1, x2, y int, ok bool) {
	if s == "" {
		return -1, -1, -1, true
	}
	if len(s) < 5 || len(s) > 10 {
		return 0, 0, 0, false
	}
	p := 0
	isDigit := func(i int) bool { return i < len(s) && s[i] >= '0' && s[i] <= '9' }
	read12 := func() (int, bool) {
		if !isDigit(p) {
			return 0, false
		}
		v := int(s[p] - '0')
		p++
		if isDigit(p) {
			v = v*10 + int(s[p]-'0')
			p++
		}
		return v, true
	}
	var ok1, ok2 bool
	if x1, ok1 = read12(); !ok1 || x1 < 1 || x1 > 31 {
		return 0, 0, 0, false
	}
	sep := s[p]
	p++
	if sep != '/' && sep != '-' && sep != '.' {
		return 0, 0, 0, false
	}
	if x2, ok2 = read12(); !ok2 || x2 < 1 || x2 > 31 {
		return 0, 0, 0, false
	}
	if p == len(s) {
		return x1, x2, -1, true
	}
	if s[p] != sep {
		return 0, 0, 0, false
	}
	p++
	if !isDigit(p) {
		return 0, 0, 0, false
	}
	y = 0
	for isDigit(p) {
		y = y*10 + int(s[p]-'0')
		p++
	}
	if p != len(s) {
		return 0, 0, 0, false
	}
	return x1, x2, y, true
}

var maxMonthLength = [12]int{31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}

func vetDM(d, m int) bool {
	if m == -1 {
		return true
	}
	if m > 12 || m < 1 {
		return false
	}
	if d < 1 || d > maxMonthLength[m-1] {
		return false
	}
	return true
}

func formatYYYYMMDD(y, m, d int) string {
	return fmtInt(y, 4) + fmtInt(m, 2) + fmtInt(d, 2)
}

func fmtInt(v, w int) string {
	s := strconv.Itoa(v)
	for len(s) < w {
		s = "0" + s
	}
	return s
}

// CheckRange implements ValueRangeProcessor (DateRangeProcessor::operator()).
func (dp *DateRangeProcessor) CheckRange(b, e string) (QueryOp, ValueSlot, string, string, bool) {
	base := RangeProcessor{Slot: dp.Slot, Str: dp.Str, Suffix: dp.Suffix, Repeated: dp.Repeated}
	b, e, ok := base.strip(b, e)
	if !ok {
		return 0, 0, "", "", false
	}
	if (len(b) == 8 || b == "") && (len(e) == 8 || e == "") && allDigits(b) && allDigits(e) {
		return (&RangeProcessor{Slot: dp.Slot}).plainRange(b, e)
	}
	if (len(b) == 10 || b == "") && (len(e) == 10 || e == "") && (b == "" || isYYYYMMDD(b)) && (e == "" || isYYYYMMDD(e)) {
		if b != "" {
			b = b[0:4] + b[5:7] + b[8:]
		}
		if e != "" {
			e = e[0:4] + e[5:7] + e[8:]
		}
		return (&RangeProcessor{Slot: dp.Slot}).plainRange(b, e)
	}
	bd, bm, by, ok1 := decodeXXY(b)
	ed, em, ey, ok2 := decodeXXY(e)
	if !ok1 || !ok2 {
		return 0, 0, "", "", false
	}
	switch {
	case !dp.PreferMDY && vetDM(bd, bm) && vetDM(ed, em) && (by != ey || bm < em || (bm == em && bd <= ed)):
	case vetDM(bm, bd) && vetDM(em, ed) && (by != ey || bd < ed || (bd == ed && bm <= em)):
		bm, bd = bd, bm
		em, ed = ed, em
	case dp.PreferMDY && vetDM(bd, bm) && vetDM(ed, em) && (by != ey || bm < em || (bm == em && bd <= ed)):
	default:
		return 0, 0, "", "", false
	}
	fixYear := func(y int) int {
		if y < 100 {
			y += 1900
			if y < dp.EpochYear {
				y += 100
			}
		}
		return y
	}
	if b != "" {
		b = formatYYYYMMDD(fixYear(by), bm, bd)
	}
	if e != "" {
		e = formatYYYYMMDD(fixYear(ey), em, ed)
	}
	return (&RangeProcessor{Slot: dp.Slot}).plainRange(b, e)
}
