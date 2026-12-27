// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/termgenerator.cc, api/document.cc.
// TermGenerator and Document
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import "strings"

// Stem wraps a language stemmer used at index time (via TermGenerator) or
// query time.  Common languages: "english", "none", …
type Stem struct {
	lang   string
	impl   stemmer
	closed bool
}

// NewStem creates a stemmer for the given language ("english", "none", etc.).
// Unknown language codes return an *XapianError with Type "InvalidArgumentError",
// matching Xapian::Stem.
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
func (s *Stem) Close() {
	if s != nil {
		s.closed = true
	}
}

// stem returns the stemmed form of a single lower-cased word.
func (s *Stem) stem(word string) string {
	if s == nil || s.closed || s.impl == nil {
		return strings.ToLower(word)
	}
	return s.impl.Stem(word)
}

// TermGeneratorFlag is a bitmask of TermGenerator options (values match
// xapian/termgenerator.h).
type TermGeneratorFlag uint32

const (
	// TermGeneratorSpelling adds each unprefixed indexed word to the spelling
	// dictionary bound via SetDatabase.
	TermGeneratorSpelling TermGeneratorFlag = 128
	// TermGeneratorCjkNgram splits spans of scripts without word breaks into
	// unigrams and bigrams, like Xapian's FLAG_NGRAMS / FLAG_CJK_NGRAM.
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
func NewTermGenerator() (*TermGenerator, error) {
	return &TermGenerator{}, nil
}

// Close marks the generator handle closed (no-op if already closed).
func (tg *TermGenerator) Close() {
	if tg != nil {
		tg.closed = true
	}
}

// SetStemmer binds a stemmer used for subsequent IndexText* calls.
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
func (tg *TermGenerator) IndexText(text string, wdfInc uint32) error {
	return tg.index(text, wdfInc, "")
}

// IndexTextWithPrefix adds terms prefixed with prefix (mirrors Xapian field
// prefixes used together with QueryParser.AddPrefix on the query side).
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
