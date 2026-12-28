// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: queryparser/termgenerator_internal.cc, api/termgenerator.cc.
// TermGenerator word breaking and CJK n-grams
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：queryparser/termgenerator_internal.cc、api/termgenerator.cc。
// TermGenerator 断词与 CJK n-gram。

package xapian

import "unicode"

// tokenSpan is one word (or n-gram) produced from text.  Start/End are byte
// offsets in the input; Positional reports whether the token carries positions.
// tokenSpan 表示从文本中产生的一个词（或 n-gram）。Start/End 是输入中的字节
// 偏移量；Positional 表示该词元是否携带位置信息。
type tokenSpan struct {
	Text       string
	Start      int
	End        int
	Positional bool
}

// isCJKRune reports whether r belongs to a script commonly treated as
// unbroken for CJK n-gram expansion.  It is kept for query-side checks; the
// full Xapian unbroken-script list is in isUnbrokenScript.
// isCJKRune 报告 rune r 是否属于通常被视为无词间断点的文字系统（用于 CJK
// n-gram 扩展）。该函数用于查询侧检查；Xapian 完整的无断词文字列表见
// isUnbrokenScript。
func isCJKRune(r rune) bool {
	return unicode.Is(unicode.Han, r) ||
		unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) ||
		unicode.Is(unicode.Hangul, r)
}

// unbrokenRanges lists the inclusive ranges of scripts which Xapian treats as
// written without explicit word breaks (mirrors xapian-core/queryparser/
// word-breaker.cc's splits table).
// unbrokenRanges 列出 Xapian 认为书写时没有显式词间分隔的文字系统的闭区间
// （对应 xapian-core/queryparser/word-breaker.cc 的 splits 表）。
var unbrokenRanges = [][2]rune{
	{0x0E00, 0x0EFF},   // Thai, Lao（中文：泰语、老挝语）
	{0x1000, 0x109F},   // Myanmar（中文：缅甸语）
	{0x1100, 0x11FF},   // Hangul Jamo（中文：谚文字母）
	{0x1780, 0x17FF},   // Khmer（中文：高棉语）
	{0x19E0, 0x19FF},   // Khmer symbols（中文：高棉语符号）
	{0x2E80, 0x9FFF},   // CJK radicals through CJK unified ideographs（中文：CJK 部首至 CJK 统一汉字）
	{0xA700, 0xA71F},   // Modifier tone letters（中文：声调修饰字母）
	{0xA960, 0xA97F},   // Hangul Jamo Extended-A（中文：谚文字母扩展 A）
	{0xA9E0, 0xA9FF},   // Myanmar Extended-B（中文：缅甸语扩展 B）
	{0xAA60, 0xAA7F},   // Myanmar Extended-A（中文：缅甸语扩展 A）
	{0xAC00, 0xD7FF},   // Hangul syllables / Jamo Extended-B（中文：谚语音节/字母扩展 B）
	{0xF900, 0xFAFF},   // CJK compatibility ideographs（中文：CJK 兼容汉字）
	{0xFE30, 0xFE4F},   // CJK compatibility forms（中文：CJK 兼容形式）
	{0xFF65, 0xFFDC},   // Halfwidth Katakana/Hangul（中文：半角片假名/韩文）
	{0x1AFF0, 0x1B16F}, // Kana extensions（中文：假名扩展）
	{0x1F200, 0x1F2FF}, // Enclosed ideographic supplement（中文：带圈表意文字补充）
	{0x20000, 0x2A6DF}, // CJK Extension B（中文：CJK 扩展 B）
	{0x2A700, 0x2EE5F}, // CJK Extensions C/D/E/F/I（中文：CJK 扩展 C/D/E/F/I）
	{0x2F800, 0x2FA1F}, // CJK compatibility supplement（中文：CJK 兼容补充）
	{0x30000, 0x323AF}, // CJK Extensions G/H（中文：CJK 扩展 G/H）
}

func isUnbrokenScript(r rune) bool {
	// Binary search; ranges are sorted and disjoint.
	// 二分查找；区间已排序且互不重叠。
	lo, hi := 0, len(unbrokenRanges)
	for lo < hi {
		mid := (lo + hi) / 2
		if r < unbrokenRanges[mid][0] {
			hi = mid
		} else if r > unbrokenRanges[mid][1] {
			lo = mid + 1
		} else {
			return true
		}
	}
	return false
}

// isWordChar mirrors Xapian::Unicode::is_wordchar: letters (L*), marks (M*),
// numbers (N*) and connector punctuation (Pc, e.g. '_').
// isWordChar 对应 Xapian::Unicode::is_wordchar：字母（L*）、标记（M*）、数字（N*）
// 以及连接符标点（Pc，例如 '_'）。
func isWordChar(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r) {
		return true
	}
	return unicode.Is(unicode.Pc, r)
}

func isDecimalDigit(r rune) bool { return unicode.Is(unicode.Nd, r) }

func isUnbrokenWordChar(r rune) bool { return isUnbrokenScript(r) && isWordChar(r) }

// isASCIIUpper mirrors Xapian's U_isupper (only ASCII uppercase is considered
// for acronym detection).
// isASCIIUpper 对应 Xapian 的 U_isupper（首字母缩略词检测只考虑 ASCII 大写字母）。
func isASCIIUpper(r rune) bool { return r >= 'A' && r <= 'Z' }

// checkInfix mirrors Xapian's check_infix: returns (appended rune, allowed,
// ignored).  Curly apostrophes are normalised to ASCII '\”; zero-width joiners
// and soft hyphens are ignored.
// checkInfix 对应 Xapian 的 check_infix：返回（追加的 rune、是否允许、是否忽略）。
// 弯引号会规范化为 ASCII 单引号；零宽连接符和软连字符会被忽略。
func checkInfix(r rune) (rune, bool, bool) {
	switch r {
	case '\'', '&', 0x00B7, 0x05F4, 0x2027:
		return r, true, false
	case 0x2019, 0x201B:
		return '\'', true, false
	case 0x200C, 0x200D, 0x2060, 0xFEFF, 0x00AD:
		return 0, true, true
	default:
		return 0, false, false
	}
}

// checkInfixDigit mirrors check_infix_digit (only between decimal digits).
// checkInfixDigit 对应 check_infix_digit（仅作用于十进制数字之间）。
func checkInfixDigit(r rune) (rune, bool, bool) {
	switch r {
	case ',', '.', ';', 0x037E, 0x0589, 0x060D, 0x07F8, 0x2044, 0xFE10, 0xFE13, 0xFE14:
		return r, true, false
	case 0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF:
		return 0, true, true
	default:
		return 0, false, false
	}
}

func checkSuffix(r rune) (rune, bool) {
	if r == '+' || r == '#' {
		return r, true
	}
	return 0, false
}

// shouldStemTerm mirrors Xapian's TermGenerator should_stem(): the term's first
// character must be a letter (lowercase/titlecase/modifier/other-letter).
// shouldStemTerm 对应 Xapian 的 TermGenerator should_stem()：词项的首字符必须是
// 字母（小写/标题大写/修饰符/其他字母）。
func shouldStemTerm(term string) bool {
	rs := []rune(term)
	if len(rs) == 0 {
		return false
	}
	return unicode.IsLetter(unicode.ToLower(rs[0]))
}

// tokenizeWords implements Xapian 2.2.1's TermGenerator word extraction
// (queryparser/termgenerator_internal.cc parse_terms, without ICU word breaks):
// acronyms such as U.S.A., digit-infix separators (3.14), apostrophe/ampersand
// infixes, +/# suffixes, and optional n-gram splitting of scripts written
// without word breaks.  Positions are carried only by real words and unigrams;
// n-gram bigrams are non-positional, as in Xapian.
// tokenizeWords 实现 Xapian 2.2.1 的 TermGenerator 取词逻辑
// （queryparser/termgenerator_internal.cc 的 parse_terms，不含 ICU 断词）：
// 支持 U.S.A. 这类首字母缩略词、数字中缀分隔符（3.14）、撇号/与号中缀、
// +/# 后缀，以及可选地对无词间分隔的文字系统做 n-gram 拆分。位置信息只由
// 真正的词和一元组携带；与 Xapian 一样，n-gram 二元组不带位置。
func tokenizeWords(text string, cjkNgrams bool) []tokenSpan {
	runes := []rune(text)
	offsets := make([]int, len(runes)+1)
	for i, r := range runes {
		offsets[i+1] = offsets[i] + len(string(r))
	}
	var out []tokenSpan
	appnd := func(start, end int, term string, positional bool) {
		out = append(out, tokenSpan{
			Text: term, Start: offsets[start], End: offsets[end], Positional: positional,
		})
	}

	i := 0
	for i < len(runes) {
		if !isWordChar(runes[i]) {
			i++
			continue
		}
		start := i

		// Acronym detection: uppercase letters separated by '.' (U.S.A.).
		// 首字母缩略词检测：由 '.' 分隔的大写字母（U.S.A.）。
		if isASCIIUpper(runes[i]) {
			p := i
			var term []rune
			for {
				term = append(term, unicode.ToLower(runes[p]))
				p++
				if p >= len(runes) || runes[p] != '.' {
					break
				}
				p++
				if p >= len(runes) || !isASCIIUpper(runes[p]) {
					break
				}
			}
			if len(term) > 1 && (p >= len(runes) || !isWordChar(runes[p])) {
				appnd(start, p, string(term), true)
				i = p
				continue
			}
		}

		// N-gram expansion of an unbroken script span (FLAG_CJK_NGRAM / FLAG_NGRAMS).
		// 对无词间分隔文字系统的连续片段做 n-gram 扩展（FLAG_CJK_NGRAM / FLAG_NGRAMS）。
		if cjkNgrams && isUnbrokenWordChar(runes[i]) {
			j := i
			for j < len(runes) && isUnbrokenWordChar(runes[j]) {
				j++
			}
			for k := i; k < j; k++ {
				appnd(k, k+1, string(lowerRune(runes[k])), true) // unigram with position（中文：带位置的一元组）
				if k+1 < j {
					appnd(k, k+2, string(lowerRune(runes[k]))+string(lowerRune(runes[k+1])), false) // bigram, no position（中文：二元组，不带位置）
				}
			}
			i = j
			continue
		}

		// Regular word with infixes.
		// 带中缀的普通词。
		term := []rune{lowerRune(runes[i])}
		prev := lowerRune(runes[i])
		i++
		for i < len(runes) {
			if cjkNgrams && isUnbrokenScript(runes[i]) {
				break
			}
			if isWordChar(runes[i]) {
				prev = lowerRune(runes[i])
				term = append(term, prev)
				i++
				continue
			}
			// Try an allowed infix between two word chars.
			// 尝试两个单词字符之间允许的中缀。
			if i+1 >= len(runes) || !isWordChar(runes[i+1]) {
				break
			}
			var inf rune
			var ok, ignore bool
			if isDecimalDigit(prev) && isDecimalDigit(runes[i+1]) {
				inf, ok, ignore = checkInfixDigit(runes[i])
			} else {
				inf, ok, ignore = checkInfix(runes[i])
			}
			if !ok {
				break
			}
			if !ignore {
				term = append(term, inf)
			}
			prev = lowerRune(runes[i+1])
			term = append(term, prev)
			i += 2
		}

		// Suffixes: up to three trailing '+' or '#' characters, kept only if
		// not immediately followed by another word character.
		// 后缀：最多三个连续的 '+' 或 '#' 字符；仅当后面不再紧跟另一个单词字符时保留。
		baseLen := len(term)
		count := 0
		for i < len(runes) {
			suf, ok := checkSuffix(runes[i])
			if !ok {
				break
			}
			count++
			if count > 3 {
				term = term[:baseLen]
				break
			}
			term = append(term, suf)
			i++
		}
		if i < len(runes) && isWordChar(runes[i]) {
			term = term[:baseLen]
		}
		appnd(start, i, string(term), true)
	}
	return out
}

func lowerRune(r rune) rune { return unicode.ToLower(r) }
