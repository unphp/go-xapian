// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_table.cc, glass_cursor.cc, glass_btreebase.cc.
// B-tree reading: block layout, cursors, truncated keys
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
)

// ErrDatabaseModified is returned when a read-only handle needs a block that
// a newer revision has already reclaimed and rewritten: the equivalent of
// Xapian::DatabaseModifiedError.  Callers should reopen the database and
// retry the operation.
var ErrDatabaseModified = errors.New("glass: database modified")

// B-tree block layout (glass_table.h):
//
//	revision(4 BE) level(1) max_free(2 BE) total_free(2 BE) dir_end(2 BE) o1 o2 ... <gap> items...
//
// All multi-byte header/item fields are big-endian on disk (Xapian's
// wordaccess.h byte-swaps on little-endian hosts), matching libxapian.
//
// The directory holds 2-byte offsets to the items, ordered by key.  A leaf
// item is  I(2) K(1) key K  [X(2)] tag ; I holds the item size in its low 13
// bits and the flags compressed / last-component / first-component in its top
// three bits; X (the component counter) is present on every component but the
// first.  A branch item is  block(4 BE) K(1) key K X(2 BE).
const (
	dirStart        = 11
	iCompressedBit  = 0x80
	iLastBit        = 0x40
	iFirstBit       = 0x20
	itemSizeMask    = 0xffff &^ ((iCompressedBit | iLastBit | iFirstBit) << 8)
	maxKeyLen       = 255
	levelFreelist   = 254
	bytesPerBlockNo = 4
)

// Table is a read-only glass B-tree.
type Table struct {
	f *os.File
	// fdp is f for the pread path (zero when the table has no file).
	fdp        tableFD
	blockSize  int
	level      int
	root       uint32
	sequential bool
	fake       bool
	revision   uint32
	blockCache map[uint32][]byte
	// matchPls lists the posting lists opened since BeginMatch (nil when no
	// match is in progress); EndMatch releases them.
	matchPls []plRef
	// matchCursors lists every cursor created since BeginMatch; EndMatch
	// gives their block buffers back (~PostListTree deletes the whole tree,
	// including the lists the optimiser replaced on the way).
	matchCursors []cursorRef
	// getCursor is the cursor of get_exact_entry lookups (Get), guarded by
	// getMu.
	getMu     sync.Mutex
	getCursor *Cursor
	// branchBlocks are the root and branch blocks (level >= 1) read so far,
	// shared by every cursor through their ref counts (GlassTable's C[j]
	// that block_to_cursor clones); their number is a small fraction of
	// the file, so they are never evicted.
	branchBlocks map[uint32]*cblock
	name         string
	// noClose marks a table that shares the database file with the other
	// tables of a single-file database; Close must leave it open.
	noClose bool
	// checkRevision enables the stale-block check for read-only handles: a
	// block written by a revision newer than the snapshot means the writer
	// has reclaimed it (libxapian's throw_overwritten).
	checkRevision bool
	// reader, when set, supplies block reads (a Writer's cursor reads
	// through the writer's dirty blocks and bounded cache instead of the
	// read-only blockCache).
	reader func(n uint32) ([]byte, error)
}

// OpenTable opens <dir>/<name>.glass with the root information from the
// version file.  A table with a fake root is empty and needs no file.
func OpenTable(dir string, tableID int, root RootInfo, revision uint32) (*Table, error) {
	name := TableFiles[tableID]
	t := &Table{blockSize: root.BlockSize, level: root.Level, root: root.Root,
		sequential: root.Sequential, fake: root.FakeRoot, revision: revision,
		blockCache: map[uint32][]byte{}, branchBlocks: map[uint32]*cblock{}, name: name, checkRevision: true}
	if t.blockSize == 0 {
		t.blockSize = DefaultBlockSize
	}
	if t.fake {
		return t, nil
	}
	f, err := os.Open(fmt.Sprintf("%s/%s.glass", dir, name))
	if err != nil {
		return nil, err
	}
	t.f = f
	return t, nil
}

// Close releases the underlying file (unless it is shared by a single-file
// database, whose owner closes it).
// preadAt reads one block into buf at off through the file descriptor.
func (t *Table) preadAt(buf []byte, off int64) error {
	if t.fdp.f == nil {
		if t.f == nil {
			return fmt.Errorf("glass: %s: table has no file", t.name)
		}
		t.fdp = newTableFD(t.f)
	}
	return t.fdp.preadAt(buf, off)
}

func (t *Table) Close() error {
	if t.f != nil && !t.noClose {
		return t.f.Close()
	}
	return nil
}

// OpenTableFromFile opens one table of a single-file glass database: the
// tables all live in the same file and their block numbers are global to it,
// so block n is at n*blockSize.  Close on the returned table does not close
// f; the caller owns it.
func OpenTableFromFile(f *os.File, tableID int, root RootInfo, revision uint32) (*Table, error) {
	t := &Table{blockSize: root.BlockSize, level: root.Level, root: root.Root,
		sequential: root.Sequential, fake: root.FakeRoot, revision: revision,
		blockCache: map[uint32][]byte{}, branchBlocks: map[uint32]*cblock{}, name: TableFiles[tableID], f: f,
		noClose: true, checkRevision: true}
	if t.blockSize == 0 {
		t.blockSize = DefaultBlockSize
	}
	return t, nil
}

// Name returns the table's file name.
func (t *Table) Name() string { return t.name }

// Empty reports whether the table has no entries (fake root).
func (t *Table) Empty() bool { return t.fake }

// readBlock returns a copy of block n.
func (t *Table) readBlock(n uint32) ([]byte, error) {
	if t.reader != nil {
		return t.reader(n)
	}
	if b, ok := t.blockCache[n]; ok {
		return b, nil
	}
	buf := make([]byte, t.blockSize)
	if err := t.preadAt(buf, int64(n)*int64(t.blockSize)); err != nil {
		return nil, fmt.Errorf("glass: %s: read block %d: %w", t.name, n, err)
	}

	if int(buf[4]) == levelFreelist {
		return nil, fmt.Errorf("glass: %s: block %d is a freelist block", t.name, n)
	}
	if t.checkRevision && revisionOf(buf) > t.revision {
		return nil, fmt.Errorf("%w: %s block %d has revision %d, snapshot is revision %d",
			ErrDatabaseModified, t.name, n, revisionOf(buf), t.revision)
	}
	if len(t.blockCache) < blockCacheBlocks {
		t.blockCache[n] = buf
	}
	return buf, nil
}

// blockCacheBlocks bounds a table's shared block cache: the root, the
// branch blocks and the most recently seen leaves; cursors keep the leaf
// of their own path in addition, as Glass::Cursor does.
const blockCacheBlocks = 128

// readBlockInto is GlassTable::read_block for a cursor's own leaf buffer:
// the block is read from the file into buf (Glass::Cursor::init allocates a
// cursor's block buffers once and block_to_cursor reads into them; nothing
// is allocated per block read).  The file is in the OS page cache after the
// first read, as it is for libxapian.
func (t *Table) readBlockInto(n uint32, buf []byte) error {
	defer InstrTime(0)()
	if t.reader != nil {
		b, err := t.reader(n)
		if err != nil {
			return err
		}
		copy(buf, b)
		return nil
	}
	if b, ok := t.blockCache[n]; ok {
		// A block another cursor read recently: a copy beats a pread.
		copy(buf, b)
		return nil
	}
	if InstrOn {
		instrBlock(t.name, n)
	}
	if err := t.preadAt(buf, int64(n)*int64(t.blockSize)); err != nil {
		return fmt.Errorf("glass: %s: read block %d: %w", t.name, n, err)
	}
	// A block that was a live block of this snapshot may have been freed by
	// a newer revision (it is a freelist block now): that is a stale
	// snapshot, DatabaseModifiedError, not corruption.  libxapian checks the
	// revision before it looks at anything in the block (block_to_cursor:
	// "if (REVISION(p) > revision_number) throw_overwritten()").
	if t.checkRevision && revisionOf(buf) > t.revision {
		return fmt.Errorf("%w: %s block %d has revision %d, snapshot is revision %d",
			ErrDatabaseModified, t.name, n, revisionOf(buf), t.revision)
	}
	if int(buf[4]) == levelFreelist {
		return fmt.Errorf("glass: %s: block %d is a freelist block", t.name, n)
	}
	return nil
}

// readAnyBlock is readBlock without the freelist check, for the free list
// itself.
func (t *Table) readAnyBlock(n uint32) ([]byte, error) {
	if b, ok := t.blockCache[n]; ok {
		return b, nil
	}
	buf := make([]byte, t.blockSize)
	if err := t.preadAt(buf, int64(n)*int64(t.blockSize)); err != nil {
		return nil, fmt.Errorf("glass: %s: read block %d: %w", t.name, n, err)
	}
	if len(t.blockCache) < 64 {
		t.blockCache[n] = buf
	}
	return buf, nil
}

func revisionOf(b []byte) uint32   { return binary.BigEndian.Uint32(b) }
func levelOf(b []byte) int         { return int(b[4]) }
func dirEnd(b []byte) int          { return int(binary.BigEndian.Uint16(b[9:])) }
func dirEntry(b []byte, c int) int { return int(binary.BigEndian.Uint16(b[c:])) }

// leafItem describes one leaf item.
type leafItem struct {
	p    []byte // block
	off  int    // item offset within the block
	size int
	key  []byte
	comp int
}

func leafItemAt(p []byte, c int) leafItem {
	off := dirEntry(p, c)
	i := int(binary.BigEndian.Uint16(p[off:]))
	size := (i & itemSizeMask) + 3
	klen := int(p[off+2])
	comp := 1
	keyStart := off + 3
	// A continuation component carries its counter right after the key; the
	// null-key entry of a non-fake root has no flags and no such field.
	if (i>>8)&iFirstBit == 0 && size >= klen+3+2 && keyStart+klen+2 <= len(p) {
		comp = int(binary.BigEndian.Uint16(p[keyStart+klen:]))
	}
	return leafItem{p: p, off: off, size: size, key: p[keyStart : keyStart+klen], comp: comp}
}

// hasComponentField reports whether the item carries the 2-byte component
// counter, i.e. it is a continuation component with tag space reserved for
// it.  The null-key entry glass keeps in every root carries no flags at all.
func (it leafItem) hasComponentField() bool {
	return it.p[it.off]&iFirstBit == 0 && it.size > len(it.key)+3
}

func (it leafItem) firstComponent() bool { return it.p[it.off]&iFirstBit != 0 }
func (it leafItem) lastComponent() bool  { return it.p[it.off]&iLastBit != 0 }
func (it leafItem) compressed() bool     { return it.p[it.off]&iCompressedBit != 0 }

// chunk returns the tag bytes held by this component.
func (it leafItem) chunk() []byte {
	cd := len(it.key) + 3
	if !it.firstComponent() {
		cd += 2
	}
	return it.p[it.off+cd : it.off+it.size]
}

// branchItem describes one branch (internal node) item.
type branchItem struct {
	block uint32
	key   []byte
	comp  int
}

func branchItemAt(p []byte, c int) branchItem {
	off := dirEntry(p, c)
	klen := int(p[off+bytesPerBlockNo])
	keyStart := off + bytesPerBlockNo + 1
	return branchItem{
		block: binary.BigEndian.Uint32(p[off:]),
		key:   p[keyStart : keyStart+klen],
		comp:  int(binary.BigEndian.Uint16(p[keyStart+klen:])),
	}
}

// compareKeys orders (key, component) pairs as glass does.
func compareKeys(a []byte, aComp int, b []byte, bComp int) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if d := bytes.Compare(a[:n], b[:n]); d != 0 {
		return d
	}
	if d := len(a) - len(b); d != 0 {
		return d
	}
	return aComp - bComp
}

func (it leafItem) compare(key []byte, comp int) int { return compareKeys(it.key, it.comp, key, comp) }
func (it branchItem) compare(key []byte, comp int) int {
	return compareKeys(it.key, it.comp, key, comp)
}

// Cursor positions within a table.  It is not safe for concurrent use.
// plRef is a posting list registered with a match together with its
// generation (see cursorRef).
type plRef struct {
	pl  *PostList
	gen uint32
}

// cursorRef is a cursor registered with a match together with its
// generation: the generation changes when the cursor is recycled, after
// which the object may belong to somebody else.
type cursorRef struct {
	c   *Cursor
	gen uint32
}

type Cursor struct {
	gen   uint32
	t     *Table
	stack []cursorLevel
	// path is findGE's scratch for the descent (reused, never reallocated
	// once grown); the entries are copied into stack at the end.
	path []cursorLevel
	// bufs are the cursor's own leaf buffer (Glass::Cursor::data with its
	// ref count): a leaf the cursor moves to is read into it, so no block
	// read allocates; clone() shares it, and a cursor that moves a shared
	// buffer gets a fresh one (Cursor::init: "if (data && refs() > 1) {
	// --refs(); data = nullptr; }").  Slices into it (Key) stay valid until
	// the cursor next changes leaf, as with libxapian's get_key.
	bufs []*cblock
	// valid reports whether the cursor is positioned on an item.
	valid bool
	// beforeFirst is set by Rewind: the next Next() call moves onto the first
	// entry (an unpositioned cursor never becomes valid through Next()).
	beforeFirst bool
}

type cursorLevel struct {
	n uint32
	p []byte
	c int
}

// blockPool is malloc's free list for cursor block buffers: a bounded
// list of 8 KiB-equivalent blocks that the garbage collector never clears
// (a sync.Pool is emptied at every collection, which this workload's
// allocation rate made into a pool miss per new leaf).  Take and put are
// non-blocking; a full or empty pool simply allocates or drops.
var blockPool = make(chan *cblock, 512)

// cblock is Glass::Cursor's ref-counted block buffer.
type cblock struct {
	data []byte
	refs int
	// n is the block number; shared marks a branch block kept in the
	// table's branchBlocks (block_to_cursor's clone(C[j])).
	n      uint32
	shared bool
}

// Cursor returns a new unpositioned cursor.
func (t *Table) Cursor() *Cursor {
	c := newCursor(t)
	if t.matchCursors != nil {
		t.matchCursors = append(t.matchCursors, cursorRef{c: c, gen: c.gen})
	}
	return c
}

// cursorPool is malloc's free list for cursors: a cursor whose owner is done
// with it keeps its path, block-list and scratch capacities for the next one
// (new GlassCursor allocates C[] each time; malloc hands back the same
// memory).  Only a cursor no list references any more is recycled.
var cursorPool = make(chan *Cursor, 1024)

// poolTake takes a block buffer of the given size from the free list
// (allocating when it is empty) and poolRelease hands one back.
func poolTake(size int) *cblock {
	select {
	case b := <-blockPool:
		if cap(b.data) >= size {
			b.data = b.data[:size]
			b.refs = 1
			b.n, b.shared = 0, false
			return b
		}
		// Too small: drop it and take the next (or allocate).
		return poolTake(size)
	default:
		if InstrOn {
			InstrCount[InstrPoolMiss]++
		}
		return &cblock{data: make([]byte, size), refs: 1}
	}
}

func poolRelease(b *cblock) {
	if InstrOn {
		InstrCount[InstrPoolGet]++
	}
	select {
	case blockPool <- b:
	default:
	}
}

func newCursor(t *Table) *Cursor {
	select {
	case c := <-cursorPool:
		c.t = t
		c.stack = c.stack[:0]
		c.path = c.path[:0]
		c.bufs = c.bufs[:0]
		c.valid = false
		c.beforeFirst = false
		return c
	default:
		return &Cursor{t: t}
	}
}

func cursorRecycle(c *Cursor) {
	// gen is read by another match's EndMatch when this cursor was still
	// registered there: the read and this increment must be atomic.
	atomic.AddUint32(&c.gen, 1)
	c.t = nil
	c.stack = c.stack[:0]
	c.path = c.path[:0]
	c.bufs = c.bufs[:0]
	select {
	case cursorPool <- c:
	default:
	}
}

// blockFor is GlassTable::block_to_cursor's read side: the block the cursor
// already holds at path index k is reused when it is the one wanted.
func (c *Cursor) blockFor(k int, n uint32) ([]byte, error) {

	if k < len(c.stack) && c.stack[k].n == n && c.stack[k].p != nil {
		if levelOf(c.stack[k].p) != k {
			return nil, fmt.Errorf("%w: %s: block %d has level %d, want %d", ErrCorrupt, c.t.name, n, levelOf(c.stack[k].p), k)
		}
		return c.stack[k].p, nil
	}
	defer InstrTime(13)()
	// Release the buffer this level held (a shared branch block drops its
	// reference, a leaf goes back to the pool) unless a clone still shares
	// it, in which case the reference count keeps it alive.
	if c.t.reader != nil {
		// A table being written (the writer serves modified blocks): its
		// blocks change under the cursors, so nothing is shared (native
		// cursors rebuild on cursor_version changes).
		b := c.t.newCblock()
		b.n = n
		if err := c.t.readBlockInto(n, b.data); err != nil {
			poolPut(b)
			return nil, err
		}
		if levelOf(b.data) != k {
			err := fmt.Errorf("%w: %s: block %d has level %d, want %d", ErrCorrupt, c.t.name, n, levelOf(b.data), k)
			poolPut(b)
			return nil, err
		}
		c.setLevel(k, b)
		return b.data, nil
	}
	var b *cblock
	if k > 0 && c.t.branchBlocks == nil {
		c.t.branchBlocks = map[uint32]*cblock{}
	}
	if k > 0 {
		// block_to_cursor: the table's branch blocks are shared by
		// reference (clone(C[j])); a new one is read once for everybody.
		if sb, ok := c.t.branchBlocks[n]; ok {
			b = sb
			b.refs++
		}
	}
	if b == nil {
		b = c.t.newCblock()
		b.n = n
		if k > 0 {
			b.shared = true
		}
		if err := c.t.readBlockInto(n, b.data); err != nil {
			// A failed read (a block of a newer revision: DatabaseModifiedError)
			// must not leave the buffer in the table's shared branch cache:
			// the cache lookup does not repeat the revision check, so a later
			// lookup would accept the newer block as part of this snapshot.
			b.shared = false
			poolPut(b)
			return nil, err
		}
		if k > 0 {
			c.t.branchBlocks[n] = b
		}
	}
	// GlassTable::block_to_cursor: "if (j != GET_LEVEL(p)) throw
	// DatabaseCorruptError".  A block of the wrong level (a stale snapshot
	// torn by a writer reusing the block, or a corrupt file) must not be
	// parsed as a branch or leaf.
	if levelOf(b.data) != k {
		return nil, fmt.Errorf("%w: %s: block %d has level %d, want %d", ErrCorrupt, c.t.name, n, levelOf(b.data), k)
	}
	c.setLevel(k, b)
	return b.data, nil
}

// setLevel installs b as the cursor's block at path index k.
func (c *Cursor) setLevel(k int, b *cblock) {
	for len(c.bufs) <= k {
		c.bufs = append(c.bufs, nil)
	}
	c.deref(k)
	c.bufs[k] = b
}

// deref drops the cursor's reference to its block at level k.
func (c *Cursor) deref(k int) {
	if k >= len(c.bufs) || c.bufs[k] == nil {
		return
	}
	old := c.bufs[k]
	old.refs--
	c.bufs[k] = nil
	if old.refs == 0 && !old.shared {
		poolPut(old)
	}
}

// Clone is GlassCursor::clone(): a new cursor on the same key whose path
// shares this cursor's block buffers (so a find that stays in the same
// branch blocks, as open_nearby_postlist's does, reads nothing).
func (c *Cursor) Clone() *Cursor {
	d := newCursor(c.t)
	d.stack = append(d.stack, c.stack...)
	d.bufs = append(d.bufs, c.bufs...)
	d.valid = c.valid
	for _, b := range d.bufs {
		if b != nil {
			b.refs++
		}
	}
	if c.t.matchCursors != nil {
		c.t.matchCursors = append(c.t.matchCursors, cursorRef{c: d, gen: d.gen})
	}
	return d
}

// newCblock takes a leaf buffer from the pool (Cursor::init's "new
// char[block_size + 8]", served from malloc's free lists in libxapian).
func (t *Table) newCblock() *cblock {
	return poolTake(t.blockSize)
}

// poolPut returns an unreferenced buffer to the free list.
func poolPut(b *cblock) {
	poolRelease(b)
}

// release returns the cursor's leaf buffer to the pool once no cursor
// shares it (~Cursor's delete[] data).
func (c *Cursor) release() {
	for k := range c.bufs {
		c.deref(k)
	}
	c.bufs = nil
	// The path pointed into those buffers: a cursor that is used again
	// re-reads its blocks (block_to_cursor with every C[j].n unset).
	c.stack = nil
	c.valid = false
}

// BeginMatch marks the start of a match: every posting list opened on the
// table until EndMatch belongs to the match's PostList tree.
func (t *Table) BeginMatch() {
	t.matchPls = []plRef{}
	t.matchCursors = []cursorRef{}
}

// EndMatch is ~PostListTree: releases every posting list opened since
// BeginMatch, returning their leaf buffers to the pool at once (the C++
// destructors run here; Go's would wait for the next collection).
func (t *Table) EndMatch() {
	// Registrations made before an object was recycled to its pool are
	// stale: the object may already be another match's (another
	// goroutine's) live list or cursor, so only the current generation is
	// released.
	for _, ref := range t.matchPls {
		if atomic.LoadUint32(&ref.pl.gen) == ref.gen {
			ref.pl.Release()
		}
	}
	// release() is idempotent (bufs becomes nil), so the cursors behind the
	// released lists are skipped at once here.
	for _, ref := range t.matchCursors {
		if atomic.LoadUint32(&ref.c.gen) == ref.gen {
			ref.c.release()
		}
	}
	t.matchPls = nil
	t.matchCursors = nil
}

// Rewind positions before the first entry; use Next to visit entries in key order.
func (c *Cursor) Rewind() error {
	if c.t.fake {
		c.valid = false
		c.beforeFirst = false
		return nil
	}
	p, err := c.t.readBlock(c.t.root)
	if err != nil {
		return err
	}
	if levelOf(p) != c.t.level {
		return fmt.Errorf("glass: %s: root block %d has level %d, want %d", c.t.name, c.t.root, levelOf(p), c.t.level)
	}
	// Cursor layout follows libxapian's C[0..level]: stack[0] is the leaf and
	// stack[level] the root.  Walk down from the root to the leftmost leaf.
	path := []cursorLevel{{n: c.t.root, p: p, c: dirStart}}
	for j := c.t.level; j > 0; j-- {
		top := &path[len(path)-1]
		child := branchItemAt(top.p, top.c).block
		cp, err := c.blockFor(j-1, child)
		if err != nil {
			return err
		}
		if levelOf(cp) != j-1 {
			return fmt.Errorf("glass: %s: block %d has level %d, want %d", c.t.name, child, levelOf(cp), j-1)
		}
		if j-1 == 0 {
			// Leaf: position before its first item.
			path = append(path, cursorLevel{n: child, p: cp, c: dirStart - 2})
		} else {
			path = append(path, cursorLevel{n: child, p: cp, c: dirStart})
		}
	}
	if c.t.level == 0 {
		path[0].c = dirStart - 2
	}
	// Reverse so that index 0 is the leaf.
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	c.stack = append(c.stack[:0], path...)
	c.valid = false
	c.beforeFirst = true
	return nil
}

// findGE positions the cursor on the first item with (key, component 1) >=
// (key, 1), or after the end.  It reports whether an exact key match exists.
func (c *Cursor) findGE(key []byte) (bool, error) {
	defer InstrTime(3)()
	c.beforeFirst = false
	if c.t.fake {
		c.valid = false
		return false, nil
	}
	truncated := len(key) > maxKeyLen
	if truncated {
		// Position on the truncated form but never report an exact match
		// (GlassCursor::find_entry forces found = false for oversized keys).
		key = key[:maxKeyLen]
	}
	// GlassTable::find descends from the root through the cursor's own
	// path blocks: block_to_cursor() only reads a block when the cursor is
	// not already on it ("if (n == C_[j].get_n()) return;"), so the root and
	// the upper branch blocks are read once per cursor and only a change of
	// leaf costs a read.  stack[level-j] mirrors the native C[j].
	// The cursor's previous path is the search hint of each level (C[j].c),
	// valid only while the level's block is the same (Cursor::init resets c).
	prev := c.stack
	L := c.t.level
	path := c.path[:0]
	p, err := c.blockFor(L, c.t.root)
	if err != nil {
		return false, err
	}
	path = append(path, cursorLevel{n: c.t.root, p: p})
	for j := L; j > 0; j-- {
		top := &path[len(path)-1]
		top.c = findInBranch(top.p, key, searchHint(prev, j, top.n))
		child := branchItemAt(top.p, top.c).block
		// stack[j-1] is the native C[j-1] (stack[0] the leaf).
		cp, err := c.blockFor(j-1, child)
		if err != nil {
			return false, err
		}
		if levelOf(cp) != j-1 {
			return false, fmt.Errorf("glass: %s: block %d has level %d, want %d", c.t.name, child, levelOf(cp), j-1)
		}
		path = append(path, cursorLevel{n: child, p: cp})
	}
	c.path = path
	leaf := &path[len(path)-1]
	instrLeaf := InstrTime(InstrFindInLeaf)
	idx, exact := findInLeaf(leaf.p, key, searchHint(prev, 0, leaf.n))
	instrLeaf()
	leaf.c = idx
	if truncated {
		exact = false
	}
	// Reverse: path[0] is the leaf.
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	c.stack = append(c.stack[:0], path...)
	c.valid = true
	if !exact && idx < dirStart {
		// The search key precedes every item in the leaf the (possibly
		// truncated) branch key led us to: the last key <= the search key
		// is the last item of the previous leaf.  GlassCursor::find_entry
		// steps back with prev() exactly here.
		c.stack[0].c = dirStart
		if err := c.Prev(); err != nil {
			return false, err
		}
		if !c.valid {
			return false, nil
		}
	}
	return exact, nil
}

// findInLeaf returns the directory offset of the last leaf item <= (key,
// component 1), and whether that item is an exact match.  Like libxapian's
// find_in_leaf it returns dirStart-2 when the key precedes every item in the
// block: a truncated branch separator can route the search to a leaf whose
// first key is larger than the search key, and the real predecessor then// searchHint is the cursor's previous position at path index k when the
// block there is still n (else -1): the lower bound of the search in a
// cursor reading forward.
func searchHint(prev []cursorLevel, k int, n uint32) int {
	if k < len(prev) && prev[k].n == n {
		return prev[k].c
	}
	return -1
}

// findInLeaf is GlassTable::find_in_leaf(p, item, c, exact): the directory
// entry of the last key <= key; exact reports key itself.  c is the cursor's
// previous position (-1 for none): a cursor reading forward looks for a key
// at or after the one it sits on, so the previous position and the next are
// compared first and bound the search.
func findInLeaf(p []byte, key []byte, c int) (pos int, exact bool) {
	end := dirEnd(p)
	lo, hi := dirStart-2, end // directory entries are at dirStart + 2k
	if c >= 0 {
		if c < end && lo < c {
			r := leafItemAt(p, c).compare(key, 1)
			if r == 0 {
				return c, true
			}
			if r < 0 {
				lo = c
			}
		}
		c += 2
		if c < end && lo < c {
			if leafItemAt(p, c).compare(key, 1) > 0 {
				hi = c
			}
		}
	}
	for hi-lo > 2 {
		mid := lo + ((hi-lo)/4)*2
		if mid < dirStart {
			mid = dirStart
		}
		r := leafItemAt(p, mid).compare(key, 1)
		if r < 0 {
			lo = mid
		} else if r > 0 {
			hi = mid
		} else {
			return mid, true
		}
	}
	// The final two candidates are lo (possibly dirStart-2) and hi (which
	// may be the directory end).
	if hi < end && leafItemAt(p, hi).compare(key, 1) == 0 {
		return hi, true
	}
	if lo >= dirStart && leafItemAt(p, lo).compare(key, 1) == 0 {
		exact = true
	}
	return lo, exact
}

// findInBranch is GlassTable::find_in_branch(p, item, c): the entry pointing
// at the branch containing key; c is the cursor's previous position (-1 for
// none), used as a lower bound as in find_in_leaf.
func findInBranch(p []byte, key []byte, c int) int {
	end := dirEnd(p)
	lo, hi := dirStart, end
	if c >= 0 {
		if c < end && lo < c {
			if branchItemAt(p, c).compare(key, 1) <= 0 {
				lo = c
			}
		}
		c += 2
		if c < end && lo < c {
			if branchItemAt(p, c).compare(key, 1) > 0 {
				hi = c
			}
		}
	}
	for hi-lo > 2 {
		mid := lo + ((hi-lo)/4)*2
		if branchItemAt(p, mid).compare(key, 1) <= 0 {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// FindGE positions the cursor on the first item with key >= key and reports
// whether an exact match exists.  When false the cursor is on the next
// greater entry (or invalid past the end).
func (c *Cursor) FindGE(key []byte) (bool, error) { return c.findGE(key) }

// Valid reports whether the cursor is positioned on an entry.
func (c *Cursor) Valid() bool { return c.valid }

// Key returns the key of the current item.
func (c *Cursor) Key() []byte {
	if !c.valid {
		return nil
	}
	// GlassCursor::get_key copies into current_key: the item lives in the
	// cursor's leaf buffer, which the cursor's next move (or read_tag's
	// step back to a first component) may overwrite.
	return append([]byte(nil), leafItemAt(c.stack[0].p, c.stack[0].c).key...)
}

// Next advances to the next key (skipping tag continuation components).
func (c *Cursor) Next() error {
	defer InstrTime(2)()
	if !c.valid && !c.beforeFirst {
		return nil
	}
	c.beforeFirst = false
	c.valid = true
	for {
		if err := c.nextItem(); err != nil {
			return err
		}
		if !c.valid {
			return nil
		}
		it := leafItemAt(c.stack[0].p, c.stack[0].c)
		// Stop on the first component of a key, or on the null-key entry
		// that starts every non-fake root (it carries no flags at all).
		if it.firstComponent() || !it.hasComponentField() {
			return nil
		}
	}
}

// nextItem advances by one item, possibly a continuation component.
func (c *Cursor) nextItem() error {
	j := 0
	for {
		top := &c.stack[j]
		c2 := top.c + 2
		if c2 < dirEnd(top.p) {
			top.c = c2
			break
		}
		// Move to the next entry in the parent, then descend to its first child.
		j++
		if j >= len(c.stack) {
			c.valid = false
			return nil
		}
	}
	// Descend to the leftmost leaf under the new position at level j.
	for ; j > 0; j-- {
		parent := c.stack[j]
		child := branchItemAt(parent.p, parent.c).block
		cp, err := c.blockFor(j-1, child)
		if err != nil {
			return err
		}
		c.stack[j-1] = cursorLevel{n: child, p: cp, c: dirStart}
	}
	c.valid = true
	return nil
}

// Prev steps back to the previous item (which may be a continuation
// component of the previous key; use PrevKey to move between keys).
func (c *Cursor) Prev() error {
	if !c.valid {
		return nil
	}
	j := 0
	for {
		top := &c.stack[j]
		if top.c > dirStart {
			top.c -= 2
			break
		}
		j++
		if j >= len(c.stack) {
			c.valid = false
			return nil
		}
	}
	// Descend to the rightmost leaf under the new position at level j.
	for ; j > 0; j-- {
		parent := c.stack[j]
		child := branchItemAt(parent.p, parent.c).block
		cp, err := c.blockFor(j-1, child)
		if err != nil {
			return err
		}
		c.stack[j-1] = cursorLevel{n: child, p: cp, c: dirEnd(cp) - 2}
	}
	c.valid = true
	return nil
}

// PrevKey moves to the last component of the previous key.
func (c *Cursor) PrevKey() error {
	if !c.valid {
		return nil
	}
	for {
		if err := c.Prev(); err != nil {
			return err
		}
		if !c.valid {
			return nil
		}
		if leafItemAt(c.stack[0].p, c.stack[0].c).lastComponent() {
			// Walk back to the first component of that key.
			for !leafItemAt(c.stack[0].p, c.stack[0].c).firstComponent() {
				if err := c.Prev(); err != nil {
					return err
				}
			}
			return nil
		}
	}
}

// Tag returns the full tag of the current key.  The cursor must be on the
// key's first component; afterwards it is left on the last component.
func (c *Cursor) Tag() ([]byte, error) { return c.TagAppend(nil) }

// TagAppend is GlassCursor::read_tag with current_tag's storage reused: the
// tag of the current key is appended to buf (a posting list keeps one
// buffer per list instead of allocating per chunk).
func (c *Cursor) TagAppend(buf []byte) ([]byte, error) {
	defer InstrTime(4)()
	if !c.valid {
		return nil, nil
	}
	it := leafItemAt(c.stack[0].p, c.stack[0].c)
	if !it.firstComponent() {
		if !it.hasComponentField() {
			// The null-key entry: an item with no flags and no tag.
			return nil, nil
		}
		// The cursor is on a continuation component (which is where FindGE
		// lands when the key is not found exactly).  GlassCursor::read_tag
		// steps back to the first component with prev().
		for !it.firstComponent() {
			if err := c.Prev(); err != nil {
				return nil, err
			}
			if !c.valid {
				return nil, fmt.Errorf("glass: %s: Tag() continuation component without a first component", c.t.name)
			}
			it = leafItemAt(c.stack[0].p, c.stack[0].c)
		}
		it = leafItemAt(c.stack[0].p, c.stack[0].c)
	}
	if it.lastComponent() && !it.compressed() {
		return append(buf, it.chunk()...), nil
	}
	raw := append(buf, it.chunk()...)
	for !it.lastComponent() {
		if err := c.nextItem(); err != nil {
			return nil, err
		}
		if !c.valid {
			return nil, fmt.Errorf("glass: %s: unexpected end of table inside a tag", c.t.name)
		}
		it = leafItemAt(c.stack[0].p, c.stack[0].c)
		raw = append(raw, it.chunk()...)
	}
	if !it.compressed() {
		return raw, nil
	}
	return rawInflate(raw)
}

// Get returns the tag for an exact key, or nil when absent.
func (c *Cursor) Get(key []byte) ([]byte, bool, error) {
	found, err := c.findGE(key)
	if err != nil || !found {
		return nil, false, err
	}
	tag, err := c.Tag()
	return tag, true, err
}

// FindEntryGE positions the cursor on the first entry with key >= key and
// reports whether the key itself exists (GlassCursor::find_entry_ge).  FindGE
// is find_entry, which stops on the last entry <= key; this is the variant
// used to start a forward scan at a key.
func (c *Cursor) FindEntryGE(key []byte) (bool, error) {
	exact, err := c.FindGE(key)
	if err != nil || exact {
		return exact, err
	}
	if !c.Valid() {
		// The key precedes every entry: start from the beginning.
		if err := c.Rewind(); err != nil {
			return false, err
		}
	}
	// Step past the last entry <= key (or onto the first entry).
	if err := c.Next(); err != nil {
		return false, err
	}
	// Skip the null-key entry that starts the root.
	if c.Valid() && len(c.Key()) == 0 {
		if err := c.Next(); err != nil {
			return false, err
		}
	}
	return false, nil
}

// ToEnd positions the cursor after the last entry (GlassCursor::to_end), so
// that a following AssignData of an externally supplied tag is not disturbed
// by a key read.
func (c *Cursor) ToEnd() {
	c.valid = false
	c.beforeFirst = false
}

// Get is a convenience for a one-off exact lookup.
func (t *Table) Get(key []byte) ([]byte, bool, error) {
	// GlassTable::get_exact_entry uses a cursor of its own; keep one per
	// table instead of taking a block buffer from the pool for every lookup
	// (the lookups of a query are serialized by the storage's read lock).
	t.getMu.Lock()
	defer t.getMu.Unlock()
	if t.getCursor == nil {
		t.getCursor = t.Cursor()
	}
	return t.getCursor.Get(key)
}

// rawInflate decompresses a raw deflate stream (zlib windowBits = -15).
func rawInflate(data []byte) ([]byte, error) {
	fr := flate.NewReader(bytes.NewReader(data))
	defer fr.Close()
	out, err := io.ReadAll(fr)
	if err != nil {
		return nil, fmt.Errorf("glass: %s: corrupt compressed tag: %w", "table", err)
	}
	return out, nil
}
