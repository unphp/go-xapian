// Copyright (C) 2006,2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_document.{h,cc}
// (GlassDocument::fetch_value, fetch_all_values, fetch_data) and
// glass_database.cc GlassDatabase::open_document: opening a document does no
// I/O; its values and data are read from the tables when first asked for.
// 移植自 xapian-core 2.2.1：backends/glass/glass_document.{h,cc}
// （GlassDocument::fetch_value、fetch_all_values、fetch_data）以及
// glass_database.cc 的 GlassDatabase::open_document：打开文档不做任何
// I/O；其值和数据在首次请求时才从表中读取。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

// docSource is a GlassDocument's database: the three fetches of
// Xapian::Document::Internal, each one table access.
// docSource 是 GlassDocument 所对应的数据库：Xapian::Document::Internal 的
// 三种获取操作，每种都是一次表访问。
type docSource interface {
	// FetchValue is GlassDocument::fetch_value:
	// value_manager->get_value(did, slot).
	// FetchValue 对应 GlassDocument::fetch_value：
	// value_manager->get_value(did, slot)。
	FetchValue(did uint32, slot ValueSlot) (string, error)
	// FetchAllValues is GlassDocument::fetch_all_values:
	// value_manager->get_all_values(values, did).
	// FetchAllValues 对应 GlassDocument::fetch_all_values：
	// value_manager->get_all_values(values, did)。
	FetchAllValues(did uint32) (map[ValueSlot]string, error)
	// FetchData is GlassDocument::fetch_data:
	// docdata_table->get_document_data(did).
	// FetchData 对应 GlassDocument::fetch_data：
	// docdata_table->get_document_data(did)。
	FetchData(did uint32) (string, error)
}

// docOpener is Database::Internal::open_document(did, lazy = true) of
// storages whose documents are loaded on demand.
// docOpener 对应 Database::Internal::open_document(did, lazy = true)，
// 用于按需加载文档的存储。
type docOpener interface {
	OpenDocument(did uint32) (docSource, error)
}

// openDocument is Xapian::Database::get_document: open_document(did, true)
// when the storage supports lazy documents, GetDoc otherwise.
// openDocument 对应 Xapian::Database::get_document：存储支持惰性文档时调用
// open_document(did, true)，否则调用 GetDoc。
func (db *Database) openDocument(did uint32) (*Document, error) {
	if o, ok := db.st.(docOpener); ok {
		src, err := o.OpenDocument(did)
		if err != nil {
			return nil, err
		}
		return docFromSource(did, src), nil
	}
	rec, err := db.st.GetDoc(did)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, newError("DocNotFoundError", "Document id %d not found", did)
	}
	return docFromRecord(rec), nil
}
