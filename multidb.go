// Copyright (C) 2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2019,2021,2024 Olly Betts
// Copyright (C) 2007 Lemur Consulting Ltd
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/multi.h (shard_docid,
// shard_number, unshard), backends/multi/multi_database.cc (the shard routing
// of Database::Internal's methods) and api/database.cc (add_database).
// multi-database sharding
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/multi.h（shard_docid、shard_number、unshard）、backends/multi/multi_database.cc（Database::Internal 各方法的分片路由）以及 api/database.cc（add_database）。
// 多数据库分片。

package xapian

import (
	"sort"
	"strings"
)

// multiStorage presents multiple storage shards as one read-only database,
// mirroring Xapian's Database::add_database() multi-database behaviour.
//
// Docids are interleaved as in libxapian (backends/multi.h): global docid d
// belongs to shard (d - 1) % n at local docid (d - 1) / n + 1, and local
// docid s of shard i is global docid (s - 1) * n + i + 1.
// multiStorage 把多个存储分片呈现为一个只读数据库，对应 Xapian 的 Database::add_database() 多数据库行为。
// docid 与 libxapian（backends/multi.h）一样交错分配：全局 docid d 属于分片 (d - 1) % n，本地 docid 为 (d - 1) / n + 1；分片 i 的本地 docid s 对应全局 docid (s - 1) * n + i + 1。
type multiStorage struct {
	shards []storage
	owned  []bool // owned[i] means Close() should close shards[i]（中文：owned[i] 表示 Close() 应关闭 shards[i]）
	closed bool
}

// shardDocid is backends/multi.h shard_docid: the local docid of global did.
// shardDocid 即 backends/multi.h 的 shard_docid：全局 did 对应的本地 docid。
func shardDocid(did uint32, nShards int) uint32 {
	return (did-1)/uint32(nShards) + 1
}

// shardNumber is backends/multi.h shard_number.
// shardNumber 即 backends/multi.h 的 shard_number。
func shardNumber(did uint32, nShards int) int {
	return int((did - 1) % uint32(nShards))
}

// unshard is backends/multi.h unshard: the global docid of shard_did in shard.
// unshard 即 backends/multi.h 的 unshard：分片 shard 中本地 docid shard_did 对应的全局 docid。
func unshard(shardDid, shard uint32, nShards int) uint32 {
	return (shardDid-1)*uint32(nShards) + shard + 1
}

func newMultiStorage(shards ...storage) *multiStorage {
	owned := make([]bool, len(shards))
	for i := range owned {
		owned[i] = true
	}
	return newMultiStorageOwned(shards, owned)
}

func newMultiStorageOwned(shards []storage, owned []bool) *multiStorage {
	m := &multiStorage{}
	for i, sh := range shards {
		if sh == nil {
			continue
		}
		m.shards = append(m.shards, sh)
		o := false
		if i < len(owned) {
			o = owned[i]
		}
		m.owned = append(m.owned, o)
	}
	return m
}

// lastDocID is MultiDatabase::get_last_docid: the largest global docid any
// shard's last docid maps to.
// lastDocID 即 MultiDatabase::get_last_docid：任一分片最后一个 docid 映射到的最大全局 docid。
func (m *multiStorage) lastDocID() uint32 {
	n := len(m.shards)
	var last uint32
	for i, sh := range m.shards {
		l := sh.NextDocID()
		if l == 0 {
			continue
		}
		if d := unshard(l-1, uint32(i), n); d > last {
			last = d
		}
	}
	return last
}

// shardsInfo returns the storage shards behind db (flattening an existing
// multi-database) together with ownership flags.  Shards already owned by db
// stay owned; anything added from another Database is borrowed.
// shardsInfo 返回 db 背后的存储分片（若已是多数据库则将其展平）以及所有权标志。已由 db 拥有的分片仍保持拥有；从另一个 Database 添加的分片是借用的。
func (db *Database) shardsInfo() ([]storage, []bool) {
	if db == nil || db.st == nil {
		return nil, nil
	}
	if m, ok := db.st.(*multiStorage); ok {
		return append([]storage(nil), m.shards...), append([]bool(nil), m.owned...)
	}
	return []storage{db.st}, []bool{true}
}

func (m *multiStorage) DocCount() uint32 {
	var n uint32
	for _, sh := range m.shards {
		n += sh.DocCount()
	}
	return n
}

func (m *multiStorage) NextDocID() uint32 { return m.lastDocID() + 1 }

func (m *multiStorage) TotalDocLen() uint64 {
	var n uint64
	for _, sh := range m.shards {
		n += sh.TotalDocLen()
	}
	return n
}

func (m *multiStorage) AvgDocLen() float64 {
	n := m.DocCount()
	if n == 0 {
		return 0
	}
	return float64(m.TotalDocLen()) / float64(n)
}

func (m *multiStorage) TermInfo(term string) (termInfo, bool) {
	var ti termInfo
	found := false
	for _, sh := range m.shards {
		t, ok := sh.TermInfo(term)
		if !ok {
			continue
		}
		found = true
		ti.DocFreq += t.DocFreq
		ti.TotalWdf += t.TotalWdf
	}
	return ti, found
}

func (m *multiStorage) AllTerms() []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		for _, t := range sh.AllTerms() {
			set[t] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// TermsWithPrefix unions the prefixed terms of every shard (each shard's
// prefix provider is used when available) in ascending order.
// TermsWithPrefix 汇总每个分片中带指定前缀的词项（分片提供前缀接口时优先使用），并按升序排列。
func (m *multiStorage) TermsWithPrefix(prefix string) []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		var ts []string
		if tp, ok := sh.(termsPrefixProvider); ok {
			ts = tp.TermsWithPrefix(prefix)
		} else {
			for _, t := range sh.AllTerms() {
				if strings.HasPrefix(t, prefix) {
					ts = append(ts, t)
				}
			}
		}
		for _, t := range ts {
			set[t] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for t := range set {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func (m *multiStorage) PostingsNoPos(term string) ([]posting, error) {
	var out []posting
	n := len(m.shards)
	for i, sh := range m.shards {
		var pl []posting
		var err error
		if np, ok := sh.(postingsNoPosProvider); ok {
			pl, err = np.PostingsNoPos(term)
		} else {
			pl, err = sh.Postings(term)
		}
		if err != nil {
			return nil, err
		}
		for _, p := range pl {
			out = append(out, posting{DocID: unshard(p.DocID, uint32(i), n), Wdf: p.Wdf})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DocID < out[j].DocID })
	return out, nil
}

// WdfUpperBound / DocLengthLowerBound combine the shards' bounds.
// DocLenTable concatenates the shards' tables with the shard offsets.
// WdfUpperBound / DocLengthLowerBound 组合各分片的边界。
// DocLenTable 按分片偏移拼接各分片的表。
func (m *multiStorage) DocLenTable() []uint32 {
	// Indexed by global docid - 1.
	// 按全局 docid - 1 索引。
	n := len(m.shards)
	var out []uint32
	for i, sh := range m.shards {
		tp, ok := sh.(docLenTableProvider)
		if !ok {
			return nil
		}
		t := tp.DocLenTable()
		if t == nil {
			return nil
		}
		for d, l := range t {
			g := unshard(uint32(d)+1, uint32(i), n)
			for len(out) < int(g) {
				out = append(out, 0)
			}
			out[g-1] = l
		}
	}
	return out
}

func (m *multiStorage) WdfUpperBound() uint32 {
	var ub uint32
	for _, sh := range m.shards {
		if sp, ok := sh.(statsProvider); ok {
			if v := sp.WdfUpperBound(); v > ub {
				ub = v
			}
		} else {
			return 0
		}
	}
	return ub
}

func (m *multiStorage) DocLengthLowerBound() uint32 {
	if len(m.shards) == 0 {
		return 0
	}
	lb := uint32(0)
	first := true
	for _, sh := range m.shards {
		sp, ok := sh.(statsProvider)
		if !ok {
			return 0
		}
		v := sp.DocLengthLowerBound()
		if v == 0 {
			return 0
		}
		if first || v < lb {
			lb, first = v, false
		}
	}
	return lb
}

func (m *multiStorage) Postings(term string) ([]posting, error) {
	var out []posting
	n := len(m.shards)
	for i, sh := range m.shards {
		pl, err := sh.Postings(term)
		if err != nil {
			return nil, err
		}
		for _, p := range pl {
			p.DocID = unshard(p.DocID, uint32(i), n)
			out = append(out, p)
		}
	}
	return out, nil
}

func (m *multiStorage) GetDoc(docID uint32) (*docRecord, error) {
	if docID == 0 || len(m.shards) == 0 {
		return nil, nil
	}
	i := shardNumber(docID, len(m.shards))
	rec, err := m.shards[i].GetDoc(shardDocid(docID, len(m.shards)))
	if err != nil {
		return nil, err
	}
	if rec != nil {
		rec.DocID = docID
	}
	return rec, nil
}

// DocLen returns the length of a document in one of the shards, using the
// shard's fast length table when available.
// DocLen 返回某个分片中一篇文档的长度；分片提供快速长度表时优先使用它。
func (m *multiStorage) DocLen(docID uint32) uint32 {
	if docID == 0 || len(m.shards) == 0 {
		return 0
	}
	sh := m.shards[shardNumber(docID, len(m.shards))]
	local := shardDocid(docID, len(m.shards))
	if p, ok := sh.(docLenProvider); ok {
		return p.DocLen(local)
	}
	rec, err := sh.GetDoc(local)
	if err != nil {
		return 0
	}
	if rec != nil {
		return rec.DocLen
	}
	return 0
}

// ShardStatsFor gives ExpandStats::accumulate's per-shard statistics: the
// shard owning did, and that shard's term frequency and document count.
// ShardStatsFor 提供 ExpandStats::accumulate 所需的分片级统计：拥有 did 的分片，以及该分片的词项频率和文档数。
func (m *multiStorage) ShardStatsFor(did uint32, term string) (int, uint32, uint32) {
	i := shardNumber(did, len(m.shards))
	ti, _ := m.shards[i].TermInfo(term)
	return i, ti.DocFreq, m.shards[i].DocCount()
}

// DocTerms returns a document's term list from the shard that owns it.
// DocTerms 从拥有该文档的分片返回其词表。
func (m *multiStorage) DocTerms(docID uint32) ([]termPosting, error) {
	if docID == 0 || len(m.shards) == 0 {
		return nil, nil
	}
	sh := m.shards[shardNumber(docID, len(m.shards))]
	if p, ok := sh.(docTermsProvider); ok {
		return p.DocTerms(shardDocid(docID, len(m.shards)))
	}
	return nil, errDocTermsUnavailable
}

func (m *multiStorage) unsupported(op string) error {
	return newError("InvalidOperationError", "%s is not supported on a read-only multi-database", op)
}

func (m *multiStorage) Add(*docRecord, []termPosting) (uint32, error) {
	return 0, m.unsupported("add_document")
}

func (m *multiStorage) Replace(uint32, *docRecord, []termPosting) error {
	return m.unsupported("replace_document")
}

func (m *multiStorage) Delete(uint32) error { return m.unsupported("delete_document") }

func (m *multiStorage) Commit() error { return m.unsupported("commit") }

// Close releases shards owned by this composite.  Shards borrowed from other
// Database handles are left open (matching Xapian's reference-counted shards).
// Close 释放该组合对象拥有的分片。从其他 Database 句柄借用的分片保持打开（与 Xapian 的引用计数分片一致）。
func (m *multiStorage) Close() error {
	if m.closed {
		return nil
	}
	m.closed = true
	var firstErr error
	for i, sh := range m.shards {
		if i < len(m.owned) && m.owned[i] {
			if err := sh.Close(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// --- spelling dictionary and synonym tables (read-only aggregation) ---
// --- 拼写字典和同义词表（只读聚合） ---

func (m *multiStorage) AddSpelling(string, uint32) error {
	return m.unsupported("add_spelling")
}

func (m *multiStorage) RemoveSpelling(string, uint32) (uint32, error) {
	return 0, m.unsupported("remove_spelling")
}

func (m *multiStorage) SpellingFreq(word string) uint32 {
	var f uint32
	for _, sh := range m.shards {
		if ex, ok := sh.(extraStorage); ok {
			f += ex.SpellingFreq(word)
		}
	}
	return f
}

func (m *multiStorage) Spellings() []spellingEntry {
	totals := make(map[string]uint32)
	for _, sh := range m.shards {
		ex, ok := sh.(extraStorage)
		if !ok {
			continue
		}
		for _, e := range ex.Spellings() {
			totals[e.Word] += e.Freq
		}
	}
	out := make([]spellingEntry, 0, len(totals))
	for w, f := range totals {
		if f > 0 {
			out = append(out, spellingEntry{Word: w, Freq: f})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Word < out[j].Word })
	return out
}

func (m *multiStorage) AddSynonym(string, string) error { return m.unsupported("add_synonym") }

func (m *multiStorage) RemoveSynonym(string, string) error {
	return m.unsupported("remove_synonym")
}

func (m *multiStorage) ClearSynonyms(string) error { return m.unsupported("clear_synonyms") }

func (m *multiStorage) Synonyms(term string) []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		ex, ok := sh.(extraStorage)
		if !ok {
			continue
		}
		for _, s := range ex.Synonyms(term) {
			set[s] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func (m *multiStorage) SynonymKeys() []string {
	set := make(map[string]struct{})
	for _, sh := range m.shards {
		ex, ok := sh.(extraStorage)
		if !ok {
			continue
		}
		for _, k := range ex.SynonymKeys() {
			set[k] = struct{}{}
		}
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var _ storage = (*multiStorage)(nil)
var _ extraStorage = (*multiStorage)(nil)
var _ docLenProvider = (*multiStorage)(nil)
var _ docTermsProvider = (*multiStorage)(nil)
