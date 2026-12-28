// Copyright (C) 1999,2000,2001 BrightStation PLC
// Copyright (C) 2007,2008,2009,2010,2011,2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_termlist.{h,cc}
// (GlassTermList: the term list of one document read through a cursor-free
// tag, with next / skip_to / get_termfreq / positionlist_begin),
// api/termlist.h (the DocTermList base).
// 移植自 xapian-core 2.2.1：backends/glass/glass_termlist.{h,cc}
// （GlassTermList：通过一个无游标 tag 读取单个文档的词表，支持
// next / skip_to / get_termfreq / positionlist_begin），以及
// api/termlist.h（DocTermList 基类）。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import "errors"

// ErrTermlistCorrupt is the "… in termlist" family of DatabaseCorruptError.
// ErrTermlistCorrupt 是 "… in termlist" 一族 DatabaseCorruptError。
var ErrTermlistCorrupt = errors.New("glass: termlist corrupt")

// DocTermList is the list of terms in one document (class GlassTermList).
// Terms are stored prefix-compressed: a shared-length byte, the suffix, then
// the wdf, which is packed into the shared-length byte when it allows.
// DocTermList 是单个文档的词项列表（class GlassTermList）。
// 词项采用前缀压缩存储：共享长度字节、后缀，然后是 wdf；
// 当允许时，wdf 会打包进共享长度字节中。
type DocTermList struct {
	termlist  *Table
	postlist  *Table
	positions *Table

	did          uint32
	doclen       uint32
	termlistSize uint32
	data         []byte
	// pos == -1 marks not_present() (pos == nullptr).
	// pos == -1 表示 not_present()（pos == nullptr）。
	pos int
	// currentTerm is DocTermList::current_term; the list is at end once Next
	// reports it.
	// currentTerm 是 DocTermList::current_term；当 Next 报告后
	// 列表即到达末尾。
	currentTerm     string
	currentWdf      uint32
	currentTermfreq uint32
}

// NewDocTermList is GlassTermList(db, did, throw_if_not_present).  A document
// without a termlist entry yields a list for which NotPresent is true.
// NewDocTermList 是 GlassTermList(db, did, throw_if_not_present)。
// 没有词表条目的文档会得到一个 NotPresent 为 true 的列表。
func NewDocTermList(termlist, postlist, positions *Table, did uint32) (*DocTermList, error) {
	tl := &DocTermList{termlist: termlist, postlist: postlist, positions: positions, did: did, pos: -1}
	data, found, err := termlist.Get(TermlistKey(did))
	if err != nil {
		return nil, err
	}
	if !found {
		return tl, nil
	}
	tl.data = data
	tl.pos = 0
	if tl.pos == len(tl.data) {
		tl.doclen = 0
		tl.termlistSize = 0
		return tl, nil
	}
	r := NewReader(tl.data)
	tl.doclen = uint32(r.Uint())
	if r.Err() != nil {
		return nil, errors.New("glass: Too little data for doclen in termlist")
	}
	tl.termlistSize = uint32(r.Uint())
	if r.Err() != nil {
		return nil, errors.New("glass: Too little data for list size in termlist")
	}
	tl.pos = r.Pos()
	return tl, nil
}

// NotPresent is GlassTermList::not_present.
// NotPresent 是 GlassTermList::not_present。
func (tl *DocTermList) NotPresent() bool { return tl.pos < 0 }

// GetDoclength is GlassTermList::get_doclength.
// GetDoclength 是 GlassTermList::get_doclength。
func (tl *DocTermList) GetDoclength() uint32 { return tl.doclen }

// GetUniqueTerms is GlassTermList::get_unique_terms.
// GetUniqueTerms 是 GlassTermList::get_unique_terms。
func (tl *DocTermList) GetUniqueTerms() uint32 {
	if tl.termlistSize < tl.doclen {
		return tl.termlistSize
	}
	return tl.doclen
}

// GetApproxSize is GlassTermList::get_approx_size.
// GetApproxSize 是 GlassTermList::get_approx_size。
func (tl *DocTermList) GetApproxSize() uint32 { return tl.termlistSize }

// GetWDF is GlassTermList::get_wdf.
// GetWDF 是 GlassTermList::get_wdf。
func (tl *DocTermList) GetWDF() uint32 { return tl.currentWdf }

// CurrentTerm is DocTermList::get_termname.
// CurrentTerm 是 DocTermList::get_termname。
func (tl *DocTermList) CurrentTerm() string { return tl.currentTerm }

// GetTermfreq is GlassTermList::get_termfreq: the current term's document
// frequency, read from the postlist table on first use.
// GetTermfreq 是 GlassTermList::get_termfreq：当前词项的文档频率，
// 在首次使用时从倒排表读取。
func (tl *DocTermList) GetTermfreq() (uint32, error) {
	if tl.currentTermfreq == 0 {
		f, err := GetFreqs(tl.postlist, tl.currentTerm)
		if err != nil {
			return 0, err
		}
		tl.currentTermfreq = f.TermFreq
	}
	return tl.currentTermfreq, nil
}

// Next advances to the next term and reports whether the list is at end
// (GlassTermList::next).
// Next 前进到下一个词项，并报告列表是否已到末尾
// （GlassTermList::next）。
func (tl *DocTermList) Next() (bool, error) {
	if tl.pos == len(tl.data) {
		return true, nil
	}
	tl.currentTermfreq = 0
	wdfInReuse := false
	if tl.currentTerm != "" {
		length := int(tl.data[tl.pos])
		tl.pos++
		if length > len(tl.currentTerm) {
			wdfInReuse = true
			divisor := len(tl.currentTerm) + 1
			tl.currentWdf = uint32(length/divisor - 1)
			length %= divisor
		}
		tl.currentTerm = tl.currentTerm[:length]
	}
	appendLen := int(tl.data[tl.pos])
	tl.pos++
	tl.currentTerm += string(tl.data[tl.pos : tl.pos+appendLen])
	tl.pos += appendLen
	if !wdfInReuse {
		r := NewReader(tl.data[tl.pos:])
		tl.currentWdf = uint32(r.Uint())
		if r.Err() != nil {
			return false, errors.New("glass: Too little data for wdf in termlist")
		}
		tl.pos += r.Pos()
	}
	return false, nil
}

// SkipTo advances to the first term >= term and reports whether the list is
// at end (GlassTermList::skip_to).
// SkipTo 前进到第一个 >= term 的词项，并报告列表是否已到末尾
// （GlassTermList::skip_to）。
func (tl *DocTermList) SkipTo(term string) (bool, error) {
	for tl.currentTerm < term {
		atEnd, err := tl.Next()
		if err != nil {
			return false, err
		}
		if atEnd {
			return true, nil
		}
	}
	return false, nil
}

// PositionListCount is GlassTermList::positionlist_count.
// PositionListCount 是 GlassTermList::positionlist_count。
func (tl *DocTermList) PositionListCount() (uint32, error) {
	return PositionListCountFor(tl.positions, tl.did, tl.currentTerm)
}

// PositionListBegin is GlassTermList::positionlist_begin.
// PositionListBegin 是 GlassTermList::positionlist_begin。
func (tl *DocTermList) PositionListBegin() (PositionList, error) {
	return OpenPositionList(tl.positions, tl.did, tl.currentTerm)
}
