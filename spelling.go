// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/database.cc, spell/, languages/spelling/.
// spelling correction
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：api/database.cc、spell/、languages/spelling/。
// 拼写纠正。

package xapian

// Spelling dictionary and synonym-table APIs.  These mirror Xapian 2.x's
// Database::get_spelling_suggestion / spellings_begin and
// WritableDatabase::add_spelling / add_synonym family.  In this Go binding the
// iterator-based APIs are exposed as sorted slices, which is idiomatic Go and
// covered by the same threading rules as the rest of Database.
// 拼写词典与同义词表 API。它们对应 Xapian 2.x 的
// Database::get_spelling_suggestion / spellings_begin 以及
// WritableDatabase::add_spelling / add_synonym 系列方法。在本 Go 绑定中，
// 基于迭代器的 API 以有序切片暴露，这符合 Go 的惯用风格，
// 并遵循与 Database 其余部分相同的线程规则。

func (db *Database) extraStorage() (extraStorage, error) {
	if err := db.check(); err != nil {
		return nil, err
	}
	ex, ok := db.st.(extraStorage)
	if !ok {
		return nil, newError("UnsupportedOperationError", "this database does not support spelling/synonym tables")
	}
	return ex, nil
}

// AddSpelling adds word to the spelling dictionary, increasing its frequency by
// freqInc (default 1).  Changes become visible immediately on this handle and
// are persisted by Commit, matching add_document() semantics.
// AddSpelling 将 word 加入拼写词典，并把其词频增加 freqInc（默认 1）。
// 改动在当前句柄上立即可见，并由 Commit 持久化，与 add_document() 的语义一致。
func (db *Database) AddSpelling(word string, freqInc ...uint32) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	// Xapian's spelling table ignores single-character words.
	// Xapian 的拼写表会忽略单字符单词。
	if len(word) <= 1 {
		return nil
	}
	ex, err := db.extraStorage()
	if err != nil {
		return err
	}
	inc := uint32(1)
	if len(freqInc) > 0 {
		inc = freqInc[0]
	}
	return ex.AddSpelling(word, inc)
}

// RemoveSpelling decreases a word's frequency by freqDec (default 1).  If the
// frequency would drop to zero or below, the word is removed.  The returned
// value is the unused part of freqDec (zero unless the word's frequency was
// smaller than freqDec), matching Xapian's remove_spelling().
// RemoveSpelling 将单词的词频减少 freqDec（默认 1）。若词频降到零或以下，
// 该单词会被移除。返回值是 freqDec 中未使用的部分（除非该单词的词频小于
// freqDec，否则为零），与 Xapian 的 remove_spelling() 一致。
func (db *Database) RemoveSpelling(word string, freqDec ...uint32) (uint, error) {
	if err := db.checkWritable(); err != nil {
		return 0, err
	}
	dec := uint32(1)
	if len(freqDec) > 0 {
		dec = freqDec[0]
	}
	if len(word) <= 1 {
		return uint(dec), nil
	}
	ex, err := db.extraStorage()
	if err != nil {
		return 0, err
	}
	unused, err := ex.RemoveSpelling(word, dec)
	return uint(unused), err
}

// Spellings returns all spelling-dictionary words with their frequencies,
// sorted by word ascending.
// Spellings 返回拼写词典中所有单词及其词频，按单词升序排列。
func (db *Database) Spellings() ([]Spelling, error) {
	ex, err := db.extraStorage()
	if err != nil {
		return nil, err
	}
	entries := ex.Spellings()
	out := make([]Spelling, 0, len(entries))
	for _, e := range entries {
		if len(e.Word) <= 1 {
			continue
		}
		out = append(out, Spelling{Word: e.Word, Freq: e.Freq})
	}
	return out, nil
}

// GetSpellingSuggestion returns a suggested correction for word, or "" when
// none is found.  maxEditDistance defaults to 2 and is capped, like Xapian, at
// len(word)-1.  An edit is an insertion, deletion, substitution or adjacent
// transposition.  The candidate search mirrors Xapian 2.2.1's selection rule:
// among words within the edit bound, prefer the lowest edit distance and then
// the highest frequency; a suggestion is suppressed when the original word
// exists in the dictionary with at least the best correction's frequency.
// GetSpellingSuggestion 返回 word 的建议纠正，找不到时返回 ""。
// maxEditDistance 默认为 2，并像 Xapian 一样限制在 len(word)-1 以内。
// 一次编辑是指插入、删除、替换或相邻换位。候选搜索遵循 Xapian 2.2.1 的选择规则：
// 在编辑距离上限内的单词中，优先选择编辑距离最小的，其次选择词频最高的；
// 当原单词存在于词典中且词频不低于最佳纠正词时，不给出建议。
func (db *Database) GetSpellingSuggestion(word string, maxEditDistance ...uint) (string, error) {
	ex, err := db.extraStorage()
	if err != nil {
		return "", err
	}
	runes := []rune(word)
	if len(word) <= 1 {
		return "", nil
	}
	maxDist := uint(2)
	if len(maxEditDistance) > 0 {
		maxDist = maxEditDistance[0]
	}
	if maxDist == 0 {
		return "", nil
	}
	if limit := uint(len(word) - 1); maxDist > limit {
		maxDist = limit
	}
	queryFrags := spellingQueryFragments(word)
	entries := ex.Spellings()
	bestDist := int(maxDist)
	bestFreq := uint32(0)
	exactFreq := uint32(0)
	result := ""
	for _, e := range entries {
		// Xapian only considers candidates retrieved by the spelling table's
		// head/tail/bookend/trigram fragments.
		// Xapian 只考虑通过拼写表的 head/tail/bookend/trigram 片段检索到的候选词。
		if !sharesSpellingFragment(queryFrags, e.Word) {
			continue
		}
		// Quick length filter (a single edit changes length by at most 1).
		// 快速长度过滤（单次编辑至多让长度改变 1）。
		if d := len([]rune(e.Word)) - len(runes); d > bestDist || -d > bestDist {
			continue
		}
		d := editDistance(runes, []rune(e.Word), bestDist)
		if d > bestDist {
			continue
		}
		if d == 0 {
			// Xapian keeps scanning after an exact match: a more frequent
			// (albeit misspelled) neighbour can still be the better suggestion.
			// Xapian 在精确匹配后仍继续扫描：一个词频更高
			// （尽管拼写错误）的邻近词仍可能是更好的建议。
			exactFreq = e.Freq
			continue
		}
		if d < bestDist || e.Freq > bestFreq {
			result = e.Word
			bestDist = d
			bestFreq = e.Freq
		}
	}
	if bestFreq < exactFreq {
		return "", nil
	}
	return result, nil
}

// spellingWordFragments returns the fragment keys Xapian indexes for a word in
// its spelling table (glass_spelling.cc toggle_word): head (H + first 2 bytes),
// tail (T + last 2 bytes), bookends for 2-4 byte words (B + first + last), and
// middle trigrams (M + 3 bytes).  Keys are byte strings, as in Xapian.
// spellingWordFragments 返回 Xapian 在拼写表中为某个单词建立索引的片段键
// （glass_spelling.cc toggle_word）：head（H + 前 2 字节）、
// tail（T + 后 2 字节）、2–4 字节单词的 bookend（B + 首字节 + 末字节），
// 以及中间 trigram（M + 3 字节）。键是字节串，与 Xapian 相同。
func spellingWordFragments(word string) map[string]struct{} {
	out := make(map[string]struct{})
	n := len(word)
	if n <= 1 {
		return out
	}
	out["H"+word[:2]] = struct{}{}
	out["T"+word[n-2:]] = struct{}{}
	if n <= 4 {
		out["B"+word[:1]+word[n-1:]] = struct{}{}
	}
	if n > 2 {
		for start := 0; start <= n-3; start++ {
			out["M"+word[start:start+3]] = struct{}{}
		}
	}
	return out
}

// spellingQueryFragments returns the fragments queried by
// GlassSpellingTable::open_termlist, including Xapian's special transposed
// fragments for 2- and 3-byte words.
// spellingQueryFragments 返回 GlassSpellingTable::open_termlist 会查询的片段，
// 包括 Xapian 为 2 字节和 3 字节单词提供的特殊换位片段。
func spellingQueryFragments(word string) map[string]struct{} {
	out := spellingWordFragments(word)
	n := len(word)
	if n == 3 {
		out["M"+word[1:2]+word[0:1]+word[2:3]] = struct{}{} // ABC -> BAC（中文：ABC 换位为 BAC）
		out["M"+word[0:1]+word[2:3]+word[1:2]] = struct{}{} // ABC -> ACB（中文：ABC 换位为 ACB）
	} else if n == 2 {
		rev := word[1:2] + word[0:1]
		out["H"+rev] = struct{}{}
		out["T"+rev] = struct{}{}
	}
	return out
}

// sharesSpellingFragment reports whether any fragment Xapian would index for
// word is in queryFrags.
// sharesSpellingFragment 报告 Xapian 会为 word 建立的任何片段是否在 queryFrags 中。
func sharesSpellingFragment(queryFrags map[string]struct{}, word string) bool {
	n := len(word)
	if n <= 1 {
		return false
	}
	check := func(k string) bool {
		_, ok := queryFrags[k]
		return ok
	}
	if check("H" + word[:2]) {
		return true
	}
	if check("T" + word[n-2:]) {
		return true
	}
	if n <= 4 && check("B"+word[:1]+word[n-1:]) {
		return true
	}
	if n > 2 {
		for start := 0; start <= n-3; start++ {
			if check("M" + word[start:start+3]) {
				return true
			}
		}
	}
	return false
}

// AddSynonym adds synonym for term.  Adding an existing synonym is a no-op.
// AddSynonym 为 term 添加同义词 synonym。添加已存在的同义词是空操作。
func (db *Database) AddSynonym(term, synonym string) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	ex, err := db.extraStorage()
	if err != nil {
		return err
	}
	return ex.AddSynonym(term, synonym)
}

// RemoveSynonym removes synonym from term.  Removing a non-existent synonym is
// a no-op.
// RemoveSynonym 从 term 移除同义词 synonym。移除不存在的同义词是空操作。
func (db *Database) RemoveSynonym(term, synonym string) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	ex, err := db.extraStorage()
	if err != nil {
		return err
	}
	return ex.RemoveSynonym(term, synonym)
}

// ClearSynonyms removes all synonyms for term.
// ClearSynonyms 移除 term 的所有同义词。
func (db *Database) ClearSynonyms(term string) error {
	if err := db.checkWritable(); err != nil {
		return err
	}
	ex, err := db.extraStorage()
	if err != nil {
		return err
	}
	return ex.ClearSynonyms(term)
}

// Synonyms returns the synonyms registered for term, sorted ascending.
// Synonyms 返回为 term 登记的同义词，按升序排列。
func (db *Database) Synonyms(term string) ([]string, error) {
	ex, err := db.extraStorage()
	if err != nil {
		return nil, err
	}
	return ex.Synonyms(term), nil
}

// SynonymKeys returns the terms that have synonyms.  If prefix is given, only
// terms starting with that prefix are returned.  The result is sorted.
// SynonymKeys 返回拥有同义词的 term。若给出 prefix，则只返回
// 以该前缀开头的 term。结果有序。
func (db *Database) SynonymKeys(prefix ...string) ([]string, error) {
	ex, err := db.extraStorage()
	if err != nil {
		return nil, err
	}
	keys := ex.SynonymKeys()
	p := ""
	if len(prefix) > 0 {
		p = prefix[0]
	}
	if p == "" {
		return keys, nil
	}
	out := keys[:0]
	for _, k := range keys {
		if len(k) >= len(p) && k[:len(p)] == p {
			out = append(out, k)
		}
	}
	return out, nil
}

// editDistance computes the optimal-string-alignment edit distance between a
// and b, stopping early when the distance exceeds maxDist.  Operations are
// insertion, deletion, substitution and transposition of adjacent runes.
// editDistance 计算 a 与 b 的最优字符串对齐编辑距离，在距离超过 maxDist
// 时提前终止。操作包括插入、删除、替换以及相邻 rune 的换位。
func editDistance(a, b []rune, maxDist int) int {
	if maxDist < 0 {
		return maxDist + 1
	}
	la, lb := len(a), len(b)
	if d := la - lb; d > maxDist || -d > maxDist {
		return maxDist + 1
	}
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev2 := make([]int, lb+1)
	prev := make([]int, lb+1)
	cur := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		cur[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			v := prev[j] + 1              // deletion（中文：删除）
			if x := cur[j-1] + 1; x < v { // insertion（中文：插入）
				v = x
			}
			if x := prev[j-1] + cost; x < v { // substitution（中文：替换）
				v = x
			}
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				if x := prev2[j-2] + 1; x < v { // transposition（中文：换位）
					v = x
				}
			}
			cur[j] = v
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[lb]
}
