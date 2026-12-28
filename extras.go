// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (include/xapian/*.h); the implementation is original.
// API 与行为遵循 libxapian 2.2.1（include/xapian/*.h）；实现为原创。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

// spellingEntry is one entry of the spelling dictionary: a word and its
// frequency (the number of times it has been added during indexing).
// spellingEntry 是拼写词典的一个条目：一个词及其频率（索引期间被添加的次数）。
type spellingEntry struct {
	Word string
	Freq uint32
}

// extraStorage is an optional storage capability implementing the spelling
// dictionary and synonym tables.  diskStorage persists these tables alongside
// the inverted index; remoteStorage forwards them over RPC; multiStorage
// aggregates (read-only) across its shards.
//
// The methods are safe for concurrent use.  Mutating methods return an error
// when the storage itself is not writable; Database-level methods check
// writability first and surface ErrReadOnly.
// extraStorage 是一个可选存储能力，实现拼写词典和同义词表。diskStorage 将这些表
// 与倒排表一同持久化；remoteStorage 通过 RPC 转发它们；multiStorage 跨其
// 分片聚合（只读）。
//
// 这些方法可安全并发使用。存储自身不可写时，变更方法返回错误；Database 层方法
// 先检查可写性并暴露 ErrReadOnly。
type extraStorage interface {
	AddSpelling(word string, freqinc uint32) error
	RemoveSpelling(word string, freqdec uint32) (uint32, error)
	SpellingFreq(word string) uint32
	Spellings() []spellingEntry

	AddSynonym(term, synonym string) error
	RemoveSynonym(term, synonym string) error
	ClearSynonyms(term string) error
	Synonyms(term string) []string
	SynonymKeys() []string
}

// Spelling is a public spelling-dictionary entry, sorted by Word ascending.
// Spelling 是公开的拼写词典条目，按 Word 升序排序。
type Spelling struct {
	Word string
	Freq uint32
}
