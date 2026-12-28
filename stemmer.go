// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: languages/algorithms/english.sbl via Snowball; languages/snowball_runtime.cc.
// English (Porter2) stemmer
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
//
// 移植自 xapian-core 2.2.1：通过 Snowball 移植自 languages/algorithms/english.sbl；
// languages/snowball_runtime.cc。
// 英文（Porter2）词干器。

package xapian

import "strings"

// stemmer is the internal interface for language stemmers used by Stem.
//
// stemmer 是 Stem 所使用的各语言词干器的内部接口。
type stemmer interface {
	Stem(word string) string
}

// noneStemmer leaves words unchanged; it backs NewStem("none") so callers can
// disable stemming without extra nil checks (mirrors Xapian's "none").
//
// noneStemmer 原样保留单词；它支撑 NewStem("none")，使调用方可以
// 禁用词干化而无需额外的 nil 检查（对应 Xapian 的 "none"）。
type noneStemmer struct{}

func (noneStemmer) Stem(word string) string { return word }

// ─────────────────────────────────────────────────────────────────────────────
// English stemmer: port of the Snowball "english" algorithm exactly as vendored
// in Xapian 2.2.1 (xapian-core/languages/algorithms/english.sbl, generated
// english.cc semantics).  Words are processed as rune slices; any non-grouping
// character (e.g. CJK) behaves like a consonant, matching libxapian's runtime.
// ─────────────────────────────────────────────────────────────────────────────
//
// 英文词干器：逐字移植 Xapian 2.2.1 内置的 Snowball "english" 算法
// （xapian-core/languages/algorithms/english.sbl，生成代码 english.cc 的语义）。
// 单词以 rune 切片处理；任何非分组字符（例如 CJK）都表现得像辅音，
// 与 libxapian 运行时一致。
// ─────────────────────────────────────────────────────────────────────────────

type englishStemmer struct{}

func isVowelRune(r rune) bool {
	return r >= 'a' && r <= 'z' && strings.ContainsRune("aeiouy", r)
}

// isVWXY: short-syllable preceding consonant test excludes w, x and marked Y.
//
// isVWXY：短音节前置辅音测试排除 w、x 与标记过的 Y。
func isVWXY(r rune) bool { return isVowelRune(r) || r == 'w' || r == 'x' || r == 'Y' }

const validLI = "cdeghkmnrt"

// regionPrefixes: words with these starts get R1 set to the remainder of the
// word (Xapian english.sbl mark_regions exception list).
//
// regionPrefixes：以这些前缀开头的词，其 R1 设为该前缀之后的
// 其余部分（Xapian english.sbl 的 mark_regions 例外列表）。
var regionPrefixes = []string{
	"gener", "commun", "arsen", "past", "univers", "later", "emerg", "organ", "inter",
}

// exceptions: whole-word special forms and invariant words (english.sbl).
//
// exceptions：整词特殊形式与不变词（english.sbl）。
var exceptions = map[string]string{
	"skis":   "ski",
	"skies":  "sky",
	"idly":   "idl",
	"gently": "gentl",
	"ugly":   "ugli",
	"early":  "earli",
	"only":   "onli",
	"singly": "singl",
	// invariant forms:
	//
	// 不变形式：
	"sky": "sky", "news": "news", "howe": "howe",
	"atlas": "atlas", "cosmos": "cosmos", "bias": "bias", "andes": "andes",
}

var step1bExceptions = map[string]bool{
	"inn": true, "out": true, "cann": true, "herr": true, "earr": true, "even": true,
}

const yMarked = 'Y' // consonantal-Y marker used internally by the algorithm（中文：算法内部使用的辅音 Y 标记）

// doublePairs are the Snowball-recognised doubled final consonants.
//
// doublePairs 是 Snowball 认可的词尾双写辅音。
var doublePairs = map[string]bool{
	"bb": true, "dd": true, "ff": true, "gg": true,
	"mm": true, "nn": true, "pp": true, "rr": true, "tt": true,
}

// Stem returns the Porter2/Snowball English stem of a single word.  Input is
// expected lower-cased already (as produced by the tokenizer); ASCII upper-case
// letters are folded defensively.
//
// Stem 返回单个单词的 Porter2/Snowball 英文词干。输入预期
// 已为小写（由分词器产生）；ASCII 大写字母会被
// 防御性地折叠为小写。
func (englishStemmer) Stem(word string) string {
	if exc, ok := exceptions[word]; ok {
		return exc
	}
	rs := asciiLowerRunes([]rune(word))
	if len(rs) < 3 {
		return word // "not hop 3": two-letter-or-less words are left untouched（中文："not hop 3"：两个字母及以下的单词保持原样）
	}
	rs = stemEnglish(rs)
	return string(rs)
}

func asciiLowerRunes(in []rune) []rune {
	out := make([]rune, len(in))
	for i, r := range in {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		out[i] = r
	}
	return out
}

// ── cursor environment mirroring the generated algorithm's state ────────────
//
// ── 镜像生成算法状态的游标环境 ──────────────────────────────────────────────

type snEnv struct {
	w      []rune // current word buffer (mutated by slices)（中文：当前单词缓冲区（由切片操作修改））
	c, l   int    // cursor / length（中文：游标 / 长度）
	lb     int    // lower bound of the backward section (always 0 here)（中文：向后部分的下界（此处恒为 0））
	p1, p2 int    // R1/R2 boundaries: fixed rune indices captured before edits（中文：R1/R2 边界：在编辑前捕获的固定 rune 索引）
	yFound bool
}

func stemEnglish(in []rune) []rune {
	s := &snEnv{w: append([]rune(nil), in...), lb: 0}
	s.l = len(s.w)
	s.c = s.l
	prelude(s)
	markRegions(s)
	// Backward section operates on the whole word [lb..l).
	//
	// 向后部分在整个单词 [lb..l) 上操作。
	step1aPlurals(s)
	step1bEdIng(s)
	step1cY(s)
	step2(s)
	step3(s)
	step4(s)
	step5(s)
	postlude(s)
	return s.w
}

// ── prelude / postlude / regions ─────────────────────────────────────────────
//
// ── 前奏 / 尾声 / 区域 ────────────────────────────────────────────────────────

func prelude(s *snEnv) {
	// Remove a leading apostrophe.
	//
	// 去除开头的撇号。
	if len(s.w) > 0 && s.w[0] == '\'' {
		s.w = s.w[1:]
	}
	markY := func(i int) {
		if s.w[i] == 'y' {
			s.w[i] = yMarked
			s.yFound = true
		}
	}
	if len(s.w) > 0 && s.w[0] == 'y' {
		markY(0)
	}
	for i := 1; i < len(s.w); i++ {
		if isVowelRune(s.w[i-1]) && s.w[i] == 'y' {
			markY(i) // a Y marked earlier counts as a consonant for the next test（中文：之前标记过的 Y 在下次测试中按辅音计算）
		}
	}
}

func postlude(s *snEnv) {
	if !s.yFound {
		return
	}
	for i, r := range s.w {
		if r == yMarked {
			s.w[i] = 'y'
		}
	}
}

// gopast helpers replicate the generated-code pattern: consume the maximal run
// of chars matching (or not matching) the predicate, then also consume ONE more
// char beyond it; report false when the word ends first (C's ret<0 path).
//
// gopast 辅助函数复现生成代码的模式：消耗匹配（或不匹配）谓词的
// 最长连续字符，然后再多消耗一个字符；当单词先结束时报 false
// （C 的 ret<0 路径）。
func (s *snEnv) gopastSkipOutOf(pred func(rune) bool) bool {
	for s.c < s.l && !pred(s.w[s.c]) {
		s.c++
	}
	if s.c == s.l {
		return false // hit end before finding a pred char → fail exit (lab10)（中文：找到 pred 字符前就到达末尾 → 失败退出（lab10））
	}
	s.c += 1 // caller consumes the stopping char's width（中文：调用方消耗停止字符的宽度）
	return true
}

func (s *snEnv) gopastSkipInto(pred func(rune) bool) bool {
	for s.c < s.l && pred(s.w[s.c]) {
		s.c++
	}
	if s.c == s.l {
		return false
	}
	s.c += 1 // caller consumes the stopping char's width（中文：调用方消耗停止字符的宽度）
	return true
}

func matchPrefixAt0(w []rune) int {
	for _, pre := range regionPrefixes {
		pr := []rune(pre)
		if len(w) >= len(pr) && equalRunes(w[:len(pr)], pr) {
			return len(pr)
		}
	}
	return -1
}

// markRegions computes R1/R2 boundaries.  Failure paths mirror the generated
// control flow: an early failure during the A/B phase leaves BOTH p1 and p2 at
// the word end; a C/D failure afterwards keeps p1 but resets p2.
//
// markRegions 计算 R1/R2 边界。失败路径与生成代码的
// 控制流一致：A/B 阶段的提前失败会让 p1 和 p2 都停留在
// 单词末尾；之后的 C/D 失败保留 p1 但重置 p2。
func markRegions(s *snEnv) {
	s.p1, s.p2 = len(s.w), len(s.w) // i_p1/i_p2 default to z->l（中文：i_p1/i_p2 默认设为 z->l）
	if pe := matchPrefixAt0(s.w); pe >= 0 {
		s.c = pe
		s.p1 = s.c
	} else {
		s.c = 0
		okA := s.gopastSkipOutOf(isVowelRune)
		okB := okA && s.gopastSkipInto(isVowelRune)
		if !okA || !okB {
			return // lab10: skip BOTH assignments (defaults stand), cursor restored below（中文：lab10：跳过两处赋值（保持默认值），游标在下方恢复）
		}
		s.p1 = s.c
	}
	okC := s.gopastSkipOutOf(isVowelRune)
	okD := okC && s.gopastSkipInto(isVowelRune)
	if okC && okD {
		s.p2 = s.c
	}
	s.c = 0 // lab10 restores; backward section sets c=l itself（中文：lab10 恢复游标；向后部分自行设置 c=l）
}

// ── suffix helpers (longest-match-first among candidates at word end) ───────
//
// ── 后缀辅助函数（在词尾候选中优先最长匹配） ────────────────────────────────

type suffixRule struct {
	suffix string
	repl   string // "" means delete（中文："" 表示删除）
}

func hasSuffixRunes(w []rune, suf string) bool {
	sr := []rune(suf)
	return len(w) >= len(sr) && equalRunes(w[len(w)-len(sr):], sr)
}

func equalRunes(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// matchLongest returns the longest rule whose suffix matches at end of w; ties
// resolve to the earlier-listed entry.
//
// matchLongest 返回后缀在 w 末尾匹配的最长规则；长度相同时
// 取列表中靠前的条目。
func matchLongest(w []rune, rules []suffixRule) (suffixRule, bool) {
	best := -1
	for i, r := range rules {
		if hasSuffixRunes(w, r.suffix) && (best == -1 || len(r.suffix) > len(rules[best].suffix)) {
			best = i
		}
	}
	if best == -1 {
		return suffixRule{}, false
	}
	return rules[best], true
}

func (s *snEnv) applyCut(rule suffixRule) {
	pos := len(s.w) - len([]rune(rule.suffix))
	s.w = append(append([]rune{}, s.w[:pos]...), []rune(rule.repl)...)
}

// ── Step 1a: apostrophes then plurals ───────────────────────────────────────
//
// ── 步骤 1a：撇号，然后是复数 ────────────────────────────────────────────────

var possessiveEndings = []string{"'s'", "'s", "'"}

var pluralRules = []suffixRule{
	{"sses", "ss"},
	{"ied", ""}, // special-cased below (i vs ie)（中文：下方特殊处理（i 与 ie））
	{"ies", ""}, // ditto（中文：同上）
	{"us", ""},  // no-op guard entries（中文：空操作保护条目）
	{"ss", ""},  // ditto（中文：同上）
	{"s", ""},   // bare plural s (vowel-window rule inside stripTrailingS)（中文：裸复数 s（stripTrailingS 内的元音窗口规则））
}

func step1aPlurals(s *snEnv) {
	// Step 0: remove trailing possessive endings ('s', 's').
	//
	// 步骤 0：去除词尾的所有格结尾（'s、's）。
	for _, e := range possessiveEndings {
		if hasSuffixRunes(s.w, e) {
			s.w = s.w[:len(s.w)-len([]rune(e))]
			break
		}
	}
	if len(s.w) == 0 {
		return
	}
	if last := s.w[len(s.w)-1]; last != 'd' && last != 's' {
		return // generated guard on the final character（中文：生成代码对最后一个字符的守卫）
	}
	rule, ok := matchLongest(s.w, pluralRules)
	if !ok {
		return
	}
	switch rule.suffix {
	case "sses":
		s.applyCut(suffixRule{suffix: "sses", repl: "ss"})
	case "ied", "ies":
		pos := len(s.w) - len([]rune(rule.suffix))
		if pos >= 2 {
			s.w = append(append([]rune{}, s.w[:pos]...), 'i')
		} else {
			s.w = append(append([]rune{}, s.w[:pos]...), []rune("ie")...)
		}
	case "us", "ss":
		// do nothing
		//
		// 不做任何事
	default: // bare trailing 's'（中文：裸的尾部 's'）
		s.stripTrailingS()
	}
}

// stripTrailingS deletes the final 's' iff the part before it (excluding the
// character immediately adjacent to it) contains a vowel — Xapian docs: gas and
// this keep the s; gaps and kiwis lose it.
//
// stripTrailingS 当且仅当最后一个 's' 之前的部分（排除紧邻它的
// 那个字符）含有元音时，才删除这个 's' —— Xapian 文档：gas 和
// this 保留 s；gaps 和 kiwis 则去掉它。
func (s *snEnv) stripTrailingS() {
	n := len(s.w)
	if n < 2 || s.w[n-1] != 's' {
		return
	}
	stemPart := s.w[:n-1] // everything before the final s（中文：最后一个 s 之前的全部内容）
	for i := 0; i < len(stemPart)-1; i++ {
		if isVowelRune(stemPart[i]) {
			s.w = s.w[:n-1]
			return
		}
	}
}

// ── Step 1b: eed/eedly, ed/edly/ing/ingly with post-deletion adjustments ────
//
// ── 步骤 1b：eed/eedly、ed/edly/ing/ingly，删除后还会做调整 ──────────────────

var step1bSuffixes = []string{"eedly", "ingly", "eed", "edly", "ing", "ed"}

func step1bEdIng(s *snEnv) {
	var matched string
	for _, suf := range step1bSuffixes { // longest first within these families（中文：这些后缀族内部按最长优先）
		if hasSuffixRunes(s.w, suf) {
			matched = suf
			break
		}
	}
	if matched == "" {
		return
	}
	pos := len(s.w) - len([]rune(matched))

	switch matched {
	case "eed", "eedly":
		// Replace by ee only when the suffix is in R1 and not proc/exc/succ.
		//
		// 仅当后缀位于 R1 且不是 proc/exc/succ 时，才替换为 ee。
		if pos < s.p1 {
			return
		}
		stemPart := string(s.w[:pos])
		if stemPart == "proc" || stemPart == "exc" || stemPart == "succ" {
			return // keep the eed (proceed/exceed/succeed)（中文：保留 eed（proceed/exceed/succeed））
		}
		s.w = append(append([]rune{}, s.w[:pos]...), []rune("ee")...)
	case "ing":
		// dying→die, tying→tie, lying→lie, vying→vie, hying→hie: the Snowball
		// "non-v atlimit" test restricts this to y at index 1 preceded by exactly
		// one non-vowel character; every other consonant+y+ing falls through to
		// the generic handler (flying→fli etc.).
		//
		// dying→die、tying→tie、lying→lie、vying→vie、hying→hie：Snowball 的
		// "non-v atlimit" 测试把它限制为索引 1 处的 y 且前面恰好有一个
		// 非元音字符；其他所有 consonant+y+ing 都落入
		// 通用处理（flying→fli 等）。
		if pos == 2 && s.w[pos-1] == 'y' && !isVowelRune(s.w[0]) {
			s.w = append(append([]rune{}, s.w[:pos-1]...), []rune("ie")...)
			return // docs: then go to step 1c (the flow continues there anyway)（中文：文档：然后进入步骤 1c（流程本来也会继续到那里））
		}
		stemPart := string(s.w[:pos])
		if step1bExceptions[stemPart] {
			return // leave inning/outing/canning/herring/earring/evening alone（中文：保持 inning/outing/canning/herring/earring/evening 不变）
		}
		s.genericEdIng(pos)
	default: // ed / edly / ingly → generic path（中文：ed / edly / ingly → 通用路径）
		s.genericEdIng(pos)
	}
}

// genericEdIng implements the shared ed/edly/ing/ingly handling: delete when the
// stem contains a vowel, then apply the at/bl/iz → +e / undouble / short→+e chain.
//
// genericEdIng 实现 ed/edly/ing/ingly 共享的处理：当词干
// 含有元音时删除后缀，然后应用 at/bl/iz → +e / 去除双写 / 短音节→+e 的链条。
func (s *snEnv) genericEdIng(pos int) {
	stem := s.w[:pos]
	// Snowball's g_v grouping contains lower-case y but NOT the marked capital Y,
	// so a consonantal Y does not satisfy the stem-vowel test.
	//
	// Snowball 的 g_v 分组包含小写 y，但不包含标记过的大写 Y，
	// 因此辅音 Y 不满足词干元音测试。
	hasVowel := false
	for _, r := range stem {
		if isVowelRune(r) {
			hasVowel = true
			break
		}
	}
	if !hasVowel {
		return // abort the whole step (generated lab15 exit)（中文：中止整个步骤（生成代码 lab15 退出））
	}
	s.w = append([]rune{}, stem...)

	n := len(s.w)
	switch {
	case n >= 2 && isTwoOf(string(s.w[n-2:]), "at", "bl", "iz"):
		s.w = append(s.w, 'e') // luxuriat → luxuriate（中文：luxuriat → luxuriate）
	case n >= 2 && doublePairs[string(s.w[n-2:])]:
		// Undouble unless the part before the pair is exactly one char of a/e/o.
		// 去掉双写字母，除非双写对之前的部分恰好是 a/e/o 中的一个单字符。
		before := s.w[:n-2]
		if len(before) == 1 && (before[0] == 'a' || before[0] == 'e' || before[0] == 'o') {
			return // add/egg/off-style forms are not undouble[d] here（中文：add/egg/off 这类形式在这里不去除双写）
		}
		s.w = s.w[:n-1]
	default:
		if !endsWithDouble(s.w) && shortAtR1Boundary(s, n) {
			s.w = append(s.w, 'e') // hop → hope (conditional on the R1 boundary)（中文：hop → hope（取决于 R1 边界））
		}
	}
}

func isTwoOf(word string, options ...string) bool {
	for _, o := range options {
		if word == o {
			return true
		}
	}
	return false
}

func endsWithDouble(w []rune) bool {
	return len(w) >= 2 && doublePairs[string(w[len(w)-2:])]
}

// shortAtR1Boundary mirrors the generated case3 condition (`z->c == i_p1` plus
// r_shortv): add 'e' only when the truncated word ends exactly at the R1
// boundary and its tail is a short syllable.
//
// shortAtR1Boundary 对应生成代码的 case3 条件（`z->c == i_p1` 加上
// r_shortv）：仅当截断后的单词恰好结束于 R1 边界且其
// 尾部是短音节时才添加 'e'。
func shortAtR1Boundary(s *snEnv, n int) bool {
	return s.p1 == n && rShortv(s.w[:n])
}

// rShortv mirrors the generated r_shortv(): three alternatives tried in order —
//  1. last three chars [∉{a,e,i,o,u,w,x,y,Y}][∈aeiouy][∉aeiouy],
//  2. exactly two characters: vowel then non-vowel (the "ow/on/at" case),
//  3. the whole tested region equals "past".
//
// rShortv 对应生成代码的 r_shortv()：按顺序尝试三种备选——
//  1. 最后三个字符 [∉{a,e,i,o,u,w,x,y,Y}][∈aeiouy][∉aeiouy]，
//  2. 恰好两个字符：元音后接非元音（"ow/on/at" 情形），
//  3. 整个被测区域等于 "past"。
func rShortv(w []rune) bool {
	n := len(w)
	if n >= 3 && !isVWXY(w[n-1]) && isVowelRune(w[n-2]) && !isVowelRune(w[n-3]) {
		return true
	}
	if n == 2 && isVowelRune(w[0]) && !isVowelRune(w[1]) {
		return true // two-letter V+C forms such as "ow", "on", "at"（中文：两个字母的 V+C 形式，例如 "ow"、"on"、"at"）
	}
	if equalRunes(w, []rune("past")) {
		return true
	}
	return false
}

// ── Step 1c: terminal y → i after a non-vowel (not word-initial) ────────────
//
// ── 步骤 1c：非元音之后的词尾 y → i（非词首） ────────────────────────────────

func step1cY(s *snEnv) {
	n := len(s.w)
	if n < 3 {
		return // consequence of "not atlimit": only strings ≥3 can qualify（中文："not atlimit" 的结果：只有 ≥3 个字符的字符串才可能符合）
	}
	lastRune := s.w[n-1]
	if lastRune != 'y' && lastRune != yMarked {
		return
	}
	prev := s.w[n-2]
	if isVowelRune(prev) || prev == yMarked {
		return // preceded by a vowel → unchanged（中文：前面是元音 → 保持不变）
	}
	s.w[n-1] = 'i'
}

// ── Steps 2–5 ────────────────────────────────────────────────────────────────
//
// ── 步骤 2–5 ────────────────────────────────────────────────────────────────

var step2Rules = []suffixRule{
	{"tional", "tion"}, {"enci", "ence"}, {"anci", "ance"}, {"abli", "able"},
	{"entli", "ent"}, {"ization", "ize"}, {"izer", "ize"},
	{"ational", "ate"}, {"ation", "ate"}, {"ator", "ate"},
	{"alism", "al"}, {"aliti", "al"}, {"alli", "al"},
	{"fulness", "ful"}, {"ousness", "ous"}, {"ousli", "ous"},
	{"iveness", "ive"}, {"iviti", "ive"},
	{"biliti", "ble"}, {"bli", "ble"},
	{"ogist", "og"}, {"ogi", ""}, // ogi: only when preceded by l (handled below)（中文：ogi：仅当前面是 l 时处理（见下方））
	{"fulli", "ful"}, {"lessli", "less"},
	{"li", ""}, // delete when preceded by a valid li-ending（中文：当前面是合法的 li 结尾时删除）
}

func step2(s *snEnv) {
	rule, ok := matchLongest(s.w, step2Rules)
	if !ok {
		return
	}
	pos := len(s.w) - len([]rune(rule.suffix))
	if pos < s.p1 { // not in R1 → no change（中文：不在 R1 → 不变）
		return
	}
	switch rule.suffix {
	case "ogi":
		// Snowball turns …logi into …log (analogy→analog via step 1c + this):
		// the observed action drops only the trailing i when ogi is preceded by l.
		//
		// Snowball 把 …logi 变成 …log（analogy→analog 经由步骤 1c 和这里）：
		// 实际动作是在 ogi 前面是 l 时只去掉末尾的 i。
		if pos == 0 || s.w[pos-1] != 'l' {
			return
		}
		s.w = s.w[:len(s.w)-1]
	case "li":
		if pos == 0 || !strings.ContainsRune(validLI, s.w[pos-1]) {
			return
		}
		s.w = s.w[:pos]
	default:
		s.applyCut(rule)
	}
}

var step3Rules = []suffixRule{
	{"tional", "tion"}, {"ational", "ate"}, {"alize", "al"},
	{"icate", "ic"}, {"iciti", "ic"}, {"ical", "ic"},
	{"ful", ""}, {"ness", ""}, {"ative", ""}, // ative: extra R2 check below（中文：ative：下方有额外的 R2 检查）
}

func step3(s *snEnv) {
	rule, ok := matchLongest(s.w, step3Rules)
	if !ok {
		return
	}
	pos := len(s.w) - len([]rune(rule.suffix))
	if pos < s.p1 { // in R1 required（中文：必须在 R1 中）
		return
	}
	if rule.suffix == "ative" && pos < s.p2 {
		return // ative deletes only when in R2（中文：ative 仅在 R2 中才删除）
	}
	s.applyCut(rule)
}

var step4Rules = []suffixRule{
	{"al", ""}, {"ance", ""}, {"ence", ""}, {"er", ""}, {"ic", ""},
	{"able", ""}, {"ible", ""}, {"ant", ""}, {"ement", ""}, {"ment", ""},
	{"ent", ""}, {"ism", ""}, {"ate", ""}, {"iti", ""}, {"ous", ""},
	{"ive", ""}, {"ize", ""}, {"ion", ""}, // ion: extra s/t guard below（中文：ion：下方有额外的 s/t 守卫）
}

func step4(s *snEnv) {
	rule, ok := matchLongest(s.w, step4Rules)
	if !ok {
		return
	}
	pos := len(s.w) - len([]rune(rule.suffix))
	if pos < s.p2 { // not in R2 → no change（中文：不在 R2 → 不变）
		return
	}
	switch rule.suffix {
	case "ion":
		if pos > 0 && (s.w[pos-1] == 's' || s.w[pos-1] == 't') {
			s.w = s.w[:pos]
		}
	default:
		s.applyCut(rule) // other step-4 suffixes delete unconditionally in R2（中文：其他步骤 4 后缀在 R2 中无条件删除）
	}
}

func step5(s *snEnv) {
	n := len(s.w)
	if n == 0 {
		return
	}
	switch s.w[n-1] {
	case 'e':
		// Delete if in R2, or in R1 and not preceded by a short syllable.
		//
		// 在 R2 中则删除；或者位于 R1 且前面不是短音节时也删除。
		ePos := n - 1
		if ePos >= s.p2 || (ePos >= s.p1 && !rShortv(s.w[:n-1])) {
			s.w = s.w[:n-1]
		}
	case 'l':
		if n-1 >= s.p2 && n >= 2 && s.w[n-2] == 'l' {
			s.w = s.w[:n-1] // undouble final ll in R2（中文：在 R2 中去除末尾双写 ll）
		}
	}
}
