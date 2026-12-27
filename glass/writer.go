// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_table.cc, glass_btreebase.cc, glass_freelist.cc.
// B-tree writing: add/delete/alter, copy-on-write, freelist, block splitting
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"os"
	"sync"
)

// B-tree writer (glass_table.cc, writable side).
//
// Glass never overwrites a block of the previous revision: alter() copies
// every block on the cursor path that still belongs to the previous revision
// (marking the old block free) before modifying it, which is what lets a
// reader of revision N keep working while revision N+1 is built.  Modified
// blocks are written by flush(); commit() records the new root in RootInfo.
//
// Leaves are kept dense: items are packed at the end of the block and the
// directory grows from DIR_START; MAX_FREE is the single gap between them,
// TOTAL_FREE also counts holes left by deletions/replacements (removed by
// compact()).

const (
	blockCapacity = 4
	seqStartPoint = -10
	blkUnused     = ^uint32(0)
)

// FreeList is a table's free block list (glass_freelist.h).
type FreeList struct {
	Revision         uint32
	FirstUnusedBlock uint32
	fl, flEnd, flw   flCursor
	flwAppending     bool
}

type flCursor struct {
	n uint32 // freelist block number
	c int    // read/write offset within that block
}

func (c *flCursor) equal(o flCursor) bool { return c.n == o.n && c.c == o.c }

// Pack serialises the freelist state for the version file.
func (f *FreeList) Pack() []byte {
	b := AppendUint(nil, uint64(f.Revision))
	b = AppendUint(b, uint64(f.FirstUnusedBlock))
	b = AppendUint(b, uint64(f.fl.n))
	b = AppendUint(b, uint64(f.fl.c)/4)
	b = AppendUint(b, uint64(f.flw.n))
	b = AppendUint(b, uint64(f.flw.c)/4)
	return b
}

// UnpackFreeList decodes the serialised freelist state.
func UnpackFreeList(s []byte) (*FreeList, error) {
	if len(s) == 0 {
		return &FreeList{}, nil
	}
	r := NewReader(s)
	f := &FreeList{}
	f.Revision = uint32(r.Uint())
	f.FirstUnusedBlock = uint32(r.Uint())
	f.fl.n = uint32(r.Uint())
	f.fl.c = int(r.Uint()) * 4
	f.flw.n = uint32(r.Uint())
	f.flw.c = int(r.Uint()) * 4
	if r.Err() != nil {
		return nil, fmt.Errorf("%w: bad freelist metadata", ErrCorrupt)
	}
	f.flEnd = f.flw
	return f, nil
}

// Writer is a writable glass B-tree table.
// writerCache is a small second-chance (clock) cache of committed blocks for
// a Writer.  libxapian's writer also keeps only a bounded working set in
// memory: blocks are written at commit and re-read on demand.
type writerCache struct {
	slots []writerCacheSlot
	idx   map[uint32]int
	hand  int
}

type writerCacheSlot struct {
	n     uint32
	data  []byte
	used  bool
	valid bool
}

func newWriterCache(capacity int) *writerCache {
	return &writerCache{
		slots: make([]writerCacheSlot, capacity),
		idx:   make(map[uint32]int, capacity),
	}
}

func (c *writerCache) get(n uint32) []byte {
	if i, ok := c.idx[n]; ok {
		c.slots[i].used = true
		return c.slots[i].data
	}
	return nil
}

func (c *writerCache) put(n uint32, data []byte) {
	if i, ok := c.idx[n]; ok {
		c.slots[i].data = data
		c.slots[i].used = true
		return
	}
	for {
		i := c.hand
		c.hand = (c.hand + 1) % len(c.slots)
		s := &c.slots[i]
		if s.valid && s.used {
			s.used = false
			continue
		}
		if s.valid {
			delete(c.idx, s.n)
		}
		*s = writerCacheSlot{n: n, data: data, used: true, valid: true}
		c.idx[n] = i
		return
	}
}

type Writer struct {
	Table
	dir string
	// stack is the write cursor path: stack[0] is the leaf, stack[level] the root.
	stack       []cursorLevel
	itemCount   uint32
	maxItemSize int
	freelist    *FreeList
	newRev      uint32 // revision being written (revision_number + 1)
	fakedRoot   bool
	sequential  bool
	seqCount    int
	fullCompact bool
	compressMin uint32
	buffer      []byte
	splitP      []byte
	kt          []byte // scratch item under construction
	changedN    uint32
	changedC    int
	modified    bool
	// dirty blocks by number, written on flush
	dirty map[uint32][]byte
	// freelist blocks read from disk (block number -> bytes)
	flPages map[uint32][]byte
	// flRead is the "p" buffer of GlassFreeList
	flRead  []byte
	flHave  bool
	flWrite []byte
	// itemBuf is a reusable buffer for the item being inserted (addKT copies
	// it into the block, so it can be reused for every component of a Set).
	itemBuf []byte
	// cache holds committed blocks read by the writer (bounded working set).
	cache *writerCache
	// tagBuf and plScratch are reusable scratch buffers for the posting-list
	// merge (chunk tags under construction, and the entry data of the
	// re-flowed chunks).
	tagBuf    []byte
	plScratch []byte
	// pathBuf is a reusable buffer for find's cursor path.
	pathBuf []cursorLevel
	// tagArena holds copies of chunk tags that could not be returned as a
	// view into a committed block.
	tagArena []byte
	// pooled lists the block pool entries this table holds (returned by Close).
	pooled []*cblock
}

// NewWriter opens the table for writing at revision rev+1.  When create is
// set the file is created/truncated and the table starts empty.
func NewWriter(dir string, tableID int, root RootInfo, rev uint32, create bool) (*Writer, error) {
	return newWriter(nil, dir, tableID, root, rev, create)
}

// newWriterOnFile builds one table inside a single-file database image.  All
// tables of such a database share one file, block numbers are global to it
// (block 0 holds the version block) and the table never closes the file.
func newWriterOnFile(f *os.File, tableID int, root RootInfo, rev uint32) (*Writer, error) {
	return newWriter(f, "", tableID, root, rev, false)
}

func newWriter(shared *os.File, dir string, tableID int, root RootInfo, rev uint32, create bool) (*Writer, error) {
	name := TableFiles[tableID]
	w := &Writer{
		Table:   Table{name: name, blockCache: map[uint32][]byte{}},
		dir:     dir,
		newRev:  rev + 1,
		dirty:   map[uint32][]byte{},
		flPages: map[uint32][]byte{},
		cache:   newWriterCache(writerBlockCacheLimit),
	}
	w.Table.reader = w.readBlock
	w.blockSize = root.BlockSize
	if w.blockSize == 0 {
		w.blockSize = DefaultBlockSize
	}
	var f *os.File
	if shared != nil {
		// Single-file database: the caller owns the file and block numbers
		// are global to it.
		f = shared
		w.noClose = true
	} else {
		if create {
			os.Remove(fmt.Sprintf("%s/%s.glass", dir, name))
		}
		// A table with a faked root has no file on disk (libxapian creates
		// the file when the first block is written); open lazily.
		if !root.FakeRoot {
			var ferr error
			f, ferr = os.OpenFile(fmt.Sprintf("%s/%s.glass", dir, name), os.O_RDWR|os.O_CREATE, 0o644)
			if ferr != nil {
				return nil, ferr
			}
		}
	}
	w.f = f
	// The embedded Table is used by read-only cursors obtained from a
	// Writer (e.g. the value lookup path); let it read through the same file
	// handle with its own bounded cache instead of a preloaded image.
	w.Table.f = f
	w.Table.blockSize = w.blockSize
	w.Table.revision = rev
	w.compressMin = root.CompressMin
	fl, err := UnpackFreeList(root.FreeList)
	if err != nil {
		if f != nil {
			f.Close()
		}
		return nil, err
	}
	w.freelist = fl
	w.maxItemSize = (w.blockSize - dirStart - blockCapacity*2) / blockCapacity
	if w.maxItemSize > maxItemSize {
		w.maxItemSize = maxItemSize
	}
	// GlassTable::set_block_size allocates the work buffers once (zeroed:
	// zeroed_new); they come from the block pool and go back when the table
	// closes, so they are cleared here.
	w.buffer = w.newBlock()
	clear(w.buffer)
	w.splitP = w.newBlock()
	clear(w.splitP)
	w.kt = w.newBlock()
	clear(w.kt)
	// The read-only Table view (used by cursors) must agree with the writer
	// about the root: a faked root is an empty table.
	w.Table.fake = root.FakeRoot
	w.Table.sequential = root.Sequential
	w.itemCount = root.NumEntries
	w.fakedRoot = root.FakeRoot
	w.sequential = root.Sequential
	w.level = root.Level
	w.root = root.Root
	w.changedN, w.changedC = 0, dirStart
	w.seqCount = seqStartPoint
	// The write cursor path: C[j] = stack[j], index 0 is the leaf.
	if err := w.readRoot(); err != nil {
		if f != nil && !w.noClose {
			f.Close()
		}
		return nil, err
	}
	return w, nil
}

// maxItemSize is the largest item the format allows.
const maxItemSize = (0xffff &^ ((iCompressedBit | iLastBit | iFirstBit) << 8)) + 3

// writerBlockCacheLimit bounds the committed-block cache a Writer keeps;
// libxapian's writer likewise uses a small buffered block cache rather than
// holding a whole table in memory.  Blocks are written at commit, so an
// evicted block is simply re-read from the file.
const writerBlockCacheLimit = 48

// readBlock overrides Table.readBlock to consult dirty blocks first, then a
// bounded cache of committed blocks, before reading the file.
func (w *Writer) readBlock(n uint32) ([]byte, error) {
	if b, ok := w.dirty[n]; ok {
		return b, nil
	}
	if w.cache != nil {
		if b := w.cache.get(n); b != nil {
			return b, nil
		}
	}
	if w.f == nil {
		return nil, fmt.Errorf("glass: %s: block %d not written yet", w.name, n)
	}
	// block_to_cursor reads into the cursor's own block (C_[j].init allocates
	// it once): take the buffer from the pool, back when the table closes.
	buf := w.newBlock()
	if _, err := w.f.ReadAt(buf, int64(n)*int64(w.blockSize)); err != nil {
		w.dropBlock(buf)
		return nil, fmt.Errorf("glass: %s: read block %d: %w", w.name, n, err)
	}
	if int(buf[4]) == levelFreelist {
		return nil, fmt.Errorf("glass: %s: block %d is a freelist block", w.name, n)
	}
	if w.cache != nil {
		w.cache.put(n, buf)
	}
	return buf, nil
}

// readRoot loads the root into the write cursor (GlassTable::read_root).
func (w *Writer) readRoot() error {
	if w.fakedRoot {
		p := make([]byte, w.blockSize)
		o := w.blockSize - 2 - 1
		// fake root item: an item of size I2+K1 holds key length 0 and no
		// tag; the stored length is size-3, i.e. zero, with the first/last
		// component bits set (LeafItem_wr::fake_root_item).
		binary.BigEndian.PutUint16(p[o:], (iFirstBit|iLastBit)<<8)
		binary.BigEndian.PutUint16(p[dirStart:], uint16(o))
		setDirEnd(p, dirStart+2)
		o -= dirStart + 2
		setMaxFree(p, o)
		setTotalFree(p, o)
		setLevel(p, 0)
		setRevision(p, w.newRev)
		n := w.getBlockPlain()
		w.dirty[n] = p
		w.stack = append(w.stack[:0], cursorLevel{n: n, p: p, c: -1})
		return nil
	}
	if _, err := w.readBlock(w.root); err != nil {
		return err
	}
	return w.loadRootPath()
}

// loadRootPath loads the cursor path from the root down to the leftmost leaf
// into stack order (stack[0] = leaf, stack[level] = root), checking that the
// root block is not from a newer revision than the table being written.
func (w *Writer) loadRootPath() error {
	p, err := w.readBlock(w.root)
	if err != nil {
		return err
	}
	if revisionOf(p) > w.newRev-1 {
		return fmt.Errorf("glass: %s: block %d modified in a newer revision", w.name, w.root)
	}
	path := make([]cursorLevel, 0, w.level+1)
	path = append(path, cursorLevel{n: w.root, p: p, c: dirStart})
	for j := w.level; j > 0; j-- {
		top := &path[len(path)-1]
		child := branchItemAt(top.p, dirStart).block
		cp, err := w.readBlock(child)
		if err != nil {
			return err
		}
		path = append(path, cursorLevel{n: child, p: cp, c: dirStart})
	}
	// The path was built root first; reverse it so stack[0] is the leaf.
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	w.stack = append(w.stack[:0], path...)
	return nil
}

// syncRoot copies the cursor's root block number into w.root.  A table whose
// root was faked becomes a real one as soon as anything is written.
func (w *Writer) syncRoot() {
	if w.fakedRoot && w.modified {
		w.fakedRoot = false
		w.Table.fake = false
	}
	if !w.fakedRoot {
		w.root = w.stack[w.level].n
	}
}

func setDirEnd(p []byte, v int)        { binary.BigEndian.PutUint16(p[9:], uint16(v)) }
func setMaxFree(p []byte, v int)       { binary.BigEndian.PutUint16(p[5:], uint16(v)) }
func setTotalFree(p []byte, v int)     { binary.BigEndian.PutUint16(p[7:], uint16(v)) }
func setLevel(p []byte, v int)         { p[4] = byte(v) }
func setRevision(p []byte, rev uint32) { binary.BigEndian.PutUint32(p, rev) }
func maxFree(p []byte) int             { return int(binary.BigEndian.Uint16(p[5:])) }
func totalFree(p []byte) int           { return int(binary.BigEndian.Uint16(p[7:])) }

func setDirEntry(p []byte, c, v int) { binary.BigEndian.PutUint16(p[c:], uint16(v)) }

// ---------- free list (glass_freelist.cc) ----------

const (
	flBase     = 8
	flEntryEnd = 4 // offset of the "next freelist block" entry
)

func (w *Writer) readFLBlock(n uint32) ([]byte, error) {
	if b, ok := w.dirty[n]; ok {
		return b, nil
	}
	if w.f == nil {
		// No file yet: an all-unused freelist block.
		b := make([]byte, w.blockSize)
		for i := range b {
			b[i] = 0xff
		}
		return b, nil
	}
	if w.cache != nil {
		if b := w.cache.get(n); b != nil {
			return b, nil
		}
	}
	b := make([]byte, w.blockSize)
	if _, err := w.f.ReadAt(b, int64(n)*int64(w.blockSize)); err != nil {
		return nil, fmt.Errorf("glass: %s: read freelist block %d: %w", w.name, n, err)
	}
	if w.cache != nil {
		w.cache.put(n, b)
	}
	return b, nil
}

// getBlock returns a free block number, extending the file if necessary
// (GlassFreeList::get_block).  When following the chain to the next freelist
// block, the old freelist block is handed to blkToFree instead of being freed
// right away: the caller (markBlockUnused) frees it only after it has written
// its own entry, so a nested allocation cannot overwrite that entry.
func (w *Writer) getBlock(blkToFree *uint32) uint32 {
	fl := w.freelist
	if fl.fl.equal(fl.flEnd) {
		n := fl.FirstUnusedBlock
		fl.FirstUnusedBlock++
		return n
	}
	if !w.flHave {
		p, err := w.readFLBlock(fl.fl.n)
		if err != nil {
			panic(err)
		}
		w.flRead = append([]byte(nil), p...)
		w.flHave = true
	}
	if fl.fl.c != w.blockSize-flEntryEnd {
		blk := binary.BigEndian.Uint32(w.flRead[fl.fl.c:])
		if blk == blkUnused {
			panic("glass: ran off end of freelist")
		}
		fl.fl.c += 4
		return blk
	}
	old := fl.fl.n
	fl.fl.n = binary.BigEndian.Uint32(w.flRead[fl.fl.c:])
	if fl.fl.n == blkUnused {
		panic("glass: freelist next pointer invalid")
	}
	fl.fl.c = flBase
	p, err := w.readFLBlock(fl.fl.n)
	if err != nil {
		panic(err)
	}
	w.flRead = append(w.flRead[:0], p...)
	if blkToFree != nil {
		if *blkToFree != blkUnused {
			panic("glass: freelist: block already pending")
		}
		*blkToFree = old
	} else {
		w.markBlockUnused(old)
	}
	return w.getBlock(blkToFree)
}

// getBlockPlain is getBlock for callers outside markBlockUnused.
func (w *Writer) getBlockPlain() uint32 { return w.getBlock(nil) }

// markBlockUnused returns block blk to the free list
// (GlassFreeList::mark_block_unused).
func (w *Writer) markBlockUnused(blk uint32) {
	fl := w.freelist
	var blkToFree = blkUnused
	if w.flWrite == nil {
		w.flWrite = make([]byte, w.blockSize)
		if fl.flw.c != 0 {
			p, err := w.readFLBlock(fl.flw.n)
			if err != nil {
				panic(err)
			}
			copy(w.flWrite, p)
			w.freelist.flwAppending = true
		}
	}
	if fl.flw.c == 0 {
		n := w.getBlock(&blkToFree)
		fl.flw.n = n
		fl.flw.c = flBase
		if fl.fl.c == 0 {
			fl.fl = fl.flw
			fl.flEnd = fl.flw
		}
		w.freelist.flwAppending = n == fl.FirstUnusedBlock-1
		binary.BigEndian.PutUint32(w.flWrite[w.blockSize-flEntryEnd:], blkUnused)
	} else if fl.flw.c == w.blockSize-flEntryEnd {
		// blk is free only after the current revision is released, so it
		// cannot be used as the next freelist block.
		n := w.getBlock(&blkToFree)
		binary.BigEndian.PutUint32(w.flWrite[fl.flw.c:], n)
		w.writeFLBlock(fl.flw.n, w.flWrite, fl.Revision+1)
		if w.flHave && fl.flw.n == fl.fl.n {
			copy(w.flRead, w.flWrite)
		}
		fl.flw.n = n
		fl.flw.c = flBase
		w.freelist.flwAppending = n == fl.FirstUnusedBlock-1
		binary.BigEndian.PutUint32(w.flWrite[w.blockSize-flEntryEnd:], blkUnused)
	}
	binary.BigEndian.PutUint32(w.flWrite[fl.flw.c:], blk)
	fl.flw.c += 4
	// A block freed here is free only after this revision is released
	// (libxapian: "blk is free *after* the current revision gets released"):
	// it goes into the write-side freelist block flw, which get_block does
	// not read until the commit advances fl_end past it.  Publishing the
	// entry to the read-side buffer here would let get_block hand the block
	// out again within this revision and overwrite a block a reader is
	// still reading as part of the previous revision.
	if blkToFree != blkUnused {
		w.markBlockUnused(blkToFree)
	}
}

// writeFLBlock stores a freelist block (level 254).
func (w *Writer) writeFLBlock(n uint32, p []byte, rev uint32) {
	setRevision(p, rev)
	binary.BigEndian.PutUint32(p[4:], 0)
	setLevel(p, levelFreelist)
	w.dirty[n] = append([]byte(nil), p...)
}

// flCommit flushes the pending freelist block (GlassFreeList::commit).
func (w *Writer) flCommit(rev uint32) {
	fl := w.freelist
	if w.flWrite != nil && fl.flw.c != 0 {
		for i := int(fl.flw.c); i < w.blockSize-flEntryEnd; i++ {
			w.flWrite[i] = 0xff
		}
		w.writeFLBlock(fl.flw.n, w.flWrite, rev)
		if w.flHave && fl.flw.n == fl.fl.n {
			// GlassFreeList::commit copies the flushed block into the
			// read-side buffer when both cursors are on the same block.
			copy(w.flRead, w.flWrite)
		}
		w.freelist.flwAppending = true
		fl.flEnd = fl.flw
	}
}

// ---------- cursor navigation on the write path ----------

// find positions the write cursor on the last item <= (key, comp) and
// reports an exact match.  It works on in-memory blocks so that later edits
// see earlier ones.
func (w *Writer) find(key []byte, comp int) (bool, error) {
	truncated := len(key) > maxKeyLen
	if truncated {
		// Position on the truncated form but never report an exact match.
		key = key[:maxKeyLen]
	}
	if w.fakedRoot {
		// Only the fake root item exists; the search key is greater.
		w.stack[0].c = dirStart
		return false, nil
	}
	p, err := w.readBlock(w.root)
	if err != nil {
		return false, err
	}
	w.checkBlock("find-root", p)
	// Root first, leaf last; the path is then reversed so that stack[0] is
	// the leaf and stack[level] the root (libxapian's C[0..level]).
	path := w.pathBuf[:0]
	path = append(path, cursorLevel{n: w.root, p: p, c: -1})
	for j := w.level; j > 0; j-- {
		top := &path[len(path)-1]
		w.checkBlock("find-descend", top.p)
		top.c = findInBranchComp(top.p, key, comp)
		child := branchItemAt(top.p, top.c).block
		cp, err := w.readBlock(child)
		if err != nil {
			return false, err
		}
		path = append(path, cursorLevel{n: child, p: cp, c: -1})
	}
	leaf := &path[len(path)-1]
	idx, exact := findInLeafComp(leaf.p, key, comp)
	leaf.c = idx
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	w.stack = append(w.stack[:0], path...)
	w.pathBuf = path[:0]

	if truncated {
		exact = false
	}
	return exact, nil
}

// findInBranchComp returns the index of the last branch item whose key is
// <= (key, comp).  A branch item's key is the smallest key in its subtree,
// so an exact match must descend into that subtree (take the >= side).
func findInBranchComp(p []byte, key []byte, comp int) int {
	end := dirEnd(p)
	lo, hi := dirStart, end
	for hi-lo > 2 {
		mid := lo + ((hi-lo)/4)*2
		if branchItemAt(p, mid).compare(key, comp) <= 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

func findInLeafComp(p []byte, key []byte, comp int) (int, bool) {
	end := dirEnd(p)
	// Start one slot before the first item: a key smaller than every item
	// must be inserted before it (libxapian's find_in_leaf starts at
	// DIR_START - D2).
	lo, hi := dirStart-2, end
	exact := false
	for hi-lo > 2 {
		mid := lo + ((hi-lo)/4)*2
		r := leafItemAt(p, mid).compare(key, comp)
		if r < 0 {
			lo = mid
		} else {
			hi = mid
			if r == 0 {
				exact = true
				lo = mid
				break
			}
		}
	}
	if !exact {
		if hi < end && leafItemAt(p, hi).compare(key, comp) == 0 {
			return hi, true
		}
		if lo >= dirStart && leafItemAt(p, lo).compare(key, comp) == 0 {
			exact = true
		}
	}
	return lo, exact
}

// nextItem advances the write cursor by one item (any component).
// nextItem advances the write cursor by one item, descending into the next
// leaf when the current one is exhausted.  It reports false past the end.
func (w *Writer) nextItem() bool {
	j := 0
	for {
		top := &w.stack[j]
		c2 := top.c + 2
		if c2 < dirEnd(top.p) {
			top.c = c2
			break
		}
		j++
		if j >= len(w.stack) {
			return false
		}
	}
	for ; j > 0; j-- {
		parent := w.stack[j]
		child := branchItemAt(parent.p, parent.c).block
		cp, err := w.readBlock(child)
		if err != nil {
			panic(err)
		}
		w.stack[j-1] = cursorLevel{n: child, p: cp, c: dirStart}
	}
	return true
}

// alter implements copy-on-write for the cursor path: every block on the path
// that belongs to the previous revision gets a new block number (the old one
// is freed) and revision newRev.  Blocks already written in this revision are
// modified in place.  (GlassTable::alter)
func (w *Writer) alter() { w.alterAt(0) }

// findEntry is GlassCursor::find_entry: like find, but when the key is not
// present and the descent landed before the first item of a leaf (branch
// keys are truncated to the bytes that distinguish them, so the entry before
// the key can be in the previous leaf), step back to it: "C[0].c =
// DIR_START; prev(C, 0)".  The insertion position of add/del is find's (the
// leaf a key sorts into), not this one.
func (w *Writer) findEntry(key []byte, comp int) (bool, error) {
	found, err := w.find(key, comp)
	if err != nil || found || len(w.stack) == 0 || w.stack[0].c >= dirStart {
		return found, err
	}
	w.stack[0].c = dirStart
	if _, err := w.stepBackItem(); err != nil {
		return false, err
	}
	return false, nil
}

// alterAt// alterAt is alter() starting at level j; levels below j are already new.
//
// Like GlassTable::alter(), each old-revision block on the path is copied to
// a fresh block and the parent's pointer to it is updated.  The update is
// written into the parent's in-memory block *before* the parent itself is
// copied, and the loop then continues upward so that the grandparent learns
// the parent's new number.  A block that is already part of the new revision
// needs no work: the level above already points at it (the split code keeps
// the cursor and the parent's slot consistent, as libxapian does).
func (w *Writer) alterAt(j int) {
	n, copied := w.ensureNew(j)
	if !copied {
		return
	}
	if j == w.level {
		w.root = n
		return
	}
	for {
		parent := &w.stack[j+1]
		pn, pcopied := w.ensureNew(j + 1)
		if pcopied && j+1 == w.level {
			w.root = pn
		}
		off := dirEntry(parent.p, parent.c)
		binary.BigEndian.PutUint32(parent.p[off:], n)
		if !pcopied || j+1 == w.level {
			return
		}
		// The parent was just copied: its own parent must point at the copy.
		j++
		n = pn
	}
}

// ensureNew makes stack[j] part of the new revision, copying it to a fresh
// block (and freeing the old one) when it still belongs to a previous
// revision.  It returns the block number and whether a copy was made.
func (w *Writer) ensureNew(j int) (uint32, bool) {
	top := &w.stack[j]
	if revisionOf(top.p) == w.newRev && w.isDirty(top.n) {
		return top.n, false
	}
	w.markBlockUnused(top.n)
	n := w.getBlockPlain()
	// The modified block is the cursor level's own buffer (C_[j].p): take
	// it from the pool rather than allocating; Close returns it.
	cp := append([]byte(nil), top.p...)
	setRevision(cp, w.newRev)
	w.dirty[n] = cp
	top.n = n
	top.p = cp
	return n, true
}

// isDirty reports whether block n was written in the new revision.
func (w *Writer) isDirty(n uint32) bool {
	_, ok := w.dirty[n]
	return ok
}

// CheckAll validates every block on the cursor path; tests call it after
// operations to catch structural corruption where it is introduced.
func (w *Writer) CheckAll(where string) {
	for j := range w.stack {
		w.checkBlock(where, w.stack[j].p)
	}
}

// checkBlock panics with a description if a block's directory points outside
// the block; it is used to catch corruption at the point it is introduced.
// debugChecks enables the full item-by-item block invariant scan (every
// directory entry and item extent) in checkBlock.  It is off by default: the
// write paths (addItemToLeaf/Branch, compact, alter) already keep the
// invariants, and the hot search path only needs the O(1) directory bounds.
// Tests and xapian-check style verification turn it on.
var debugChecks = false

// SetDebugChecks enables or disables exhaustive B-tree block invariant
// checking on every block the writer touches (verification only; it slows
// writes down considerably).
func SetDebugChecks(on bool) { debugChecks = on }

func (w *Writer) checkBlock(where string, p []byte) {
	de := dirEnd(p)
	if de < dirStart || de > w.blockSize || (de-dirStart)%2 != 0 {
		panic(fmt.Sprintf("glass: %s: %s dirEnd=%d", w.name, where, de))
	}
	if !debugChecks {
		return
	}
	for c := dirStart; c < de; c += 2 {
		off := dirEntry(p, c)
		if off < de || off+3 > w.blockSize {
			panic(fmt.Sprintf("glass: %s: %s dir[%d]=%d (dirEnd=%d) level=%d",
				w.name, where, c, off, de, levelOf(p)))
		}
		var end int
		if levelOf(p) == 0 {
			end = off + leafItemAt(p, c).size
		} else {
			end = off + 4 + 1 + int(p[off+4]) + 2
		}
		if end > w.blockSize {
			panic(fmt.Sprintf("glass: %s: %s item at dir[%d]=%d ends at %d (block %d) level=%d",
				w.name, where, c, off, end, w.blockSize, levelOf(p)))
		}
	}
}

// compact repacks a block's items to the end (GlassTable::compact).
func (w *Writer) compact(p []byte) {
	w.checkBlock("compact", p)
	e := w.blockSize
	dirEndV := dirEnd(p)
	b := w.buffer
	for c := dirStart; c < dirEndV; c += 2 {
		var l int
		if levelOf(p) == 0 {
			l = leafItemAt(p, c).size
		} else {
			l = len(branchItemAt(p, c).key) + 1 + 2 + 4
		}
		e -= l
		off := dirEntry(p, c)
		if l < 0 || off < dirEndV || off+l > w.blockSize || e < 0 {
			var desc string
			for cc := dirStart; cc < dirEndV; cc += 2 {
				o := dirEntry(p, cc)
				k := 0
				if o+3 <= len(p) {
					k = int(p[o+2])
				}
				desc += fmt.Sprintf(" [%d]=%d(k%d)", cc, o, k)
			}
			panic(fmt.Sprintf("glass: %s: corrupt item at dir %d (off=%d len=%d dirEnd=%d level=%d) e=%d dir:%s",
				w.name, c, off, l, dirEndV, levelOf(p), e, desc))
		}
		copy(b[e:], p[off:off+l])
		setDirEntry(p, c, e)
	}
	copy(p[e:], b[e:])
	e -= dirEndV
	setTotalFree(p, e)
	setMaxFree(p, e)
}

// midPoint finds a split point near the middle (GlassTable::mid_point).
func (w *Writer) midPoint(p []byte) int {
	n := 0
	dirEndV := dirEnd(p)
	size := w.blockSize - totalFree(p) - dirEndV
	for c := dirStart; c < dirEndV; c += 2 {
		var l int
		if levelOf(p) == 0 {
			l = leafItemAt(p, c).size
		} else {
			l = len(branchItemAt(p, c).key) + 1 + 2 + 4
		}
		n += 2 * l
		if n >= size {
			if l < n-size {
				return c
			}
			return c + 2
		}
	}
	return dirEndV
}

// addItemToLeaf inserts the item bytes at directory slot c.
func (w *Writer) addItemToLeaf(p []byte, item []byte, c int) {
	dirEndV := dirEnd(p)
	needed := len(item) + 2
	newTotal := totalFree(p) - needed
	newMax := maxFree(p) - needed
	copy(p[c+2:], p[c:dirEndV])
	dirEndV += 2
	setDirEnd(p, dirEndV)
	o := dirEndV + newMax
	setDirEntry(p, c, o)
	copy(p[o:], item)
	setMaxFree(p, newMax)
	setTotalFree(p, newTotal)
	w.checkBlock("addItemToLeaf", p)
}

// addItemToBranch inserts a branch item at directory slot c.
func (w *Writer) addItemToBranch(p []byte, item []byte, c int) {
	dirEndV := dirEnd(p)
	needed := len(item) + 2
	newTotal := totalFree(p) - needed
	newMax := maxFree(p) - needed
	copy(p[c+2:], p[c:dirEndV])
	dirEndV += 2
	setDirEnd(p, dirEndV)
	o := dirEndV + newMax
	setDirEntry(p, c, o)
	copy(p[o:], item)
	setMaxFree(p, newMax)
	setTotalFree(p, newTotal)
	w.checkBlock("addItemToBranch", p)
}

// addLeafItem adds a leaf item at the cursor's leaf slot
// (GlassTable::add_leaf_item).
func (w *Writer) addLeafItem(item []byte) error {
	p := w.stack[0].p
	c := w.stack[0].c
	if levelOf(p) != 0 || len(w.stack) != w.level+1 {
		panic(fmt.Sprintf("glass: addLeafItem: stack[0] is level %d, stack=%d level=%d", levelOf(p), len(w.stack), w.level))
	}
	needed := len(item) + 2
	if totalFree(p) < needed {
		var m int
		if w.seqCount < 0 {
			m = w.midPoint(p)
		} else {
			m = c
		}
		splitN := w.stack[0].n
		newN := w.getBlockPlain()
		split := append([]byte(nil), p...)
		setDirEnd(split, m)
		w.compact(split)
		residue := dirEnd(p) - m
		// Move only the directory entries (libxapian: memmove of `residue`
		// bytes); the item data stays where it is and compact() re-slots it.
		copy(p[dirStart:dirStart+residue], p[m:m+residue])
		setDirEnd(p, dirStart+residue)
		w.compact(p)
		var addToUpper bool
		if w.seqCount < 0 {
			addToUpper = c >= m
		} else {
			addToUpper = totalFree(split) < needed
		}
		// The upper half always takes the new block number (the cursor must
		// already sit on it when the separating key is entered above); the
		// lower half keeps the original one.
		w.stack[0].n = newN
		var n uint32
		if addToUpper {
			c -= m - dirStart
			w.addItemToLeaf(p, item, c)
			n = newN
		} else {
			w.addItemToLeaf(split, item, c)
			n = splitN
		}
		w.dirty[newN] = p
		w.dirty[splitN] = split
		if w.level == 0 {
			// The new root's null key points at the lower half.
			w.splitRoot(splitN)
		}
		w.enterKeyAboveLeaf(split, p)
		w.changedN = n
		w.changedC = c
		return nil
	}
	if maxFree(p) < needed {
		w.compact(p)
	}
	w.addItemToLeaf(p, item, c)
	w.changedN = w.stack[0].n
	w.changedC = c
	return nil
}

// splitRoot grows the tree by one level above the leaf (GlassTable::split_root).
func (w *Writer) splitRoot(splitN uint32) {
	w.level++
	if w.level >= 10 {
		panic("glass: Btree has grown impossibly large")
	}
	q := make([]byte, w.blockSize)
	n := w.getBlockPlain()
	setRevision(q, w.newRev)
	setLevel(q, w.level)
	setDirEnd(q, dirStart)
	w.compact(q)
	w.dirty[n] = q
	w.root = n
	// The new root sits above the old root: append it at index level.
	// (stack[0] remains the leaf.)
	w.stack = append(w.stack, cursorLevel{n: n, p: q, c: dirStart})
	// A null key pointing to the lower half just split off.
	item := make([]byte, 7)
	binary.BigEndian.PutUint32(item, splitN)
	item[4] = 0 // key length 0
	binary.BigEndian.PutUint16(item[5:], 0)
	w.addBranchItem(item, w.level)
}

// enterKeyAboveLeaf inserts the separating key between split (lower) and p
// (upper) into the parent (GlassTable::enter_key_above_leaf).
func (w *Writer) enterKeyAboveLeaf(split, p []byte) {
	last := leafItemAt(split, dirEnd(split)-2)
	first := leafItemAt(p, dirStart)
	prevKey, newKey := last.key, first.key
	newComp := first.comp
	blockNumber := w.stack[0].n
	// Truncate the key to the shortest prefix that differs from prevKey.
	i := 0
	minLen := len(newKey)
	if len(prevKey) < minLen {
		minLen = len(prevKey)
	}
	for i < minLen && prevKey[i] == newKey[i] {
		i++
	}
	if i < len(newKey) {
		i++
	}
	item := make([]byte, 4+1+i+2)
	binary.BigEndian.PutUint32(item, blockNumber)
	item[4] = byte(i)
	copy(item[5:], newKey[:i])
	binary.BigEndian.PutUint16(item[5+i:], uint16(newComp))
	w.stack[1].c += 2
	w.alterAt(1)
	w.addBranchItem(item, 1)
}

// enterKeyAboveBranch inserts the key of the first item of the upper half
// into level j (GlassTable::enter_key_above_branch).
func (w *Writer) enterKeyAboveBranch(j int, upper []byte) {
	blockNumber := w.stack[j-1].n
	first := branchItemAt(upper, dirStart)
	item := make([]byte, 4+1+len(first.key)+2)
	binary.BigEndian.PutUint32(item, blockNumber)
	item[4] = byte(len(first.key))
	copy(item[5:], first.key)
	binary.BigEndian.PutUint16(item[5+len(first.key):], uint16(first.comp))
	w.stack[j].c += 2
	w.alterAt(j)
	w.addBranchItem(item, j)
}

// addBranchItem adds a branch item at level j (GlassTable::add_branch_item).
func (w *Writer) addBranchItem(item []byte, j int) {
	p := w.stack[j].p
	c := w.stack[j].c
	needed := len(item) + 2
	if totalFree(p) < needed {
		var m int
		if w.seqCount < 0 {
			m = w.midPoint(p)
		} else {
			m = c
		}
		splitN := w.stack[j].n
		newN := w.getBlockPlain()
		split := append([]byte(nil), p...)
		setDirEnd(split, m)
		w.compact(split)
		residue := dirEnd(p) - m
		// Move only the directory entries (libxapian: memmove of `residue`
		// bytes); the item data stays where it is and compact() re-slots it.
		copy(p[dirStart:dirStart+residue], p[m:m+residue])
		setDirEnd(p, dirStart+residue)
		w.compact(p)
		var addToUpper bool
		if w.seqCount < 0 {
			addToUpper = c >= m
		} else {
			addToUpper = totalFree(split) < needed
		}
		if addToUpper {
			c -= m - dirStart
			w.addItemToBranch(p, item, c)
		} else {
			w.addItemToBranch(split, item, c)
		}
		// The upper half takes the new block number, the lower half keeps
		// the original one; both are new-revision blocks.  The cursor stays
		// on the upper half (libxapian leaves C[j] there too): the parent's
		// slot, advanced below, points at exactly that block.
		w.stack[j].n = newN
		w.stack[j].p = p
		w.dirty[newN] = p
		w.dirty[splitN] = split
		if j == w.level {
			// Growing the tree: the upper half becomes the old root's
			// right sibling under a brand-new root.  splitRoot appends the
			// new level and inserts a null key pointing at the lower half.
			w.splitRoot(splitN)
			// Now level == j + 1: enter the separating key into the new root
			// after its null-key entry.
			w.enterKeyAboveBranch(w.level, p)
		} else {
			w.enterKeyAboveBranch(j+1, p)
		}
		// The first key of the upper half is redundant with the branch item
		// just entered above it; nulling it saves space.
		it := branchItemAt(p, dirStart)
		off := dirEntry(p, dirStart)
		newTotal := totalFree(p) + len(it.key)
		binary.BigEndian.PutUint32(p[off:], it.block)
		p[off+4] = 0
		binary.BigEndian.PutUint16(p[off+5:], 0)
		setTotalFree(p, newTotal)
	} else {
		if maxFree(p) < needed {
			w.compact(p)
		}
		w.addItemToBranch(p, item, c)
	}
}

// ---------- item construction ----------

// leafItemBytes builds a leaf item from key, component number, tag chunk and
// flags (LeafItem_wr::set_tag).
func leafItemBytes(key []byte, comp int, chunk []byte, compressed bool, i, m int) []byte {
	return buildLeafItem(nil, key, comp, chunk, compressed, i, m)
}

// buildLeafItem appends a leaf item to buf (which may be a reusable buffer)
// and returns the extended slice.
func buildLeafItem(buf []byte, key []byte, comp int, chunk []byte, compressed bool, i, m int) []byte {
	cd := 2 + 1 + len(key)
	if i > 1 {
		cd += 2
	}
	item := append(buf, make([]byte, cd+len(chunk))...)
	size := cd + len(chunk)
	flags := 0
	if compressed {
		flags |= iCompressedBit << 8
	}
	if i == m {
		flags |= iLastBit << 8
	}
	if i == 1 {
		flags |= iFirstBit << 8
	}
	binary.BigEndian.PutUint16(item, uint16((size-3)|flags))
	item[2] = byte(len(key))
	copy(item[3:], key)
	if i > 1 {
		binary.BigEndian.PutUint16(item[3+len(key):], uint16(comp))
	}
	copy(item[cd:], chunk)
	return item
}

// Set assigns tag to key, replacing any previous value (GlassTable::add).
func (w *Writer) Set(key, tag []byte) error {
	if len(key) > maxKeyLen {
		return fmt.Errorf("glass: key too long: %d bytes, maximum is %d", len(key), maxKeyLen)
	}
	tagData := tag
	compressed := false
	if w.compressMin > 0 && len(tag) > int(w.compressMin) {
		if c, ok := zlibCompress(tag); ok {
			compressed = true
			tagData = c
		}
	}
	cd := len(key) + 1 + 2 + 2
	L := w.maxItemSize - cd // largest amount of tag data for any chunk
	firstL := L + 2         // amount for chunk 1 (no component counter)
	if len(tagData) <= firstL {
		// The whole tag clearly fits in one item.
		firstL = len(tagData)
	}
	found, err := w.find(key, 1)
	if err != nil {
		return err
	}
	if len(tagData) > L+2 && !found {
		// Fill the current block's leftover space with the first chunk when
		// that avoids an extra item (GlassTable::add).  The cursor sits on
		// the last item <= key, i.e. the insertion point's block.
		p := w.stack[0].p
		n := totalFree(p) % (w.maxItemSize + 2)
		if n > 2+cd {
			n -= 2 + cd
			last := (len(tagData) - 2) % L
			if n >= last || (w.fullCompact && n >= len(key)+34) {
				firstL = n + 2
			}
		}
	}
	m := (len(tagData)-firstL+L-1)/L + 1
	if m >= 1<<16 {
		return fmt.Errorf("glass: tag of size %d is too large to store", len(tagData))
	}
	o := 0
	residue := len(tagData)
	replacement := false
	componentsToDel := false
	for i := 1; i <= m; i++ {
		l := L
		if i == m {
			l = residue
		} else if i == 1 {
			l = firstL
		}
		thisCd := cd
		if i == 1 {
			thisCd = cd - 2
		}
		item := buildLeafItem(w.itemBuf[:0], key, i, tagData[o:o+l], compressed, i, m)
		w.itemBuf = item
		_ = thisCd
		o += l
		residue -= l
		if i > 1 {
			found, err = w.find(key, i)
			if err != nil {
				return err
			}
		}
		result := w.addKT(found, item)
		if result != 0 {
			replacement = true
		}
		componentsToDel = result == 1
	}
	if componentsToDel {
		i := m
		for {
			i++
			r, err := w.deleteKT(key, i)
			if err != nil {
				return err
			}
			if r != 1 {
				break
			}
		}
	}
	if !replacement {
		w.itemCount++
	}
	w.modified = true
	return nil
}

// addKT inserts or replaces the item at the cursor (GlassTable::add_kt).
func (w *Writer) addKT(found bool, item []byte) int {
	w.alter()
	// Any write turns a faked root into a real block: the cursor already
	// holds it, so later searches must descend the tree instead of taking
	// the fake-root shortcut.  Record the block the fake root lived in as
	// the root (in a single-file database that is not block 0).
	if w.fakedRoot {
		w.fakedRoot = false
		w.Table.fake = false
		w.root = w.stack[w.level].n
	}
	if found {
		w.seqCount = seqStartPoint
		w.sequential = false
		p := w.stack[0].p
		c := w.stack[0].c
		it := leafItemAt(p, c)
		needed := len(item) - it.size
		result := 1
		if it.lastComponent() {
			result = 2
		}
		if needed <= 0 {
			copy(p[it.off:], item)
			setTotalFree(p, totalFree(p)-needed)
		} else {
			newMax := maxFree(p) - len(item)
			if newMax >= 0 {
				o := dirEnd(p) + newMax
				copy(p[o:], item)
				setDirEntry(p, c, o)
				setMaxFree(p, newMax)
				setTotalFree(p, totalFree(p)-needed)
			} else {
				w.deleteLeafItem(false)
				w.addLeafItem(item)
			}
		}
		return result
	}
	if w.changedN == w.stack[0].n && w.changedC == w.stack[0].c {
		if w.seqCount < 0 {
			w.seqCount++
		}
	} else {
		w.seqCount = seqStartPoint
		w.sequential = false
	}
	w.stack[0].c += 2
	w.addLeafItem(item)
	return 0
}

// deleteLeafItem removes the leaf item at the cursor (GlassTable::delete_leaf_item).
func (w *Writer) deleteLeafItem(repeatedly bool) {
	p := w.stack[0].p
	c := w.stack[0].c
	ktLen := leafItemAt(p, c).size
	dirEndV := dirEnd(p) - 2
	copy(p[c:], p[c+2:dirEndV+2])
	setDirEnd(p, dirEndV)
	setMaxFree(p, maxFree(p)+2)
	setTotalFree(p, totalFree(p)+ktLen+2)
	if !repeatedly {
		return
	}
	if w.level > 0 && dirEndV == dirStart {
		w.markBlockUnused(w.stack[0].n)
		delete(w.dirty, w.stack[0].n)
		w.alterAt(1)
		w.deleteBranchItem(1)
	}
}

// deleteBranchItem removes a branch item at level j (GlassTable::delete_branch_item).
func (w *Writer) deleteBranchItem(j int) {
	p := w.stack[j].p
	c := w.stack[j].c
	ktLen := len(branchItemAt(p, c).key) + 1 + 2 + 4
	dirEndV := dirEnd(p) - 2
	copy(p[c:], p[c+2:dirEndV+2])
	setDirEnd(p, dirEndV)
	setMaxFree(p, maxFree(p)+2)
	setTotalFree(p, totalFree(p)+ktLen+2)
	if j < w.level {
		if dirEndV == dirStart {
			w.markBlockUnused(w.stack[j].n)
			delete(w.dirty, w.stack[j].n)
			w.alterAt(j + 1)
			w.deleteBranchItem(j + 1)
		}
		return
	}
	// A root with a single item loses a level (GlassTable::delete_branch_item).
	// Re-read dir_end from the block that is now the root after each step.
	dirEndV = dirEnd(w.stack[w.level].p)
	for dirEndV == dirStart+2 && w.level > 0 {
		newRoot := branchItemAt(w.stack[w.level].p, dirStart).block
		w.markBlockUnused(w.stack[w.level].n)
		delete(w.dirty, w.stack[w.level].n)
		w.stack = w.stack[:w.level]
		w.level--
		w.root = newRoot
		rp, err := w.readBlock(newRoot)
		if err != nil {
			panic(err)
		}
		w.stack[w.level] = cursorLevel{n: newRoot, p: rp, c: dirStart}
		dirEndV = dirEnd(rp)
	}
}

// deleteKT deletes the component at the cursor (GlassTable::delete_kt).
func (w *Writer) deleteKT(key []byte, comp int) (int, error) {
	w.seqCount = seqStartPoint
	w.sequential = false
	found, err := w.find(key, comp)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	result := 1
	if leafItemAt(w.stack[0].p, w.stack[0].c).lastComponent() {
		result = 2
	}
	w.alter()
	w.deleteLeafItem(true)
	return result, nil
}

// Delete removes key and all its components (GlassTable::del).  Deleting an
// absent key, the empty key or a key longer than the maximum is a no-op.
func (w *Writer) Delete(key []byte) error {
	if len(key) > maxKeyLen || len(key) == 0 {
		return nil
	}
	r, err := w.deleteKT(key, 1)
	if err != nil || r == 0 {
		return err
	}
	// Each component is located by a fresh search (components may span
	// leaves, and deleting frees the emptied leaf the cursor still points at).
	for i := 1; r == 1; {
		i++
		r, err = w.deleteKT(key, i)
		if err != nil {
			return err
		}
	}
	w.itemCount--
	w.modified = true
	return nil
}

// Get returns the current tag of key in the write view.
func (w *Writer) Get(key []byte) ([]byte, bool, error) {
	found, err := w.find(key, 1)
	if err != nil || !found {
		return nil, false, err
	}
	var raw []byte
	for {
		it := leafItemAt(w.stack[0].p, w.stack[0].c)
		raw = append(raw, it.chunk()...)
		if it.lastComponent() {
			break
		}
		if !w.nextItem() || !bytes.Equal(leafItemAt(w.stack[0].p, w.stack[0].c).key, key) {
			return nil, false, fmt.Errorf("glass: %s: tag continues past its key", w.name)
		}
	}
	if leafItemAt(w.stack[0].p, w.stack[0].c).compressed() {
		out, err := rawInflate(raw)
		return out, true, err
	}
	return raw, true, nil
}

// Root returns the root information reflecting the uncommitted state.
func (w *Writer) Root() RootInfo {
	w.syncRoot()
	return RootInfo{Root: w.root, Level: w.level, NumEntries: w.itemCount,
		Sequential: w.sequential, FakeRoot: w.fakedRoot, BlockSize: w.blockSize,
		CompressMin: w.compressMin, FreeList: w.freelist.Pack()}
}

// Modified reports whether the table changed since it was opened.
func (w *Writer) Modified() bool { return w.modified }

// writtenBlock is a block written by Commit, for changeset recording.
type writtenBlock struct {
	n    uint32
	data []byte
}

// Commit writes every modified block and returns the new root information
// together with the blocks written (GlassTable::commit).  The caller then
// records the root in the version file.
func (w *Writer) Commit(rev uint32) (RootInfo, []writtenBlock, error) {
	if !w.modified {
		// Nothing written: the fake root's block (if any) is not persisted
		// and the table stays empty, so just discard it.
		w.dirty = map[uint32][]byte{}
		return w.Root(), nil, nil
	}
	// The cursor path holds the latest in-memory blocks.
	for j := w.level; j >= 0; j-- {
		w.dirty[w.stack[j].n] = w.stack[j].p
	}
	w.syncRoot()
	w.freelist.Revision = rev
	w.flCommit(rev)
	w.newRev = rev + 1
	root := RootInfo{Root: w.root, Level: w.level, NumEntries: w.itemCount,
		Sequential: w.sequential, FakeRoot: w.fakedRoot, BlockSize: w.blockSize,
		CompressMin: w.compressMin, FreeList: w.freelist.Pack()}
	// Persist dirty blocks.
	maxN := uint32(0)
	for n := range w.dirty {
		if n > maxN {
			maxN = n
		}
	}
	var written []writtenBlock
	if w.f == nil && len(w.dirty) > 0 {
		f, err := os.OpenFile(fmt.Sprintf("%s/%s.glass", w.dir, w.name), os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return root, written, err
		}
		w.f = f
	}
	for n, b := range w.dirty {
		if _, err := w.f.WriteAt(b, int64(n)*int64(w.blockSize)); err != nil {
			return root, written, err
		}
		written = append(written, writtenBlock{n: n, data: b})
	}
	if w.f != nil {
		if st, err := w.f.Stat(); err == nil && w.f != nil {
			if size := int64(w.freelist.FirstUnusedBlock) * int64(w.blockSize); st.Size() < size {
				if err := w.f.Truncate(size); err != nil {
					return root, written, fmt.Errorf("truncate %s to %d: %w", w.name, size, err)
				}
			}
		}
	}
	// Glass never shrinks table files: freed blocks are reused through the
	// free list, and a reader of an older revision may still need them.
	_ = maxN
	w.modified = false
	// The written blocks are now the committed on-disk content: install them
	// in the bounded cache (replacing any stale cached copy of a reused block
	// number) and drop the dirty map.  Holding every block of every revision
	// would make the writer's footprint the whole table.
	for k, b := range w.dirty {
		if w.cache != nil {
			w.cache.put(k, b)
		}
		delete(w.dirty, k)
	}
	w.changedN, w.changedC = 0, dirStart
	w.seqCount = seqStartPoint
	// Re-position the write cursor on the committed root.  The root block is
	// already in memory (it was just written); do not allocate a new one.
	if err := w.loadRootPath(); err != nil {
		if w.f == nil {
			// Empty table: keep the fake root cursor.
			return root, written, nil
		}
		return root, written, err
	}
	return root, written, nil
}

// Close flushes nothing; it releases the file handle.
func (w *Writer) Close() error {
	w.releaseBlocks()
	if w.f == nil || w.noClose {
		return nil
	}
	return w.f.Close()
}

// newBlock is the writer's block buffer allocation (C_[j].init(block_size)):
// from the shared pool, remembered so Close can return it.
func (w *Writer) newBlock() []byte {
	b := poolTake(w.blockSize)
	w.pooled = append(w.pooled, b)
	return b.data
}

// dropBlock returns a block taken and not kept (a failed read).
func (w *Writer) dropBlock(buf []byte) {
	for i := len(w.pooled) - 1; i >= 0; i-- {
		if &w.pooled[i].data[0] == &buf[0] {
			poolRelease(w.pooled[i])
			w.pooled = append(w.pooled[:i], w.pooled[i+1:]...)
			return
		}
	}
}

// releaseBlocks returns every pooled block of the table (~GlassTable deletes
// blockcur, buffer and the cursor's C[]).
func (w *Writer) releaseBlocks() {
	for _, b := range w.pooled {
		poolRelease(b)
	}
	w.pooled = nil
}

// zlibCompress compresses tag with raw deflate; it reports false when the
// compressed form is not smaller (CompressionStream::compress returns null).
// flateWriters pools deflate encoders: a flate.Writer owns ~800 KB of hash
// chains, and tags are compressed one at a time (libxapian keeps one
// z_stream per stream and calls deflateReset).  Reset reuses the tables.  A
// plain free list (not sync.Pool) is used so the encoders survive garbage
// collections instead of being recreated under allocation pressure.
var flateWriters = struct {
	mu   sync.Mutex
	free []*flate.Writer
}{}

const flateWriterPoolMax = 2

func getFlateWriter() *flate.Writer {
	flateWriters.mu.Lock()
	if n := len(flateWriters.free); n > 0 {
		fw := flateWriters.free[n-1]
		flateWriters.free = flateWriters.free[:n-1]
		flateWriters.mu.Unlock()
		return fw
	}
	flateWriters.mu.Unlock()
	// BestSpeed: Go's pure-Go deflate at the default level costs ~40%
	// more for 3-5% larger output on posting chunks (measured), and the
	// level is not part of the stream format, so native readers are not
	// affected.
	fw, _ := flate.NewWriter(nil, flate.BestSpeed)
	return fw
}

func putFlateWriter(fw *flate.Writer) {
	flateWriters.mu.Lock()
	if len(flateWriters.free) < flateWriterPoolMax {
		flateWriters.free = append(flateWriters.free, fw)
	}
	flateWriters.mu.Unlock()
}

// flateBuf is a pooled output buffer for a compressed tag.
var flateBufs = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// zlibCompress deflates tag (raw stream, zlib windowBits -15, the format
// libxapian's CompressionStream produces) and reports whether the result
// is smaller than the input.  The returned slice is freshly allocated.
func zlibCompress(tag []byte) ([]byte, bool) {
	buf := flateBufs.Get().(*bytes.Buffer)
	fw := getFlateWriter()
	defer func() {
		buf.Reset()
		flateBufs.Put(buf)
		putFlateWriter(fw)
	}()
	buf.Grow(len(tag)/2 + 64)
	fw.Reset(buf)
	if _, err := fw.Write(tag); err != nil {
		return nil, false
	}
	if err := fw.Close(); err != nil {
		return nil, false
	}
	out := buf.Bytes()
	if len(out) >= len(tag) {
		return nil, false
	}
	return append([]byte(nil), out...), true
}

// nextKey advances the write cursor to the next key (skipping continuation
// components) and returns it, or nil past the end.
func (w *Writer) nextKey() ([]byte, error) {
	for {
		if !w.nextItem() {
			return nil, nil
		}
		it := leafItemAt(w.stack[0].p, w.stack[0].c)
		if len(it.key) == 0 && it.firstComponent() {
			continue
		}
		if it.firstComponent() {
			return it.key, nil
		}
		if !it.hasComponentField() {
			return it.key, nil
		}
	}
}

// ---------- write-view cursor operations ----------

// FindGE positions the write cursor on the last key <= the search key and
// reports whether it matched exactly, so callers can scan the uncommitted
// view.  A search key that precedes the selected leaf's first item (possible
// because branch keys are truncated) steps back to the previous leaf's last
// entry, like GlassCursor::find_entry.  When there is no such entry the
// cursor is left before the first item (Key returns nil, Next returns the
// first key).
func (w *Writer) FindGE(key []byte) (bool, error) {
	found, err := w.find(key, 1)
	if err != nil || found {
		return found, err
	}
	if len(w.stack) > 0 && w.stack[0].c < dirStart {
		if ok, serr := w.stepBackItem(); serr != nil {
			return false, serr
		} else if ok {
			return false, nil
		}
		// No predecessor: leave the cursor before the first item of the
		// first leaf so Next() starts at the beginning.
		w.stack[0].c = dirStart - 2
	}
	return false, nil
}

// Key returns the key at the cursor (nil when unpositioned or before the
// first entry).
func (w *Writer) Key() []byte {
	if len(w.stack) == 0 || w.stack[0].c < dirStart || w.stack[0].c >= dirEnd(w.stack[0].p) {
		return nil
	}
	return leafItemAt(w.stack[0].p, w.stack[0].c).key
}

// stepBackItem moves the write cursor to the previous item, crossing into the
// previous leaf when it is at the first entry of its leaf.  It reports false
// when there is no previous item.
func (w *Writer) stepBackItem() (bool, error) {
	if len(w.stack) == 0 {
		return false, nil
	}
	j := 0
	for {
		if w.stack[j].c > dirStart {
			w.stack[j].c -= 2
			break
		}
		j++
		if j >= len(w.stack) {
			return false, nil
		}
	}
	// Descend to the rightmost leaf under the new position at level j.
	for ; j > 0; j-- {
		parent := w.stack[j]
		child := branchItemAt(parent.p, parent.c).block
		cp, err := w.readBlock(child)
		if err != nil {
			return false, err
		}
		w.stack[j-1] = cursorLevel{n: child, p: cp, c: dirEnd(cp) - 2}
	}
	return true, nil
}

// Tag returns the full tag at the cursor (the cursor ends on the key's last
// component).
func (w *Writer) Tag() ([]byte, error) { return w.tagAtCursor() }

// Next moves to the next key and returns it (nil past the end).
func (w *Writer) Next() ([]byte, error) {
	// The cursor may be on the last component; step to the next item (which
	// can be in the next leaf) and skip continuation components of whatever
	// key follows.  The structural null-key entry that starts every non-fake
	// root's leftmost leaf carries no tag and is not a key: skip it too.
	for {
		if len(w.stack) == 0 || !w.nextItem() {
			return nil, nil
		}
		it := leafItemAt(w.stack[0].p, w.stack[0].c)
		if len(it.key) == 0 && it.firstComponent() {
			continue
		}
		if it.firstComponent() {
			return it.key, nil
		}
		if !it.hasComponentField() {
			return it.key, nil
		}
	}
}

// PrevKey moves to the previous key and returns it (nil at the start).
func (w *Writer) PrevKey() ([]byte, error) {
	cur := w.Key()
	if cur == nil {
		return nil, nil
	}
	// Search for a key just below cur.
	if _, err := w.find(cur, 1); err != nil {
		return nil, err
	}
	// Step back one item (to the previous key's last component), crossing
	// into the previous leaf when cur is the first entry of its leaf.
	ok, err := w.stepBackItem()
	if err != nil || !ok {
		return nil, err
	}
	// Walk back to the first component of that key.
	for !leafItemAt(w.stack[0].p, w.stack[0].c).firstComponent() && leafItemAt(w.stack[0].p, w.stack[0].c).hasComponentField() {
		ok, err = w.stepBackItem()
		if err != nil || !ok {
			return nil, err
		}
	}
	k := w.Key()
	if len(k) == 0 || bytes.Compare(k, cur) >= 0 {
		// Only the structural null key precedes cur.
		return nil, nil
	}
	return k, nil
}

// EntryCount is GlassTable::get_entry_count: the number of keys in the
// write view.
func (w *Writer) EntryCount() (uint32, error) { return w.itemCount, nil }
