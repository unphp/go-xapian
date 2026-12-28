// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/queryparser.cc (RangeProcessor, NumberRangeProcessor, DateRangeProcessor)); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// API 和行为遵循 libxapian 2.2.1（api/queryparser.cc 中的 RangeProcessor、
// NumberRangeProcessor、DateRangeProcessor）；实现为原创。

package xapian

import (
	"strconv"
	"strings"
)

// ValueRangeProcessor decides whether a "lo..hi" token from a query belongs
// to it and turns it into a value-range query (Xapian::ValueRangeProcessor).
// CheckRange returns ok=false when the range is not theirs.
// ValueRangeProcessor 判断查询中的 "lo..hi" token 是否属于它，并将其
// 转换为值范围查询（Xapian::ValueRangeProcessor）。范围不属于它时
// CheckRange 返回 ok=false。
type ValueRangeProcessor interface {
	CheckRange(lo, hi string) (op QueryOp, slot ValueSlot, loVal, hiVal string, ok bool)
}

// RangeProcessor is the plain string processor: an optional prefix (or
// suffix when suffix=true) must be present and is stripped before the
// bounds are compared as strings (Xapian::StringValueRangeProcessor).
// RangeProcessor 是普通字符串处理器：必须存在可选的前缀（当 suffix=true
// 时为后缀），并在按字符串比较边界之前将其去掉
// （Xapian::StringValueRangeProcessor）。
type RangeProcessor struct {
	Slot ValueSlot
	Str  string // prefix (or suffix when Suffix is set) （中文：前缀；当 Suffix 置位时为后缀）
	// Suffix matches Str at the end of the bounds (Xapian::RP_SUFFIX).
	// Suffix 匹配边界末尾的 Str（Xapian::RP_SUFFIX）。
	Suffix bool
	// Repeated lets both bounds carry the prefix/suffix
	// (Xapian::RP_REPEATED); without it only the lower bound is stripped.
	// Repeated 允许上下边界都带有前缀/后缀（Xapian::RP_REPEATED）；
	// 未设置时只去掉下边界的。
	Repeated bool
}

// NewStringValueRangeProcessor mirrors Xapian::StringValueRangeProcessor.
// NewStringValueRangeProcessor 对应 Xapian::StringValueRangeProcessor。
func NewStringValueRangeProcessor(slot ValueSlot, str string) *RangeProcessor {
	return &RangeProcessor{Slot: slot, Str: str}
}

// strip removes the processor's prefix or suffix from the bounds exactly as
// RangeProcessor::check_range does; ok is false when the range is not ours.
// strip 与 RangeProcessor::check_range 一致地从边界中去掉处理器的前缀或后缀；
// 范围不属于它时 ok 为 false。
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
// CheckRange 实现 ValueRangeProcessor（RangeProcessor::check_range）。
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
// NumberRangeProcessor 通过 SortableSerialise 比较数值边界
// （Xapian::NumberValueRangeProcessor）。
type NumberRangeProcessor struct {
	Slot     ValueSlot
	Str      string
	Suffix   bool
	Repeated bool
}

// NewNumberValueRangeProcessor mirrors Xapian::NumberValueRangeProcessor.
// NewNumberValueRangeProcessor 对应 Xapian::NumberValueRangeProcessor。
func NewNumberValueRangeProcessor(slot ValueSlot, str string) *NumberRangeProcessor {
	return &NumberRangeProcessor{Slot: slot, Str: str}
}

// CheckRange implements ValueRangeProcessor.
// CheckRange 实现 ValueRangeProcessor。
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
// parseRangeNumber 对完整字符串执行与 strtod 相同的行为，再执行 sortable_serialise。
func parseRangeNumber(s string) (string, bool) {
	if s == "" {
		return "", false
	}
	// Go's ParseFloat accepts the same decimal/hex forms; reject inputs it
	// accepts but strtod does not (underscores are rejected by strconv
	// unless the string is cleaned, and Inf/NaN spellings are the same).
	// Go 的 ParseFloat 接受相同的十进制/十六进制形式；拒绝它接受但 strtod
	// 不接受（除非字符串被清理，否则 strconv 会拒绝下划线，而 Inf/NaN 的
	// 写法相同）。
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return "", false
	}
	// Go accepts "1_0"?  No (underscores only with base prefix).  It also
	// accepts "0x1p-2" like strtod.
	// Go 会接受 "1_0" 吗？不会（下划线只能配合进制前缀）。
	// 它也像 strtod 一样接受 "0x1p-2"。
	ser, err := SortableSerialise(f)
	if err != nil {
		return "", false
	}
	return string(ser), true
}

// DateRangeProcessor accepts dates as YYYYMMDD, YYYY-MM-DD (or '.', '/'),
// or DMY / MDY forms (Xapian::DateRangeProcessor).
// DateRangeProcessor 接受 YYYYMMDD、YYYY-MM-DD（也支持 '.'、'/' 分隔）
// 或 DMY / MDY 形式的日期（Xapian::DateRangeProcessor）。
type DateRangeProcessor struct {
	Slot      ValueSlot
	Str       string
	Suffix    bool
	Repeated  bool
	PreferMDY bool
	EpochYear int
}

// NewDateValueRangeProcessor mirrors Xapian::DateValueRangeProcessor.
// NewDateValueRangeProcessor 对应 Xapian::DateValueRangeProcessor。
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
// CheckRange 实现 ValueRangeProcessor（DateRangeProcessor::operator()）。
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
