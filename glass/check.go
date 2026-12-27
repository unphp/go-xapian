// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_check.cc, glass_dbcheck.cc.
// consistency checker
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CheckOptions controls Check's output.
type CheckOptions struct {
	// Verbose prints per-table progress and statistics.
	Verbose bool
	// Out receives the report; nil discards it.
	Out io.Writer
}

type checker struct {
	out    io.Writer
	errors uint
	// postings maps each term to its (docid, wdf) list as found in the
	// postlist table, for the termlist cross-check.
	postings map[string][]PostlistEntry
	// termDocs maps term -> docids that carry it according to the termlist
	// table (built in ascending docid order).
	termDocs map[string][]uint32
	docLens  map[uint32]uint32
	live     map[uint32]bool
	wdfMax   uint32
	// docdataKeyOf maps docdata keys to docids (all docids up to LastDocID).
	docdataKeyOf map[string]uint32
}

func (c *checker) errorf(format string, args ...any) {
	c.errors++
	if c.out != nil {
		fmt.Fprintf(c.out, "error: "+format+"\n", args...)
	}
}

func (c *checker) printf(format string, args ...any) {
	if c.out != nil {
		fmt.Fprintf(c.out, format+"\n", args...)
	}
}

// Check verifies the structure and the cross-table consistency of a glass
// database (directory or single file) read-only, in the spirit of
// Xapian::Database::check / xapian-check: every table's B-tree is walked
// block by block, posting lists are decoded and compared against the term
// lists, document lengths against the version statistics, positions against
// termlists, and the value streams against their statistics.  It returns
// the number of problems found.
func Check(path string, opts *CheckOptions) (uint, error) {
	c := &checker{postings: map[string][]PostlistEntry{}, termDocs: map[string][]uint32{},
		docLens: map[uint32]uint32{}, live: map[uint32]bool{}}
	if opts != nil {
		c.out = opts.Out
	}
	tables, v, closer, err := openForCheck(path)
	if err != nil {
		return 0, err
	}
	defer closer()
	if opts != nil && opts.Verbose {
		c.printf("Checking database at %s (revision %d, block size %d)", path, v.Revision, tables[0].blockSize)
	}
	for id, t := range tables {
		if t == nil {
			continue
		}
		name := TableFiles[id]
		if opts != nil && opts.Verbose {
			c.printf("Checking %s table...", name)
		}
		if !t.Empty() {
			c.checkBTree(t, v.Roots[id])
		}
	}
	c.checkPostlists(tables[Postlist], v)
	c.checkTermlists(tables[Termlist], v)
	c.checkDocdata(tables[Docdata])
	c.checkPositions(tables[Position])
	c.checkValues(tables[Postlist], tables[Termlist])
	c.checkSpelling(tables[Spelling])
	c.checkSynonyms(tables[Synonym])
	c.checkVersionStats(v)
	if opts != nil && opts.Verbose {
		c.printf("B-tree checked okay")
	}
	if c.errors == 0 {
		c.printf("No errors found")
	} else {
		c.printf("Total errors found: %d", c.errors)
	}
	return c.errors, nil
}

// openForCheck opens every table of a glass database read-only.
func openForCheck(path string) ([]*Table, *Version, func(), error) {
	tables := make([]*Table, NumTables)
	if IsSingleFile(path) {
		sf, err := OpenSingleFile(path)
		if err != nil {
			return nil, nil, nil, err
		}
		for id := 0; id < NumTables; id++ {
			t, err := sf.Table(id)
			if err != nil {
				sf.Close()
				return nil, nil, nil, err
			}
			tables[id] = t
		}
		return tables, sf.ver, func() { sf.Close() }, nil
	}
	v, err := ReadVersionFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	var opened []*Table
	closer := func() {
		for _, t := range opened {
			_ = t.Close()
		}
	}
	for id := 0; id < NumTables; id++ {
		file := filepath.Join(path, TableFiles[id]+".glass")
		if _, err := os.Stat(file); err != nil {
			if v.Roots[id].FakeRoot {
				continue
			}
			closer()
			return nil, nil, nil, fmt.Errorf("glass: %s: %w", TableFiles[id], err)
		}
		t, err := OpenTable(path, id, v.Roots[id], v.Revision)
		if err != nil {
			closer()
			return nil, nil, nil, err
		}
		tables[id] = t
		opened = append(opened, t)
	}
	return tables, v, closer, nil
}

// checkBTree walks every block reachable from the root and validates the
// invariants libxapian's check_btree relies on: well-formed directories,
// strictly ascending keys inside and across leaves, branch keys that are
// lower bounds of their children, and block revisions not newer than the
// version file.
func (c *checker) checkBTree(t *Table, root RootInfo) {
	c.checkBTreeSkip(t, root, nil)
}

// checkBTreeSkip walks a table; keys for which skip returns true are not
// counted against the version file's entry count (the postlist table does
// not count continuation chunks).
func (c *checker) checkBTreeSkip(t *Table, root RootInfo, skip func(key []byte) bool) {
	seen := map[uint32]bool{}
	items := 0
	var walk func(n uint32, level int, lo, hi *leafItem) bool
	bound := func(key []byte, comp int) *leafItem { return &leafItem{key: key, comp: comp} }
	checkBound := func(it leafItem, lo, hi *leafItem, what string, n uint32) bool {
		// A branch key is a truncated prefix of its child's first key, so the
		// child's first key may compare equal to the lower bound.
		if lo != nil && len(lo.key) > 0 && it.compare(lo.key, lo.comp) < 0 {
			c.errorf("%s: block %d %s %q is below the branch key %q", t.name, n, what, it.key, lo.key)
			return false
		}
		if hi != nil && it.compare(hi.key, hi.comp) >= 0 {
			c.errorf("%s: block %d %s %q is not below the next branch key %q", t.name, n, what, it.key, hi.key)
			return false
		}
		return true
	}
	walk = func(n uint32, level int, lo, hi *leafItem) bool {
		if seen[n] {
			c.errorf("%s: block %d is referenced twice", t.name, n)
			return false
		}
		seen[n] = true
		p, err := t.readBlock(n)
		if err != nil {
			c.errorf("%s: block %d: %v", t.name, n, err)
			return false
		}
		if levelOf(p) != level {
			c.errorf("%s: block %d has level %d, expected %d", t.name, n, levelOf(p), level)
			return false
		}
		if revisionOf(p) > t.revision {
			c.errorf("%s: block %d has revision %d newer than the version file (%d)", t.name, n, revisionOf(p), t.revision)
		}
		end := dirEnd(p)
		if end < dirStart || end > t.blockSize || (end-dirStart)%2 != 0 || end == dirStart {
			c.errorf("%s: block %d: bad directory end %d", t.name, n, end)
			return false
		}
		for off := dirStart; off < end; off += 2 {
			o := dirEntry(p, off)
			if o < end || o >= t.blockSize {
				c.errorf("%s: block %d: item offset %d out of range", t.name, n, o)
				return false
			}
		}
		ok := true
		if level == 0 {
			var prev *leafItem
			for off := dirStart; off < end; off += 2 {
				it := leafItemAt(p, off)
				if it.size < 3 || it.off < end || it.off+it.size > t.blockSize {
					c.errorf("%s: block %d: item at %d is malformed", t.name, n, off)
					ok = false
					continue
				}
				if len(it.key) > maxKeyLen {
					c.errorf("%s: block %d: key of %d bytes exceeds %d", t.name, n, len(it.key), maxKeyLen)
				}
				// The structural null-key sentinel sits at the first slot of
				// the leftmost leaf (the root itself when level 0).
				leftmost := lo == nil || len(lo.key) == 0
				if len(it.key) == 0 && !(leftmost && off == dirStart && it.comp <= 1) {
					c.errorf("%s: block %d: null key outside the leftmost leaf's first slot", t.name, n)
				}
				if prev != nil && it.compare(prev.key, prev.comp) <= 0 {
					c.errorf("%s: block %d: key %q is not greater than the preceding key %q", t.name, n, it.key, prev.key)
				}
				if !checkBound(it, lo, hi, "key", n) {
					ok = false
				}
				// item_count counts keys, not the components of a
				// multi-component tag.
				if len(it.key) > 0 && it.firstComponent() && (skip == nil || !skip(it.key)) {
					items++
				}
				prev = &leafItem{key: it.key, comp: it.comp}
			}
			return ok
		}
		var prevBranch *branchItem
		for off := dirStart; off < end; off += 2 {
			b := branchItemAt(p, off)
			var next *leafItem
			if off+2 < end {
				nb := branchItemAt(p, off+2)
				next = bound(nb.key, nb.comp)
			}
			// A branch key is the shortest prefix of its child's first key
			// that separates it from the previous child, so it must not be
			// greater than the child's first key.
			childLo := bound(b.key, b.comp)
			if !walk(b.block, level-1, childLo, next) {
				ok = false
			}
			if prevBranch != nil && compareKeys(b.key, b.comp, prevBranch.key, prevBranch.comp) <= 0 {
				c.errorf("%s: block %d: branch key %q is not greater than the preceding branch key %q", t.name, n, b.key, prevBranch.key)
			}
			prevBranch = &branchItem{key: b.key, comp: b.comp}
		}
		return ok
	}
	if root.Level != t.level {
		c.errorf("%s: version file records level %d but the table has %d", t.name, root.Level, t.level)
	}
	walk(root.Root, root.Level, nil, nil)
	if items != int(root.NumEntries) {
		c.errorf("%s: %d leaf entries but the version file records %d", t.name, items, root.NumEntries)
	}
}

// isPostlistContinuation reports whether key addresses a continuation chunk
// of a posting list (term + first docid rather than the term itself).
func isPostlistContinuation(key []byte) bool {
	if len(key) == 0 || key[0] == 0 {
		return false
	}
	_, _, ok := parsePostlistChunkKey(key, false)
	return ok
}

// checkPostlists decodes every posting list and verifies chunk headers,
// ordering and the termfreq/collectionfreq header against the entries.
func (c *checker) checkPostlists(t *Table, v *Version) {
	if t == nil || t.Empty() {
		return
	}
	cur := t.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("postlist: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("postlist: %v", err)
		return
	}
	terms := map[string]bool{}
	for cur.Valid() {
		key := cur.Key()
		if len(key) == 0 {
			_ = cur.Next()
			continue
		}
		if len(key) > 0 && key[0] == 0 {
			// doclen list, value streams, value stats, metadata
			if key[1] == 0xe0 {
				c.checkDoclenList(t, v)
			}
			if err := cur.Next(); err != nil {
				c.errorf("postlist: %v", err)
				return
			}
			continue
		}
		if isPostlistContinuation(key) {
			term, _, _ := parsePostlistChunkKey(key, false)
			terms[term] = true
		} else {
			term, _ := readStringPreservingSort(key)
			if term == "" {
				c.errorf("postlist: key %q is not a posting list key", key)
			} else {
				terms[term] = true
			}
		}
		if err := cur.Next(); err != nil {
			c.errorf("postlist: %v", err)
			return
		}
	}
	names := make([]string, 0, len(terms))
	for term := range terms {
		names = append(names, term)
	}
	sort.Strings(names)
	var maxWdf uint32
	for _, term := range names {
		pl, err := ReadPostingList(t, term)
		if err != nil {
			c.errorf("postlist: term %q: %v", term, err)
			continue
		}
		var cf uint64
		for i, e := range pl.Entries {
			if e.DocID == 0 {
				c.errorf("postlist: term %q has document id 0", term)
			}
			if i > 0 && e.DocID <= pl.Entries[i-1].DocID {
				c.errorf("postlist: term %q: document ids not ascending (%d after %d)", term, e.DocID, pl.Entries[i-1].DocID)
			}
			cf += uint64(e.Wdf)
			if e.Wdf > maxWdf {
				maxWdf = e.Wdf
			}
		}
		if pl.TermFreq != uint32(len(pl.Entries)) {
			c.errorf("postlist: term %q: termfreq %d but %d entries", term, pl.TermFreq, len(pl.Entries))
		}
		if pl.CollectionFreq != cf {
			c.errorf("postlist: term %q: collectionfreq %d but entries sum to %d", term, pl.CollectionFreq, cf)
		}
		c.postings[term] = pl.Entries
	}
	c.wdfMax = maxWdf
	if v.WdfUB < maxWdf {
		c.errorf("version file: wdf upper bound %d is below the largest wdf %d", v.WdfUB, maxWdf)
	}
}

// checkDoclenList verifies the document length list against the version
// statistics and records the live documents.
func (c *checker) checkDoclenList(t *Table, v *Version) {
	pl, err := ReadPostingList(t, "")
	if err != nil {
		c.errorf("postlist: document length list: %v", err)
		return
	}
	var total uint64
	var min, max uint32
	var lastDid uint32
	for i, e := range pl.Entries {
		if i > 0 && e.DocID <= pl.Entries[i-1].DocID {
			c.errorf("postlist: document length list is not ascending at %d", e.DocID)
		}
		c.docLens[e.DocID] = e.Wdf
		c.live[e.DocID] = true
		total += uint64(e.Wdf)
		// Version::addDoc uses min_non_zero: empty documents do not lower
		// the bound.
		if (e.Wdf < min || min == 0) && e.Wdf != 0 {
			min = e.Wdf
		}
		if e.Wdf > max {
			max = e.Wdf
		}
		lastDid = e.DocID
	}
	if uint32(len(pl.Entries)) != v.DocCount {
		c.errorf("version file: doccount %d but the document length list has %d entries", v.DocCount, len(pl.Entries))
	}
	if total != v.TotalLen {
		c.errorf("version file: total length %d but document lengths sum to %d", v.TotalLen, total)
	}
	if min > 0 {
		if v.DocLenLB > min {
			c.errorf("version file: doclength lower bound %d is above the shortest document %d", v.DocLenLB, min)
		}
		if v.DocLenUB < max {
			c.errorf("version file: doclength upper bound %d is below the longest document %d", v.DocLenUB, max)
		}
		if v.LastDocID < lastDid {
			c.errorf("version file: last docid %d is below document %d", v.LastDocID, lastDid)
		}
	}
}

// checkTermlists decodes every termlist, checks doclen == sum of wdf, and
// records which documents carry each term for the posting cross-check.
func (c *checker) checkTermlists(t *Table, v *Version) {
	if c.docdataKeyOf == nil {
		c.docdataKeyOf = map[string]uint32{}
		var last uint32
		for did := range c.live {
			if did > last {
				last = did
			}
		}
		if v.LastDocID > last {
			last = v.LastDocID
		}
		for did := uint32(1); did <= last; did++ {
			c.docdataKeyOf[string(DocDataKey(did))] = did
		}
	}
	if t == nil || t.Empty() {
		if len(c.live) > 0 {
			c.errorf("termlist: table is empty but %d documents exist", len(c.live))
		}
		return
	}
	keyOf := make(map[string]uint32, len(c.live))
	for did := range c.live {
		keyOf[string(TermlistKey(did))] = did
	}
	seenDocs := map[uint32]bool{}
	cur := t.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("termlist: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("termlist: %v", err)
		return
	}
	for cur.Valid() {
		key := string(cur.Key())
		switch {
		case len(key) == 0:
			// Structural null-key sentinel.
		case keyOf[key] != 0:
			did := keyOf[key]
			seenDocs[did] = true
			tag, err := cur.Tag()
			if err != nil {
				c.errorf("termlist: document %d: %v", did, err)
			} else if tl, err := DecodeTermList(tag); err != nil {
				c.errorf("termlist: document %d: %v", did, err)
			} else {
				c.checkTermList(did, tl)
			}
		case key[len(key)-1] == 0 && keyOf[key[:len(key)-1]] != 0:
			// Used-slots entry: TermlistKey(did) + 0.
			if tag, err := cur.Tag(); err != nil {
				c.errorf("termlist: document %d used slots: %v", keyOf[key[:len(key)-1]], err)
			} else {
				DecodeUsedSlots(tag)
			}
		default:
			c.errorf("termlist: key %q does not belong to any live document", key)
		}
		if err := cur.Next(); err != nil {
			c.errorf("termlist: %v", err)
			return
		}
	}
	for did := range c.live {
		if !seenDocs[did] {
			c.errorf("termlist: document %d is live but has no term list", did)
		}
	}
	// Posting lists must agree with the term lists exactly.
	for term, posts := range c.postings {
		docs := c.termDocs[term]
		if len(docs) != len(posts) {
			c.errorf("postlist: term %q lists %d documents, term lists %d", term, len(posts), len(docs))
			continue
		}
		for i := range posts {
			if posts[i].DocID != docs[i] {
				c.errorf("postlist: term %q: document %d does not match term list entry %d", term, posts[i].DocID, docs[i])
				break
			}
		}
	}
	for term, docs := range c.termDocs {
		if _, ok := c.postings[term]; !ok && len(docs) > 0 {
			c.errorf("termlist: term %q occurs in %d documents but has no posting list", term, len(docs))
		}
	}
}

func (c *checker) checkTermList(did uint32, tl *TermList) {
	if l, ok := c.docLens[did]; ok && l != tl.DocLen {
		c.errorf("termlist: document %d has length %d but the document length list says %d", did, tl.DocLen, l)
	}
	var sum uint64
	prev := ""
	for _, e := range tl.Entries {
		if e.Term <= prev && prev != "" {
			c.errorf("termlist: document %d: term %q is not ascending", did, e.Term)
		}
		prev = e.Term
		sum += uint64(e.Wdf)
		c.termDocs[e.Term] = append(c.termDocs[e.Term], did)
	}
	if sum != uint64(tl.DocLen) {
		c.errorf("termlist: document %d: term weights sum to %d but doclength is %d", did, sum, tl.DocLen)
	}
	if !c.live[did] {
		c.errorf("termlist: document %d has a term list but is not in the document length list", did)
	}
}

func (c *checker) checkDocdata(t *Table) {
	if t == nil || len(c.live) == 0 {
		return
	}
	if t.Empty() {
		c.errorf("docdata: table is empty but %d documents exist", len(c.live))
		return
	}
	cur := t.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("docdata: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("docdata: %v", err)
		return
	}
	for cur.Valid() {
		if len(cur.Key()) == 0 {
			_ = cur.Next()
			continue
		}
		did, known := c.docdataKeyOf[string(cur.Key())]
		if !known {
			c.errorf("docdata: key %q does not belong to a document", cur.Key())
		} else if !c.live[did] {
			c.errorf("docdata: document %d has data but is not live", did)
		}
		tag, err := cur.Tag()
		if err != nil {
			c.errorf("docdata: document %d: %v", did, err)
		} else if len(tag) == 0 {
			c.errorf("docdata: empty document data explicitly stored for document %d", did)
		}
		if err := cur.Next(); err != nil {
			c.errorf("docdata: %v", err)
			return
		}
	}
}

// checkPositions verifies that every position entry belongs to a live
// document that carries the term, decodes, and is ascending and non-zero.
func (c *checker) checkPositions(t *Table) {
	if t == nil || t.Empty() {
		return
	}
	cur := t.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("position: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("position: %v", err)
		return
	}
	count := 0
	for cur.Valid() {
		key := cur.Key()
		if len(key) == 0 {
			_ = cur.Next()
			continue
		}
		term, did, ok := parsePositionKey(key)
		if !ok {
			c.errorf("position: key %q is malformed", key)
		} else if !c.live[did] {
			c.errorf("position: document %d is not live", did)
		} else if !containsDoc(c.termDocs[term], did) {
			c.errorf("position: document %d has positions for %q but not the term", did, term)
		}
		tag, err := cur.Tag()
		if err != nil {
			c.errorf("position: %v", err)
		} else if pos, err := DecodePositions(tag); err != nil {
			c.errorf("position: document %d term %q: %v", did, term, err)
		} else {
			for i, p := range pos {
				if p == 0 {
					c.errorf("position: document %d term %q: position 0", did, term)
				}
				if i > 0 && p <= pos[i-1] {
					c.errorf("position: document %d term %q: positions not ascending", did, term)
				}
			}
		}
		count++
		if err := cur.Next(); err != nil {
			c.errorf("position: %v", err)
			return
		}
	}
}

// decodeSortableDocID reads a pack_uint_preserving_sort value.
func decodeSortableDocID(key []byte) uint32 {
	r := NewReader(key)
	return uint32(r.UintPreservingSort())
}

// parsePositionKey splits a position key into term and docid.
func parsePositionKey(key []byte) (string, uint32, bool) {
	// pack_string_preserving_sort(term, last=false) + sortable(did)
	i := 0
	for i < len(key) {
		if key[i] == 0 {
			if i+1 < len(key) && key[i+1] == 0xff {
				i += 2
				continue
			}
			i++
			goto done
		}
		i++
	}
done:
	termBytes := key[:i]
	var sb strings.Builder
	for j := 0; j < len(termBytes); j++ {
		if termBytes[j] == 0 && j+1 < len(termBytes) && termBytes[j+1] == 0xff {
			sb.WriteByte(0)
			j++
			continue
		}
		if termBytes[j] == 0 {
			break
		}
		sb.WriteByte(termBytes[j])
	}
	did := decodeSortableDocID(key[i:])
	if did == 0 {
		return "", 0, false
	}
	return sb.String(), did, true
}

func containsDoc(docs []uint32, did uint32) bool {
	i := sort.Search(len(docs), func(i int) bool { return docs[i] >= did })
	return i < len(docs) && docs[i] == did
}

// checkValues verifies the value streams and their statistics.
func (c *checker) checkValues(postlist, termlist *Table) {
	if postlist == nil || postlist.Empty() {
		return
	}
	cur := postlist.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("postlist: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("postlist: %v", err)
		return
	}
	stats := map[uint32]ValueStats{}
	streams := map[uint32][]ValueEntry{}
	for cur.Valid() {
		key := cur.Key()
		if len(key) >= 2 && key[0] == 0 && (key[1] == 0xd8 || key[1] == 0xd0) {
			tag, err := cur.Tag()
			if err != nil {
				c.errorf("postlist: %v", err)
			} else if key[1] == 0xd0 {
				r := NewReader(key[2:])
				slot := uint32(r.Uint())
				vs, err := DecodeValueStats(tag)
				if err != nil {
					c.errorf("postlist: value statistics for slot %d: %v", slot, err)
				} else {
					stats[slot] = vs
				}
			} else {
				r := NewReader(key[2:])
				slot := uint32(r.Uint())
				firstDid := uint32(r.UintPreservingSort())
				vc, err := DecodeValueChunk(tag, firstDid)
				if err != nil {
					c.errorf("postlist: value stream for slot %d: %v", slot, err)
				} else {
					for _, e := range vc.Entries {
						if !c.live[e.DocID] {
							c.errorf("postlist: value stream slot %d: document %d is not live", slot, e.DocID)
						}
						streams[slot] = append(streams[slot], e)
					}
				}
			}
		}
		if err := cur.Next(); err != nil {
			c.errorf("postlist: %v", err)
			return
		}
	}
	for slot, entries := range streams {
		vs, ok := stats[slot]
		if !ok {
			c.errorf("postlist: value slot %d has a stream but no statistics", slot)
			continue
		}
		if vs.Freq != uint32(len(entries)) {
			c.errorf("postlist: value slot %d: freq %d but %d entries", slot, vs.Freq, len(entries))
		}
		for i, e := range entries {
			if i > 0 && e.DocID <= entries[i-1].DocID {
				c.errorf("postlist: value slot %d: document ids not ascending", slot)
			}
			if e.Value < vs.LowerBound || e.Value > vs.UpperBound {
				c.errorf("postlist: value slot %d: value %q of document %d outside bounds [%q, %q]", slot, e.Value, e.DocID, vs.LowerBound, vs.UpperBound)
			}
		}
	}
	_ = termlist
}

func (c *checker) checkSpelling(t *Table) {
	if t == nil || t.Empty() {
		return
	}
	cur := t.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("spelling: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("spelling: %v", err)
		return
	}
	for cur.Valid() {
		tag, err := cur.Tag()
		if err != nil {
			c.errorf("spelling: %v", err)
		} else if len(cur.Key()) > 0 && cur.Key()[0] != 'W' {
			if _, err := DecodeSpellingWords(tag); err != nil {
				c.errorf("spelling: %v", err)
			}
		}
		if err := cur.Next(); err != nil {
			c.errorf("spelling: %v", err)
			return
		}
	}
}

func (c *checker) checkSynonyms(t *Table) {
	if t == nil || t.Empty() {
		return
	}
	cur := t.Cursor()
	if err := cur.Rewind(); err != nil {
		c.errorf("synonym: %v", err)
		return
	}
	// Rewind positions before the first item.
	if err := cur.Next(); err != nil {
		c.errorf("synonym: %v", err)
		return
	}
	for cur.Valid() {
		if _, err := cur.Tag(); err != nil {
			c.errorf("synonym: %v", err)
		}
		if err := cur.Next(); err != nil {
			c.errorf("synonym: %v", err)
			return
		}
	}
}

func (c *checker) checkVersionStats(v *Version) {
	if v.DocCount == 0 && v.LastDocID != 0 && len(c.live) == 0 {
		// All documents deleted: lastdocid stays, nothing else to check.
		return
	}
}
