// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// API and behaviour follow libxapian 2.2.1 (api/document.cc); the implementation is original.
// API 与行为遵循 libxapian 2.2.1（api/document.cc）；实现为原创。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

// ValueSlot identifies a document value slot.  Xapian slots are unsigned
// 32-bit numbers; 0xFFFFFFFF (BadValueSlot) is reserved.
// ValueSlot 标识一个文档值槽位。Xapian 的槽位是无符号
// 32 位数字；0xFFFFFFFF（BadValueSlot）保留不用。
type ValueSlot = uint32

// BadValueSlot is the reserved "no value" slot number.
// BadValueSlot 是保留的“无值”槽位编号。
const BadValueSlot ValueSlot = 0xffffffff

// Document holds indexed content: an opaque data blob plus terms and value
// slots.  Build one with NewDocument, fill it via the Add*/Set* methods, then
// hand it to Database.AddDocument / ReplaceDocument.
//
// In Xapian 2.x every value slot stores an arbitrary string; encode numbers
// with SortableSerialise if you need them for sorting or range queries.
// Document 保存被索引的内容：一个不透明的数据块，以及词项和值
// 槽位。用 NewDocument 创建，通过 Add*/Set* 方法填充，然后
// 交给 Database.AddDocument / ReplaceDocument。
//
// 在 Xapian 2.x 中，每个值槽位存储任意字符串；如果需要用于排序或范围查询，
// 请用 SortableSerialise 对数字进行编码。
type Document struct {
	docID  uint32
	data   string
	terms  map[string]*docTerm
	values map[ValueSlot]string
	closed bool
	// src is the database of a document opened from one (GlassDocument):
	// data and values are fetched from it on first use.
	// src 是从某个数据库（GlassDocument）打开的文档所属的数据库：
	// 数据和值在首次使用时从它获取。
	src          docSource
	dataFetched  bool
	valuesLoaded bool
}

// docFromSource is new GlassDocument(db, did, value_manager, docdata_table):
// nothing is read until asked for.
// docFromSource 相当于 new GlassDocument(db, did, value_manager, docdata_table)：
// 在被请求之前不读取任何内容。
func docFromSource(did uint32, src docSource) *Document {
	return &Document{docID: did, terms: make(map[string]*docTerm), values: make(map[ValueSlot]string), src: src}
}

// fetchData is Document::Internal::get_data's one-time fetch.
// fetchData 是 Document::Internal::get_data 的一次性获取。
func (d *Document) fetchData() error {
	if d.src != nil && !d.dataFetched {
		var err error
		d.data, err = d.src.FetchData(d.docID)
		if err != nil {
			return err
		}
		d.dataFetched = true
	}
	return nil
}

// fetchAllValues is Document::Internal::ensure_values_fetched.
// fetchAllValues 对应 Document::Internal::ensure_values_fetched。
func (d *Document) fetchAllValues() error {
	if d.src != nil && !d.valuesLoaded {
		vals, err := d.src.FetchAllValues(d.docID)
		if err != nil {
			return err
		}
		d.values = vals
		d.valuesLoaded = true
	}
	return nil
}

// docTerm accumulates the wdf and (optional) positional postings of one term
// inside a document.
// docTerm 累积文档内一个词项的 wdf 以及（可选的）位置倒排信息。
type docTerm struct {
	wdf uint32
	pos []uint32
}

// NewDocument returns an empty document ready to be filled and indexed.
// NewDocument 返回一个可填充并索引的空文档。
func NewDocument() (*Document, error) {
	return &Document{
		terms:  make(map[string]*docTerm),
		values: make(map[ValueSlot]string),
	}, nil
}

// Close marks the document handle closed (no-op if already closed).
// Close 将文档句柄标记为已关闭（若已关闭则为空操作）。
func (d *Document) Close() {
	if d == nil {
		return
	}
	d.closed = true
}

func (d *Document) checkOpen() error {
	if d == nil || d.closed {
		return ErrClosed
	}
	return nil
}

// SetData replaces the document's opaque data blob.  Xapian treats it as an
// uninterpreted byte string (JSON, protobuf, …); UTF-8 text round-trips fine.
// SetData 替换文档的不透明数据块。Xapian 将其视为
// 未解释的字节串（JSON、protobuf 等）；UTF-8 文本可以正常往返。
func (d *Document) SetData(data string) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	d.data = data
	return nil
}

// Data returns the stored data blob (empty string when unset).
// Data 返回存储的数据块（未设置时返回空字符串）。
func (d *Document) Data() (string, error) {
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	if err := d.fetchData(); err != nil {
		return "", err
	}
	return d.data, nil
}

// AddTerm indexes term with the given within-document frequency increment
// (default 1 when called via AddTerm).  Terms are normally lower-cased by
// your own convention or by a stemmer-enabled TermGenerator.
// AddTerm 以给定的文档内频率增量索引 term
// （通过 AddTerm 调用时默认为 1）。词项通常由
// 你自己的约定或启用了词干器的 TermGenerator 转为小写。
func (d *Document) AddTerm(term string, wdfInc uint32) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if term == "" {
		return newError("InvalidArgumentError", "empty term is not allowed")
	}
	t := d.terms[term]
	if t == nil {
		t = &docTerm{}
		d.terms[term] = t
	}
	t.wdf += wdfInc
	return nil
}

// AddBooleanTerm adds a wdf-zero filter term used for boolean queries and
// deletion-by-unique-term (e.g. "Q12345").  Re-adding an existing term is a
// no-op in Xapian.
// AddBooleanTerm 添加 wdf 为零的过滤词项，用于布尔查询和
// 按唯一词项删除（例如 "Q12345"）。在 Xapian 中重复添加已有词项是
// 空操作。
func (d *Document) AddBooleanTerm(term string) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if term == "" {
		return newError("InvalidArgumentError", "empty term is not allowed")
	}
	if _, ok := d.terms[term]; !ok {
		d.terms[term] = &docTerm{wdf: 0}
	}
	return nil
}

// AddValue stores value in slot.  In Xapian 2.x all values are opaque strings;
// pass an empty string to clear the slot (same as RemoveValue).
// AddValue 将 value 存入 slot。在 Xapian 2.x 中所有值都是不透明字符串；
// 传入空字符串可清空该槽位（等同于 RemoveValue）。
func (d *Document) AddValue(slot ValueSlot, value string) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	if slot == BadValueSlot {
		return newError("InvalidArgumentError", "invalid value slot %d", slot)
	}
	if value == "" {
		delete(d.values, slot)
	} else {
		d.values[slot] = value
	}
	return nil
}

// DocID returns the document id this Document came from (0 when it was built
// locally and never indexed, or came from a non-database source).
// DocID 返回此 Document 来源的文档 id（本地构建且从未索引，
// 或来自非数据库来源时为 0）。
func (d *Document) DocID() uint {
	if d == nil || d.closed {
		return 0
	}
	return uint(d.docID)
}

// ValuesCount returns the number of value slots actually SET in this document
// (setting only slot 3 yields a count of 1).
// ValuesCount 返回此文档中实际已设置的值槽位数量
// （只设置槽位 3 时计数为 1）。
func (d *Document) ValuesCount() uint32 {
	if d == nil || d.closed {
		return 0
	}
	if d.src != nil {
		// values_count() ensures the values are fetched.
		// values_count() 会确保值已被获取。
		if err := d.fetchAllValues(); err != nil {
			return 0
		}
	}
	return uint32(len(d.values))
}

// Value returns the raw bytes stored in slot.  Unset slots yield an empty
// string without error (Xapian 2.x get_value semantics).
// Value 返回存储在 slot 中的原始字节。未设置的槽位返回空
// 字符串且不报错（Xapian 2.x 的 get_value 语义）。
func (d *Document) Value(slot ValueSlot) (string, error) {
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	if d.src != nil && !d.valuesLoaded {
		if v, ok := d.values[slot]; ok {
			return v, nil
		}
		// get_value(slot): fetch_value(slot) reads that one slot.
		// get_value(slot)：fetch_value(slot) 只读取那一个槽位。
		v, err := d.src.FetchValue(d.docID, slot)
		if err != nil {
			return "", err
		}
		if v != "" {
			d.values[slot] = v
		}
		return v, nil
	}
	return d.values[slot], nil
}

// snapshot converts a Document into the storage layer's record and term list.
// snapshot 将 Document 转换为存储层的记录和词项列表。
func (d *Document) snapshot() (*docRecord, []termPosting) {
	if d.src != nil {
		// A document from a database that is being re-added: materialise it.
		// 从数据库读出、即将被重新添加的文档：将其物化。
		_ = d.fetchData()
		_ = d.fetchAllValues()
	}
	values := make(map[ValueSlot]string, len(d.values))
	for k, v := range d.values {
		values[k] = v
	}
	rec := &docRecord{
		DocID:  d.docID,
		Data:   d.data,
		Values: values,
	}
	terms := make([]termPosting, 0, len(d.terms))
	for name, t := range d.terms {
		if t.wdf > 0 {
			rec.DocLen += t.wdf
		}
		terms = append(terms, termPosting{Term: name, Wdf: t.wdf, Pos: append([]uint32(nil), t.pos...)})
	}
	return rec, terms
}

// addPosting adds a positional term occurrence (used by TermGenerator).
// Positions are 0-based; wdfInc is the per-term weight increment.
// addPosting 添加一次带位置的词项出现（供 TermGenerator 使用）。
// 位置从 0 开始；wdfInc 是该词项的权重增量。
func (d *Document) addPosting(term string, wdfInc uint32, pos uint32) {
	t := d.terms[term]
	if t == nil {
		t = &docTerm{}
		d.terms[term] = t
	}
	t.wdf += wdfInc
	t.pos = append(t.pos, pos)
}

func docFromRecord(rec *docRecord) *Document {
	d := &Document{
		docID:  rec.DocID,
		data:   rec.Data,
		terms:  make(map[string]*docTerm),
		values: make(map[ValueSlot]string, len(rec.Values)),
	}
	for k, v := range rec.Values {
		d.values[k] = v
	}
	return d
}
