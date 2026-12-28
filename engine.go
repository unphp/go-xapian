// Package xapian is a pure-Go, cgo-free reimplementation of the core Xapian
// search engine API (https://xapian.org).
//
// It is a drop-in replacement for the cgo binding: the exported API mirrors
// Xapian 2.2.1 semantics (Database, Document, QueryParser, Query, Enquire,
// MSet, TermGenerator, Stem, sortable value codecs) while storing indexes in
// its own self-contained format with no dependency on libxapian or C++.
// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (include/xapian/database.h (backend interface)); the implementation is original.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 本包 xapian 是纯 Go、无 cgo 的 Xapian 核心搜索引擎 API（https://xapian.org）重新实现。
// 它可直接替换 cgo 绑定：导出的 API 与 Xapian 2.2.1 语义一致（Database、Document、
// QueryParser、Query、Enquire、MSet、TermGenerator、Stem、sortable 值编解码器），
// 同时将索引保存在自带格式中，不依赖 libxapian 或 C++。
// API 与行为遵循 libxapian 2.2.1（include/xapian/database.h（后端接口））；实现为原创。

package xapian

import "errors"

// posting is one entry in a term's inverted list.  Pos is non-empty only for
// positional postings (produced by TermGenerator); boolean terms have Wdf=0.
// posting 是某个词的倒排表中的一条记录。Pos 仅在带位置的倒排项（由
// TermGenerator 产生）中非空；布尔词的 Wdf=0。
type posting struct {
	DocID uint32
	Wdf   uint32
	Pos   []uint32
}

// termPosting is the in-memory form used while building a document.
// termPosting 是构建文档时使用的内存形式。
type termPosting struct {
	Term string
	Wdf  uint32
	Pos  []uint32
}

// termInfo is a term's entry in the on-disk term dictionary.
// termInfo 是词在磁盘词词典中的条目。
type termInfo struct {
	Offset   uint64 // byte offset of the postings list in the postings file（中文：倒排表在倒排文件中的字节偏移）
	Length   uint32 // byte length of the postings list（中文：倒排表的字节长度）
	DocFreq  uint32 // number of documents carrying the term（中文：包含该词的文档数）
	TotalWdf uint64 // sum of wdf over the postings list（中文：倒排表中 wdf 的总和）
}

// docRecord is a stored document (data blob, value slots, and term length sum).
// docRecord 是一个已存储的文档（数据块、值槽和词长总和）。
type docRecord struct {
	DocID  uint32
	Data   string
	Values map[ValueSlot]string
	DocLen uint32 // sum of wdf of all non-boolean terms（中文：所有非布尔词的 wdf 之和）
}

// docLocation points to a document record inside a base segment's docs file.
// docLocation 指向基础段的 docs 文件中的文档记录。
type docLocation struct {
	Offset uint32
	Length uint32
}

// docLenProvider is an optional storage capability that returns a document's
// length without decoding the whole document record.
// docLenProvider 是一种可选的存储能力：无需解码整个文档记录即可返回文档长度。
type docLenProvider interface {
	DocLen(docID uint32) uint32
}

// reopener is an optional storage capability of read-only handles: reload
// after the on-disk database changed (Xapian::Database::reopen).
// reopener 是只读句柄的一种可选存储能力：磁盘上的数据库发生变化后重新加载
// （Xapian::Database::reopen）。
type reopener interface {
	Reopen() (bool, error)
}

// postingIter iterates a term's postings in ascending docid order without
// materialising the whole list.  Callers must Close it.
// postingIter 按 docid 升序遍历词的倒排项，不整体物化整个列表。调用方必须
// 调用 Close。
type postingIter interface {
	// Next returns the following posting; ok is false at the end.
	// Next 返回下一条倒排项；到达末尾时 ok 为 false。
	Next() (posting, bool, error)
	// SkipTo returns the first posting with DocID >= did; ok is false if
	// none.  did may be below the current position.
	// SkipTo 返回 DocID >= did 的第一条倒排项；不存在时 ok 为 false。
	// did 可以小于当前位置。
	SkipTo(did uint32) (posting, bool, error)
	// Len is the number of postings in the list.
	// Len 是列表中倒排项的数量。
	Len() int
	Close()
}

// postingsIteratorProvider is an optional storage capability returning
// lazy iterators for a group of terms in one go (storages that serialise
// readers with a non-reentrant lock open the whole group under one lock).
// A nil result (with nil error) means the storage cannot iterate these
// terms lazily and the caller must use Postings.  The caller must Close
// every returned iterator.
// postingsIteratorProvider 是一种可选的存储能力：一次为一组词返回惰性迭代器
// （用不可重入锁串行化读者的存储会在一次加锁下打开整组词）。结果为空（错误
// 也为空）表示该存储无法惰性遍历这些词，调用方必须改用 Postings。调用方必须
// 对每个返回的迭代器调用 Close。
type postingsIteratorProvider interface {
	PostingsIterators(terms []string, withPos bool) ([]postingIter, error)
}

// postingsNoPosProvider is an optional storage capability that returns a
// term's postings without positions.  Non-positional queries use it to skip
// the per-document position lookups that Postings performs on some backends.
// postingsNoPosProvider 是一种可选的存储能力：返回词的倒排项，但不含位置。
// 非位置查询使用它来跳过某些后端上 Postings 所做的逐文档位置查找。
type postingsNoPosProvider interface {
	PostingsNoPos(term string) ([]posting, error)
}

// docLenTableProvider is an optional storage capability that returns every
// document length at once (indexed by docID-1; 0 for absent documents), so a
// query evaluation takes the handle lock once instead of once per posting.
// docLenTableProvider 是一种可选的存储能力：一次返回所有文档长度（以
// docID-1 为下标；缺失的文档为 0），这样一次查询求值只需获取一次句柄锁，
// 而不必每条倒排项获取一次。
type docLenTableProvider interface {
	DocLenTable() []uint32
}

// statsProvider is an optional storage capability exposing collection
// bounds used for exact BM25 upper bounds (Xapian::Database::
// get_wdf_upper_bound / get_doclength_lower_bound).  Zero means unknown.
// statsProvider 是一种可选的存储能力：暴露集合边界，用于计算精确的 BM25
// 上界（Xapian::Database::get_wdf_upper_bound /
// get_doclength_lower_bound）。零表示未知。
type statsProvider interface {
	WdfUpperBound() uint32
	DocLengthLowerBound() uint32
}

// docTermsProvider is an optional storage capability that returns a document's
// term list (with wdf) without scanning the whole term dictionary.
// docTermsProvider 是一种可选的存储能力：无需扫描整个词词典即可返回文档的
// 词表（带 wdf）。
type docTermsProvider interface {
	DocTerms(docID uint32) ([]termPosting, error)
}

// termsPrefixProvider is an optional storage capability that enumerates the
// terms starting with prefix, in ascending order, without scanning the whole
// dictionary (Xapian::Database::allterms_begin(prefix)).  Storages without it
// fall back to filtering AllTerms().
// termsPrefixProvider 是一种可选的存储能力：按升序枚举以 prefix 开头的词，
// 无需扫描整个词典（Xapian::Database::allterms_begin(prefix)）。不具备该能力
// 的存储回退为过滤 AllTerms()。
type termsPrefixProvider interface {
	TermsWithPrefix(prefix string) []string
}

// slotValueReader is an optional storage capability that returns one stored
// value slot of a document ("" when absent) without materialising the whole
// document (Xapian::Database::get_document(did).get_value(slot) via the
// value stream).  Storages without it fall back to GetDoc.
// slotValueReader 是一种可选的存储能力：无需物化整个文档即可返回文档某个已
// 存储的值槽（不存在时返回 ""）（经由 value 流实现
// Xapian::Database::get_document(did).get_value(slot)）。不具备该能力的存储
// 回退为 GetDoc。
type slotValueReader interface {
	ValueAt(docID, slot uint32) (string, error)
}

// errDocTermsUnavailable signals that a storage implementation has no
// per-document term list (for example a database generated by an older
// version); callers fall back to scanning all terms.
// errDocTermsUnavailable 表示某个存储实现没有逐文档的词表（例如由旧版本
// 生成的数据库）；调用方回退为扫描所有词。
var errDocTermsUnavailable = errors.New("xapian: document term list unavailable")

// storage is the merged view of an immutable base segment plus a delta log.
// All methods are safe for concurrent use by multiple readers; a writable
// handle holds an exclusive process-level lock and serialises its own writes.
// storage 是不可变基础段加增量日志的合并视图。所有方法对多个读者的并发使用
// 都是安全的；可写句柄持有进程级排他锁，并串行化自身的写入。
type storage interface {
	DocCount() uint32
	NextDocID() uint32
	TotalDocLen() uint64
	AvgDocLen() float64

	TermInfo(term string) (termInfo, bool)
	AllTerms() []string
	Postings(term string) ([]posting, error)
	GetDoc(docID uint32) (*docRecord, error)

	// Writable API.  Changes made by Add/Replace/Delete are immediately
	// visible to reads through the same handle; Commit persists them.
	// 可写 API。Add/Replace/Delete 所做的更改会立即通过同一句柄对读取可见；
	// Commit 将其持久化。
	Add(doc *docRecord, terms []termPosting) (uint32, error)
	Replace(docID uint32, doc *docRecord, terms []termPosting) error
	Delete(docID uint32) error
	Commit() error
	Close() error
}
