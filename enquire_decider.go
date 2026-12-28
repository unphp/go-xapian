// Copyright (C) 2004,2006,2007,2008,2009,2010,2011,2012,2013,2014,2015,2016,2017,2018,2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/enquire.cc (set_matchdecider,
// set_sort_by_key, set_sort_by_key_then_relevance,
// set_sort_by_relevance_then_key, set_time_limit) and include/xapian/enquire.h
// (MatchDecider), include/xapian/keymaker.h (KeyMaker).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：api/enquire.cc 的 set_matchdecider、
// set_sort_by_key、set_sort_by_key_then_relevance、
// set_sort_by_relevance_then_key、set_time_limit，以及 include/xapian/enquire.h
// 的 MatchDecider、include/xapian/keymaker.h 的 KeyMaker。

package xapian

import "errors"

// MatchDecider is Xapian::MatchDecider: operator()(const Xapian::Document&)
// decides whether a document may take part in the match.  Deciding happens
// during the match (the document's values come from the value stream; data
// and terms are read on demand).
// MatchDecider 对应 Xapian::MatchDecider：operator()(const Xapian::Document&)
// 决定一个文档是否可以参与匹配。判断在匹配过程中进行（文档的值来自值流；data
// 和 term 按需读取）。
type MatchDecider interface {
	Match(doc *Document) bool
}

// KeyMaker is Xapian::KeyMaker: operator()(const Xapian::Document&) returns
// the string the results are sorted by (byte order; set_sort_by_key's
// reverse reverses it).
// KeyMaker 对应 Xapian::KeyMaker：operator()(const Xapian::Document&) 返回用于对
// 结果排序的字符串（按字节序；set_sort_by_key 的 reverse 会将其反转）。
type KeyMaker interface {
	Key(doc *Document) string
}

// KeyMakerFunc adapts a function to KeyMaker.
// KeyMakerFunc 将函数适配为 KeyMaker。
type KeyMakerFunc func(doc *Document) string

// Key implements KeyMaker.
// Key 实现 KeyMaker。
func (f KeyMakerFunc) Key(doc *Document) string { return f(doc) }

// MatchDeciderFunc adapts a function to MatchDecider.
// MatchDeciderFunc 将函数适配为 MatchDecider。
type MatchDeciderFunc func(doc *Document) bool

// Match implements MatchDecider.
// Match 实现 MatchDecider。
func (f MatchDeciderFunc) Match(doc *Document) bool { return f(doc) }

// The sort_functor settings of Enquire::Internal.
// Enquire::Internal 的 sort_functor 取值。
const (
	keyMakerNone = iota
	keyMakerVal
	keyMakerValRel
	keyMakerRelVal
)

// ErrKeyMakerNeedsPortedMatcher reports that a key maker was used with a
// storage that has no ported matcher (this package's own format).
// ErrKeyMakerNeedsPortedMatcher 表示在匹配器尚未移植的存储（本包自有格式）上使用了
// key maker。
var ErrKeyMakerNeedsPortedMatcher = errors.New("xapian: UnimplementedError: sorting by a key maker is only supported for glass databases")

// SetMatchDecider is Enquire::set_matchdecider.
// SetMatchDecider 对应 Enquire::set_matchdecider。
func (e *Enquire) SetMatchDecider(decider MatchDecider) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	e.matchDecider = decider
	return nil
}

// SetSortByKey is Enquire::set_sort_by_key(sorter, reverse).
// SetSortByKey 对应 Enquire::set_sort_by_key(sorter, reverse)。
func (e *Enquire) SetSortByKey(sorter KeyMaker, reverse bool) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	if sorter == nil {
		return errors.New("xapian: InvalidArgumentError: Enquire::set_sort_by_key(): sorter cannot be NULL")
	}
	e.keyMaker, e.keyMakerMode, e.sortReverse = sorter, keyMakerVal, reverse
	e.sortByValue = false
	return nil
}

// SetSortByKeyThenRelevance is Enquire::set_sort_by_key_then_relevance.
// SetSortByKeyThenRelevance 对应 Enquire::set_sort_by_key_then_relevance。
func (e *Enquire) SetSortByKeyThenRelevance(sorter KeyMaker, reverse bool) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	if sorter == nil {
		return errors.New("xapian: InvalidArgumentError: Enquire::set_sort_by_key_then_relevance(): sorter cannot be NULL")
	}
	e.keyMaker, e.keyMakerMode, e.sortReverse = sorter, keyMakerValRel, reverse
	e.sortByValue = false
	return nil
}

// SetSortByRelevanceThenKey is Enquire::set_sort_by_relevance_then_key.
// SetSortByRelevanceThenKey 对应 Enquire::set_sort_by_relevance_then_key。
func (e *Enquire) SetSortByRelevanceThenKey(sorter KeyMaker, reverse bool) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	if sorter == nil {
		return errors.New("xapian: InvalidArgumentError: Enquire::set_sort_by_relevance_then_key(): sorter cannot be NULL")
	}
	e.keyMaker, e.keyMakerMode, e.sortReverse = sorter, keyMakerRelVal, reverse
	e.sortByValue = false
	return nil
}

// SetTimeLimit is Enquire::set_time_limit: seconds may be 0 (no limit).
// SetTimeLimit 对应 Enquire::set_time_limit：seconds 可以为 0（表示不限时）。
func (e *Enquire) SetTimeLimit(seconds float64) error {
	if e == nil || e.closed {
		return ErrClosed
	}
	e.timeLimit = seconds
	return nil
}
