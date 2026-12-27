// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: languages/algorithms/english.sbl via Snowball; languages/snowball_runtime.cc.
// English (Porter2) stemmer
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import "strings"

// stemmer is the internal interface for language stemmers used by Stem.
type stemmer interface {
	Stem(word string) string
}

// noneStemmer leaves words unchanged; it backs NewStem("none") so callers can
// disable stemming without extra nil checks (mirrors Xapian's "none").
type noneStemmer struct{}

func (noneStemmer) Stem(word string) string { return word }

// ─────────────────────────────────────────────────────────────────────────────
// English stemmer: port of the Snowball "english" algorithm exactly as vendored
// in Xapian 2.2.1 (xapian-core/languages/algorithms/english.sbl, generated
// english.cc semantics).  Words are processed as rune slices; any non-grouping
// character (e.g. CJK) behaves like a consonant, matching libxapian's runtime.
// ─────────────────────────────────────────────────────────────────────────────

type englishStemmer struct{}

func isVowelRune(r rune) bool {
	return r >= 'a' && r <= 'z' && strings.ContainsRune("aeiouy", r)
}

// isVWXY: short-syllable preceding consonant test excludes w, x and marked Y.
func isVWXY(r rune) bool { return isVowelRune(r) || r == 'w' || r == 'x' || r == 'Y' }

const validLI = "cdeghkmnrt"

// regionPrefixes: words with these starts get R1 set to the remainder of the
// word (Xapian english.sbl mark_regions exception list).
var regionPrefixes = []string{
	"gener", "commun", "arsen", "past", "univers", "later", "emerg", "organ", "inter",
}

// exceptions: whole-word special forms and invariant words (english.sbl).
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
	"sky": "sky", "news": "news", "howe": "howe",
	"atlas": "atlas", "cosmos": "cosmos", "bias": "bias", "andes": "andes",
}

var step1bExceptions = map[string]bool{
	"inn": true, "out": true, "cann": true, "herr": true, "earr": true, "even": true,
}

const yMarked = 'Y' // consonantal-Y marker used internally by the algorithm

// doublePairs are the Snowball-recognised doubled final consonants.
var doublePairs = map[string]bool{
	"bb": true, "dd": true, "ff": true, "gg": true,
	"mm": true, "nn": true, "pp": true, "rr": true, "tt": true,
}

// Stem returns the Porter2/Snowball English stem of a single word.  Input is
// expected lower-cased already (as produced by the tokenizer); ASCII upper-case
// letters are folded defensively.
func (englishStemmer) Stem(word string) string {
	if exc, ok := exceptions[word]; ok {
		return exc
	}
	rs := asciiLowerRunes([]rune(word))
	if len(rs) < 3 {
		return word // "not hop 3": two-letter-or-less words are left untouched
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

type snEnv struct {
	w      []rune // current word buffer (mutated by slices)
	c, l   int    // cursor / length
	lb     int    // lower bound of the backward section (always 0 here)
	p1, p2 int    // R1/R2 boundaries: fixed rune indices captured before edits
	yFound bool
}

func stemEnglish(in []rune) []rune {
	s := &snEnv{w: append([]rune(nil), in...), lb: 0}
	s.l = len(s.w)
	s.c = s.l
	prelude(s)
	markRegions(s)
	// Backward section operates on the whole word [lb..l).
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

func prelude(s *snEnv) {
	// Remove a leading apostrophe.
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
			markY(i) // a Y marked earlier counts as a consonant for the next test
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
func (s *snEnv) gopastSkipOutOf(pred func(rune) bool) bool {
	for s.c < s.l && !pred(s.w[s.c]) {
		s.c++
	}
	if s.c == s.l {
		return false // hit end before finding a pred char → fail exit (lab10)
	}
	s.c += 1 // caller consumes the stopping char's width
	return true
}

func (s *snEnv) gopastSkipInto(pred func(rune) bool) bool {
	for s.c < s.l && pred(s.w[s.c]) {
		s.c++
	}
	if s.c == s.l {
		return false
	}
	s.c += 1 // caller consumes the stopping char's width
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
func markRegions(s *snEnv) {
	s.p1, s.p2 = len(s.w), len(s.w) // i_p1/i_p2 default to z->l
	if pe := matchPrefixAt0(s.w); pe >= 0 {
		s.c = pe
		s.p1 = s.c
	} else {
		s.c = 0
		okA := s.gopastSkipOutOf(isVowelRune)
		okB := okA && s.gopastSkipInto(isVowelRune)
		if !okA || !okB {
			return // lab10: skip BOTH assignments (defaults stand), cursor restored below
		}
		s.p1 = s.c
	}
	okC := s.gopastSkipOutOf(isVowelRune)
	okD := okC && s.gopastSkipInto(isVowelRune)
	if okC && okD {
		s.p2 = s.c
	}
	s.c = 0 // lab10 restores; backward section sets c=l itself
}

// ── suffix helpers (longest-match-first among candidates at word end) ───────

type suffixRule struct {
	suffix string
	repl   string // "" means delete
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

var possessiveEndings = []string{"'s'", "'s", "'"}

var pluralRules = []suffixRule{
	{"sses", "ss"},
	{"ied", ""}, // special-cased below (i vs ie)
	{"ies", ""}, // ditto
	{"us", ""},  // no-op guard entries
	{"ss", ""},  // ditto
	{"s", ""},   // bare plural s (vowel-window rule inside stripTrailingS)
}

func step1aPlurals(s *snEnv) {
	// Step 0: remove trailing possessive endings ('s', 's').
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
		return // generated guard on the final character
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
	default: // bare trailing 's'
		s.stripTrailingS()
	}
}

// stripTrailingS deletes the final 's' iff the part before it (excluding the
// character immediately adjacent to it) contains a vowel — Xapian docs: gas and
// this keep the s; gaps and kiwis lose it.
func (s *snEnv) stripTrailingS() {
	n := len(s.w)
	if n < 2 || s.w[n-1] != 's' {
		return
	}
	stemPart := s.w[:n-1] // everything before the final s
	for i := 0; i < len(stemPart)-1; i++ {
		if isVowelRune(stemPart[i]) {
			s.w = s.w[:n-1]
			return
		}
	}
}

// ── Step 1b: eed/eedly, ed/edly/ing/ingly with post-deletion adjustments ────

var step1bSuffixes = []string{"eedly", "ingly", "eed", "edly", "ing", "ed"}

func step1bEdIng(s *snEnv) {
	var matched string
	for _, suf := range step1bSuffixes { // longest first within these families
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
		if pos < s.p1 {
			return
		}
		stemPart := string(s.w[:pos])
		if stemPart == "proc" || stemPart == "exc" || stemPart == "succ" {
			return // keep the eed (proceed/exceed/succeed)
		}
		s.w = append(append([]rune{}, s.w[:pos]...), []rune("ee")...)
	case "ing":
		// dying→die, tying→tie, lying→lie, vying→vie, hying→hie: the Snowball
		// "non-v atlimit" test restricts this to y at index 1 preceded by exactly
		// one non-vowel character; every other consonant+y+ing falls through to
		// the generic handler (flying→fli etc.).
		if pos == 2 && s.w[pos-1] == 'y' && !isVowelRune(s.w[0]) {
			s.w = append(append([]rune{}, s.w[:pos-1]...), []rune("ie")...)
			return // docs: then go to step 1c (the flow continues there anyway)
		}
		stemPart := string(s.w[:pos])
		if step1bExceptions[stemPart] {
			return // leave inning/outing/canning/herring/earring/evening alone
		}
		s.genericEdIng(pos)
	default: // ed / edly / ingly → generic path
		s.genericEdIng(pos)
	}
}

// genericEdIng implements the shared ed/edly/ing/ingly handling: delete when the
// stem contains a vowel, then apply the at/bl/iz → +e / undouble / short→+e chain.
func (s *snEnv) genericEdIng(pos int) {
	stem := s.w[:pos]
	// Snowball's g_v grouping contains lower-case y but NOT the marked capital Y,
	// so a consonantal Y does not satisfy the stem-vowel test.
	hasVowel := false
	for _, r := range stem {
		if isVowelRune(r) {
			hasVowel = true
			break
		}
	}
	if !hasVowel {
		return // abort the whole step (generated lab15 exit)
	}
	s.w = append([]rune{}, stem...)

	n := len(s.w)
	switch {
	case n >= 2 && isTwoOf(string(s.w[n-2:]), "at", "bl", "iz"):
		s.w = append(s.w, 'e') // luxuriat → luxuriate
	case n >= 2 && doublePairs[string(s.w[n-2:])]:
		// Undouble unless the part before the pair is exactly one char of a/e/o.
		before := s.w[:n-2]
		if len(before) == 1 && (before[0] == 'a' || before[0] == 'e' || before[0] == 'o') {
			return // add/egg/off-style forms are not undouble[d] here
		}
		s.w = s.w[:n-1]
	default:
		if !endsWithDouble(s.w) && shortAtR1Boundary(s, n) {
			s.w = append(s.w, 'e') // hop → hope (conditional on the R1 boundary)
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
func shortAtR1Boundary(s *snEnv, n int) bool {
	return s.p1 == n && rShortv(s.w[:n])
}

// rShortv mirrors the generated r_shortv(): three alternatives tried in order —
//  1. last three chars [∉{a,e,i,o,u,w,x,y,Y}][∈aeiouy][∉aeiouy],
//  2. exactly two characters: vowel then non-vowel (the "ow/on/at" case),
//  3. the whole tested region equals "past".
func rShortv(w []rune) bool {
	n := len(w)
	if n >= 3 && !isVWXY(w[n-1]) && isVowelRune(w[n-2]) && !isVowelRune(w[n-3]) {
		return true
	}
	if n == 2 && isVowelRune(w[0]) && !isVowelRune(w[1]) {
		return true // two-letter V+C forms such as "ow", "on", "at"
	}
	if equalRunes(w, []rune("past")) {
		return true
	}
	return false
}

// ── Step 1c: terminal y → i after a non-vowel (not word-initial) ────────────

func step1cY(s *snEnv) {
	n := len(s.w)
	if n < 3 {
		return // consequence of "not atlimit": only strings ≥3 can qualify
	}
	lastRune := s.w[n-1]
	if lastRune != 'y' && lastRune != yMarked {
		return
	}
	prev := s.w[n-2]
	if isVowelRune(prev) || prev == yMarked {
		return // preceded by a vowel → unchanged
	}
	s.w[n-1] = 'i'
}

// ── Steps 2–5 ────────────────────────────────────────────────────────────────

var step2Rules = []suffixRule{
	{"tional", "tion"}, {"enci", "ence"}, {"anci", "ance"}, {"abli", "able"},
	{"entli", "ent"}, {"ization", "ize"}, {"izer", "ize"},
	{"ational", "ate"}, {"ation", "ate"}, {"ator", "ate"},
	{"alism", "al"}, {"aliti", "al"}, {"alli", "al"},
	{"fulness", "ful"}, {"ousness", "ous"}, {"ousli", "ous"},
	{"iveness", "ive"}, {"iviti", "ive"},
	{"biliti", "ble"}, {"bli", "ble"},
	{"ogist", "og"}, {"ogi", ""}, // ogi: only when preceded by l (handled below)
	{"fulli", "ful"}, {"lessli", "less"},
	{"li", ""}, // delete when preceded by a valid li-ending
}

func step2(s *snEnv) {
	rule, ok := matchLongest(s.w, step2Rules)
	if !ok {
		return
	}
	pos := len(s.w) - len([]rune(rule.suffix))
	if pos < s.p1 { // not in R1 → no change
		return
	}
	switch rule.suffix {
	case "ogi":
		// Snowball turns …logi into …log (analogy→analog via step 1c + this):
		// the observed action drops only the trailing i when ogi is preceded by l.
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
	{"ful", ""}, {"ness", ""}, {"ative", ""}, // ative: extra R2 check below
}

func step3(s *snEnv) {
	rule, ok := matchLongest(s.w, step3Rules)
	if !ok {
		return
	}
	pos := len(s.w) - len([]rune(rule.suffix))
	if pos < s.p1 { // in R1 required
		return
	}
	if rule.suffix == "ative" && pos < s.p2 {
		return // ative deletes only when in R2
	}
	s.applyCut(rule)
}

var step4Rules = []suffixRule{
	{"al", ""}, {"ance", ""}, {"ence", ""}, {"er", ""}, {"ic", ""},
	{"able", ""}, {"ible", ""}, {"ant", ""}, {"ement", ""}, {"ment", ""},
	{"ent", ""}, {"ism", ""}, {"ate", ""}, {"iti", ""}, {"ous", ""},
	{"ive", ""}, {"ize", ""}, {"ion", ""}, // ion: extra s/t guard below
}

func step4(s *snEnv) {
	rule, ok := matchLongest(s.w, step4Rules)
	if !ok {
		return
	}
	pos := len(s.w) - len([]rune(rule.suffix))
	if pos < s.p2 { // not in R2 → no change
		return
	}
	switch rule.suffix {
	case "ion":
		if pos > 0 && (s.w[pos-1] == 's' || s.w[pos-1] == 't') {
			s.w = s.w[:pos]
		}
	default:
		s.applyCut(rule) // other step-4 suffixes delete unconditionally in R2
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
		ePos := n - 1
		if ePos >= s.p2 || (ePos >= s.p1 && !rShortv(s.w[:n-1])) {
			s.w = s.w[:n-1]
		}
	case 'l':
		if n-1 >= s.p2 && n >= 2 && s.w[n-2] == 'l' {
			s.w = s.w[:n-1] // undouble final ll in R2
		}
	}
}
