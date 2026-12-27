// Copyright (C) 2005,2007,2008,2009,2010,2011,2024 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_alltermslist.{h,cc}
// (GlassAllTermsList: next / skip_to / get_termfreq over a postlist-table
// cursor), backends/alltermslist.{h,cc} and api/termlist.h (the TermList
// base: current_term, at_end).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"bytes"
	"errors"
	"strings"
)

// ErrBadPostlistKey is "PostList table key has unexpected format".
var ErrBadPostlistKey = errors.New("glass: PostList table key has unexpected format")

// AllTermsList iterates the terms of a postlist table in ascending order,
// optionally restricted to a prefix (class GlassAllTermsList).  next() and
// skipTo() report at_end; a list at end has no current term.
type AllTermsList struct {
	table   *Table
	cursor  *Cursor
	prefix  string
	current string
	// termfreq caches the current term's document frequency; 0 means unread.
	termfreq uint32
}

// NewAllTermsList is GlassAllTermsList(database, prefix).
func NewAllTermsList(postlist *Table, prefix string) *AllTermsList {
	return &AllTermsList{table: postlist, prefix: prefix}
}

// CurrentTerm is TermList::get_termname.
func (l *AllTermsList) CurrentTerm() string { return l.current }

// Prefix is the list's prefix (GlassAllTermsList::prefix).
func (l *AllTermsList) Prefix() string { return l.prefix }

// readTermfreq reads the current term's frequency from its first chunk
// (GlassAllTermsList::read_termfreq).
func (l *AllTermsList) readTermfreq() error {
	tag, err := l.cursor.Tag()
	if err != nil {
		return err
	}
	pos := 0
	ReadFreqs(tag, &pos, &l.termfreq, nil)
	return nil
}

// GetTermfreq is GlassAllTermsList::get_termfreq.
func (l *AllTermsList) GetTermfreq() (uint32, error) {
	if l.termfreq == 0 {
		if err := l.readTermfreq(); err != nil {
			return 0, err
		}
	}
	return l.termfreq, nil
}

// Next advances to the next term and reports whether the list is at end
// (GlassAllTermsList::next returning this).
func (l *AllTermsList) Next() (bool, error) {
	l.termfreq = 0
	first := true
	if l.cursor == nil {
		first = false
		l.cursor = l.table.Cursor()
		if l.prefix == "" {
			// "\x00\xff" sorts after every special key and before every term.
			if _, err := l.cursor.FindEntryGE([]byte{0, 0xff}); err != nil {
				return false, err
			}
		} else {
			exact, err := l.cursor.FindEntryGE(PostlistKey(l.prefix))
			if err != nil {
				return false, err
			}
			if exact {
				l.current = l.prefix
				return false, nil
			}
		}
		if !l.cursor.Valid() {
			return true, nil
		}
	}
	for {
		if first {
			if err := l.cursor.Next(); err != nil {
				return false, err
			}
			if !l.cursor.Valid() {
				return true, nil
			}
		}
		first = true
		key := l.cursor.Key()
		nul := bytes.IndexByte(key, 0)
		if nul < 0 {
			l.current = string(key)
			break
		}
		if key[nul+1] != 0xff {
			// A continuation chunk key (term, '\0', first docid).
			continue
		}
		term, n := readStringPreservingSort(key)
		l.current = term
		if n == len(key) {
			break
		}
	}
	if !strings.HasPrefix(l.current, l.prefix) {
		return true, nil
	}
	return false, nil
}

// SkipTo advances to the first term >= term and reports whether the list is
// at end (GlassAllTermsList::skip_to).
func (l *AllTermsList) SkipTo(term string) (bool, error) {
	l.termfreq = 0
	if l.cursor == nil {
		l.cursor = l.table.Cursor()
	}
	exact, err := l.cursor.FindEntryGE(PostlistKey(term))
	if err != nil {
		return false, err
	}
	if exact {
		l.current = term
	} else {
		if !l.cursor.Valid() {
			return true, nil
		}
		l.current, _ = readStringPreservingSort(l.cursor.Key())
	}
	if !strings.HasPrefix(l.current, l.prefix) {
		return true, nil
	}
	return false, nil
}

// Release is ~GlassAllTermsList: the cursor's block buffer goes back to the
// pool; the list is at end afterwards.
func (l *AllTermsList) Release() {
	if l.cursor != nil {
		l.cursor.release()
		l.cursor = nil
	}
}
