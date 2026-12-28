// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/termgenerator.cc, api/document.cc.
// TermGenerator and Document
// 移植自 xapian-core 2.2.1：api/termgenerator.cc、api/document.cc。
// TermGenerator 与 Document
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import "strings"

// Stem wraps a language stemmer used at index time (via TermGenerator) or
// query time.  Common languages: "english", "none", …
// Stem 包装一个语言词干器，用于索引时（通过 TermGenerator）或查询时。常见语言："english"、"none"……
type Stem struct {
	lang   string
	impl   stemmer
	closed bool
}

// NewStem creates a stemmer for the given language ("english", "none", etc.).
// Unknown language codes return an *XapianError with Type "InvalidArgumentError",
// matching Xapian::Stem.
// NewStem 为给定语言（"english"、"none" 等）创建词干器。未知语言代码返回 Type 为
// "InvalidArgumentError" 的 *XapianError，与 Xapian::Stem 一致。
func NewStem(language string) (*Stem, error) {
	lang := language
	var impl stemmer
	switch lang {
	case "english", "en":
		impl = englishStemmer{}
	case "chinese", "zh":
		impl = chineseStemmer{}
	case "none", "":
		impl = noneStemmer{}
	default:
		return nil, newError("InvalidArgumentError", "Language code %q unknown", language)
	}
	return &Stem{lang: lang, impl: impl}, nil
}

// Close marks the stemmer handle closed (no-op if already closed).
// Close 将词干器句柄标记为已关闭（若已关闭则不做任何事）。
func (s *Stem) Close() {
	if s != nil {
		s.closed = true
	}
}

// stem returns the stemmed form of a single lower-cased word.
// stem 返回单个已小写单词的词干形式。
func (s *Stem) stem(word string) string {
	if s == nil || s.closed || s.impl == nil {
		return strings.ToLower(word)
	}
	return s.impl.Stem(word)
}

// TermGeneratorFlag is a bitmask of TermGenerator options (values match
// xapian/termgenerator.h).
// TermGeneratorFlag 是 TermGenerator 选项的位掩码（数值与 xapian/termgenerator.h 一致）。
type TermGeneratorFlag uint32

const (
	// TermGeneratorSpelling adds each unprefixed indexed word to the spelling
	// dictionary bound via SetDatabase.
	// TermGeneratorSpelling 把每个未加前缀的已索引单词加入通过 SetDatabase 绑定的拼写词典。
	TermGeneratorSpelling TermGeneratorFlag = 128
	// TermGeneratorCjkNgram splits spans of scripts without word breaks into
	// unigrams and bigrams, like Xapian's FLAG_NGRAMS / FLAG_CJK_NGRAM.
	// TermGeneratorCjkNgram 把没有词边界的文字片段拆成单字和二元组，类似 Xapian 的
	// FLAG_NGRAMS / FLAG_CJK_NGRAM。
	TermGeneratorCjkNgram TermGeneratorFlag = 2048
)

// TermGenerator tokenizes text (honouring an optional Stem and case folding)
// and adds the resulting terms — optionally with a term prefix — into a bound
// Document.  This is the index-time counterpart of QueryParser's field
// prefixes.
//
// FLAG_SPELLING (TermGeneratorSpelling), when combined with SetDatabase,
// also feeds each unprefixed word into the database's spelling dictionary, as
// Xapian's TermGenerator does.  The spelling dictionary is committed together
// with the database (call Commit after adding documents).
// TermGenerator 对文本进行分词（遵循可选的 Stem 并做大小写折叠），并把得到的词项
// （可选择带词项前缀）加入绑定的 Document。它相当于 QueryParser 字段前缀在索引时的对应物。
//
// FLAG_SPELLING（TermGeneratorSpelling）与 SetDatabase 结合使用时，还会把每个未加前缀的
// 词送入数据库的拼写词典，正如 Xapian 的 TermGenerator。拼写词典与数据库一起提交
// （添加文档后请调用 Commit）。
type TermGenerator struct {
	doc    *Document
	stem   *Stem
	db     *Database
	flags  TermGeneratorFlag
	pos    uint32
	closed bool
}

// NewTermGenerator returns an unconfigured generator; call SetDocument (and
// optionally SetStemmer) before IndexText*.
// NewTermGenerator 返回一个未配置的生成器；在 IndexText* 之前调用 SetDocument
// （以及可选的 SetStemmer）。
func NewTermGenerator() (*TermGenerator, error) {
	return &TermGenerator{}, nil
}

// Close marks the generator handle closed (no-op if already closed).
// Close 将生成器句柄标记为已关闭（若已关闭则不做任何事）。
func (tg *TermGenerator) Close() {
	if tg != nil {
		tg.closed = true
	}
}

// SetStemmer binds a stemmer used for subsequent IndexText* calls.
// SetStemmer 绑定一个供后续 IndexText* 调用使用的词干器。
func (tg *TermGenerator) SetStemmer(s *Stem) error {
	if tg == nil || tg.closed {
		return ErrClosed
	}
	if s == nil || s.closed {
		return ErrClosed
	}
	tg.stem = s
	return nil
}

// SetDocument binds the destination document for indexed terms.
// SetDocument 绑定索引词项的目标文档。
func (tg *TermGenerator) SetDocument(d *Document) error {
	if tg == nil || tg.closed {
		return ErrClosed
	}
	if d == nil || d.closed {
		return newError("InvalidArgumentError", "nil document")
	}
	tg.doc = d
	return nil
}

// SetFlags replaces the generator's option flags (e.g. TermGeneratorSpelling,
// TermGeneratorCjkNgram).  The default is zero (no flag).
// SetFlags 替换生成器的选项标志（例如 TermGeneratorSpelling、
// TermGeneratorCjkNgram）。默认为零（无标志）。
func (tg *TermGenerator) SetFlags(flags TermGeneratorFlag) error {
	if tg == nil || tg.closed {
		return ErrClosed
	}
	tg.flags = flags
	return nil
}

// SetDatabase binds a writable database used for database-backed indexing
// features such as TermGeneratorSpelling.  Mirrors
// Xapian::TermGenerator::set_database.
// SetDatabase 绑定一个可写数据库，用于 TermGeneratorSpelling 等由数据库支持的
// 索引功能。对应 Xapian::TermGenerator::set_database。
func (tg *TermGenerator) SetDatabase(db *Database) error {
	if tg == nil || tg.closed {
		return ErrClosed
	}
	if db == nil || db.closed {
		return ErrClosed
	}
	if !db.writable {
		return ErrReadOnly
	}
	tg.db = db
	return nil
}

// IndexText tokenizes text and adds its terms (no prefix).  wdfInc is the
// per-term weight increment; pass 1 for normal content.
// IndexText 对文本分词并添加其词项（无前缀）。wdfInc 是每个词项的权重增量；
// 普通内容传 1。
func (tg *TermGenerator) IndexText(text string, wdfInc uint32) error {
	return tg.index(text, wdfInc, "")
}

// IndexTextWithPrefix adds terms prefixed with prefix (mirrors Xapian field
// prefixes used together with QueryParser.AddPrefix on the query side).
// IndexTextWithPrefix 添加带 prefix 前缀的词项（对应 Xapian 字段前缀，查询侧
// 与 QueryParser.AddPrefix 一起使用）。
func (tg *TermGenerator) IndexTextWithPrefix(text string, wdfInc uint32, prefix string) error {
	return tg.index(text, wdfInc, prefix)
}

func (tg *TermGenerator) index(text string, wdfInc uint32, prefix string) error {
	if tg == nil || tg.closed {
		return ErrClosed
	}
	if tg.doc == nil || tg.doc.closed {
		return newError("InvalidOperationError", "TermGenerator has no document set")
	}
	if isChineseStemmer(tg.stem) {
		// Stem("chinese") normalises characters; do it before tokenising so
		// CJK n-grams and positions are computed on normalised text, and do
		// not add "Z" terms (there is nothing to stem).
		// Stem("chinese") 会规范化字符；在分词之前执行，使 CJK n-gram 和位置基于
		// 规范化后的文本计算，并且不添加 "Z" 词项（没有什么需要词干化）。
		text = normalizeChinese(text)
	}
	for _, tok := range tokenizeWords(text, tg.flags&TermGeneratorCjkNgram != 0) {
		term := prefix + tok.Text
		if tok.Positional {
			tg.pos++
			tg.doc.addPosting(term, wdfInc, tg.pos)
		} else {
			_ = tg.doc.AddTerm(term, wdfInc)
		}
		if tg.stem != nil && !isChineseStemmer(tg.stem) && shouldStemTerm(tok.Text) {
			// With STEM_SOME (Xapian's default), TermGenerator adds both the
			// original term (with positions) and the Z-prefixed stemmed term
			// (without positions).
			// 使用 STEM_SOME（Xapian 的默认值）时，TermGenerator 同时添加原始词项
			// （带位置）和 Z 前缀的词干词项（不带位置）。
			stemTerm := "Z" + prefix + tg.stem.stem(tok.Text)
			_ = tg.doc.AddTerm(stemTerm, wdfInc)
		}
		if tg.flags&TermGeneratorSpelling != 0 && prefix == "" {
			if tg.db == nil {
				return newError("InvalidOperationError",
					"TermGenerator has FLAG_SPELLING set but no database (call SetDatabase)")
			}
			if err := tg.db.AddSpelling(tok.Text, 1); err != nil {
				return err
			}
		}
	}
	return nil
}
