// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_table.cc, glass_cursor.cc, glass_btreebase.cc.
// B-tree reading: block layout, cursors, truncated keys
// 移植自 xapian-core 2.2.1：backends/glass/glass_table.cc、glass_cursor.cc、glass_btreebase.cc。
// B 树读取：块布局、游标、截断的键。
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
// 当只读句柄需要某个块，而更新的修订号已经回收并重写它时，返回
// ErrDatabaseModified：相当于 Xapian::DatabaseModifiedError。调用方应
// 重新打开数据库并重试操作。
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
// B 树块布局（glass_table.h）：
//
//	revision(4 BE) level(1) max_free(2 BE) total_free(2 BE) dir_end(2 BE) o1 o2 ... <gap> items...
//
// 磁盘上所有多字节的头部/条目字段均为大端序（Xapian 的 wordaccess.h 在
// 小端主机上会做字节交换），与 libxapian 一致。
//
// 目录保存指向各条目的 2 字节偏移，按 key 排序。叶子条目为
// I(2) K(1) key K [X(2)] tag；I 的低 13 位保存条目大小，高三位是
// compressed / last-component / first-component 标志；除第一个分量外，
// 每个分量都带有 X（分量计数）。分支条目为 block(4 BE) K(1) key K X(2 BE)。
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
// Table 是只读的 glass B 树。
type Table struct {
	f *os.File
	// fdp is f for the pread path (zero when the table has no file).
	// fdp 是 pread 路径所用的 f（表没有文件时为零值）。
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
	// matchPls 列出从 BeginMatch 以来打开的倒排表（没有正在进行的匹配时为 nil）；
	// EndMatch 释放它们。
	matchPls []plRef
	// matchCursors lists every cursor created since BeginMatch; EndMatch
	// gives their block buffers back (~PostListTree deletes the whole tree,
	// including the lists the optimiser replaced on the way).
	// matchCursors 列出从 BeginMatch 以来创建的每个游标；EndMatch 归还它们的
	// 块缓冲（~PostListTree 会删除整棵树，包括优化器在途中替换掉的列表）。
	matchCursors []cursorRef
	// getCursor is the cursor of get_exact_entry lookups (Get), guarded by
	// getMu.
	// getCursor 是 get_exact_entry 查找（Get）所用的游标，由 getMu 保护。
	getMu     sync.Mutex
	getCursor *Cursor
	// branchBlocks are the root and branch blocks (level >= 1) read so far,
	// shared by every cursor through their ref counts (GlassTable's C[j]
	// that block_to_cursor clones); their number is a small fraction of
	// the file, so they are never evicted.
	// branchBlocks 是迄今读到的根块和分支块（level >= 1），通过引用计数被
	// 每个游标共享（即 block_to_cursor 所克隆的 GlassTable 的 C[j]）；
	// 它们的数量只占文件的一小部分，因此从不被淘汰。
	branchBlocks map[uint32]*cblock
	name         string
	// noClose marks a table that shares the database file with the other
	// tables of a single-file database; Close must leave it open.
	// noClose 标记该表与单文件数据库的其他表共享数据库文件；Close 必须让它
	// 保持打开。
	noClose bool
	// checkRevision enables the stale-block check for read-only handles: a
	// block written by a revision newer than the snapshot means the writer
	// has reclaimed it (libxapian's throw_overwritten).
	// checkRevision 为只读句柄启用陈旧块检查：修订号比快照新的块表示写者
	// 已回收该块（libxapian 的 throw_overwritten）。
	checkRevision bool
	// reader, when set, supplies block reads (a Writer's cursor reads
	// through the writer's dirty blocks and bounded cache instead of the
	// read-only blockCache).
	// reader 非 nil 时提供块读取（Writer 的游标通过写者的脏块和有界缓存读取，
	// 而不是只读的 blockCache）。
	reader func(n uint32) ([]byte, error)
}

// OpenTable opens <dir>/<name>.glass with the root information from the
// version file.  A table with a fake root is empty and needs no file.
// OpenTable 打开 <dir>/<name>.glass，根信息取自版本文件。使用假根的表
// 为空，不需要文件。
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
// Close 释放底层文件（除非它被单文件数据库共享，由所有者关闭）。
// preadAt reads one block into buf at off through the file descriptor.
// preadAt 通过文件描述符在偏移 off 处把一个块读入 buf。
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
// OpenTableFromFile 打开单文件 glass 数据库中的一张表：所有表都位于同一个
// 文件，其块号对该文件全局编号，所以块 n 位于 n*blockSize。返回表的 Close
// 不会关闭 f；f 由调用方持有。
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
// Name 返回表的文件名。
func (t *Table) Name() string { return t.name }

// Empty reports whether the table has no entries (fake root).
// Empty 报告表是否没有条目（假根）。
func (t *Table) Empty() bool { return t.fake }

// readBlock returns a copy of block n.
// readBlock 返回块 n 的副本。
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
// blockCacheBlocks 限定表的共享块缓存：根块、分支块以及最近见到的叶子块；
// 游标还另外保留各自路径上的叶子块，与 Glass::Cursor 一样。
const blockCacheBlocks = 128

// readBlockInto is GlassTable::read_block for a cursor's own leaf buffer:
// the block is read from the file into buf (Glass::Cursor::init allocates a
// cursor's block buffers once and block_to_cursor reads into them; nothing
// is allocated per block read).  The file is in the OS page cache after the
// first read, as it is for libxapian.
// readBlockInto 是面向游标自有叶子缓冲的 GlassTable::read_block：块从文件
// 读入 buf（Glass::Cursor::init 一次性分配游标的块缓冲，block_to_cursor
// 读入其中；每次读块都不分配）。与 libxapian 一样，文件在首次读取后位于
// 操作系统页缓存中。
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
		// 另一个游标最近读过的块：拷贝比 pread 更快。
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
	// 本快照中存活的块可能已被更新的修订号释放（现在是 freelist 块）：这表示
	// 快照陈旧，即 DatabaseModifiedError，而不是损坏。libxapian 在读取块内
	// 任何内容之前先检查修订号（block_to_cursor：
	// "if (REVISION(p) > revision_number) throw_overwritten()"）。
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
// readAnyBlock 是不做 freelist 检查的 readBlock，供空闲列表本身使用。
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
// leafItem 描述一个叶子条目。
type leafItem struct {
	p    []byte // block（中文：块）
	off  int    // item offset within the block（中文：条目在块内的偏移）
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
	// 续接分量在其 key 之后紧跟分量计数；非假根的空键条目没有标志，也没有
	// 该字段。
	if (i>>8)&iFirstBit == 0 && size >= klen+3+2 && keyStart+klen+2 <= len(p) {
		comp = int(binary.BigEndian.Uint16(p[keyStart+klen:]))
	}
	return leafItem{p: p, off: off, size: size, key: p[keyStart : keyStart+klen], comp: comp}
}

// hasComponentField reports whether the item carries the 2-byte component
// counter, i.e. it is a continuation component with tag space reserved for
// it.  The null-key entry glass keeps in every root carries no flags at all.
// hasComponentField 报告条目是否带有 2 字节的分量计数，即它是为计数预留了
// tag 空间的续接分量。glass 在每个根中保留的空键条目完全没有标志。
func (it leafItem) hasComponentField() bool {
	return it.p[it.off]&iFirstBit == 0 && it.size > len(it.key)+3
}

func (it leafItem) firstComponent() bool { return it.p[it.off]&iFirstBit != 0 }
func (it leafItem) lastComponent() bool  { return it.p[it.off]&iLastBit != 0 }
func (it leafItem) compressed() bool     { return it.p[it.off]&iCompressedBit != 0 }

// chunk returns the tag bytes held by this component.
// chunk 返回该分量所持有的 tag 字节。
func (it leafItem) chunk() []byte {
	cd := len(it.key) + 3
	if !it.firstComponent() {
		cd += 2
	}
	return it.p[it.off+cd : it.off+it.size]
}

// branchItem describes one branch (internal node) item.
// branchItem 描述一个分支（内部节点）条目。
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
// compareKeys 按 glass 的规则对 (key, component) 对排序。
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
// Cursor 在表内定位条目。它不具备并发安全性。
// plRef is a posting list registered with a match together with its
// generation (see cursorRef).
// plRef 是与一次匹配一同登记的倒排表，连同其代号（见 cursorRef）。
type plRef struct {
	pl  *PostList
	gen uint32
}

// cursorRef is a cursor registered with a match together with its
// generation: the generation changes when the cursor is recycled, after
// which the object may belong to somebody else.
// cursorRef 是与一次匹配一同登记的游标，连同其代号：游标被回收后代号会
// 改变，之后该对象可能已属于别人。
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
	// path 是 findGE 下探用的暂存区（会复用，增长后不再重新分配）；条目最后
	// 会复制到 stack 中。
	path []cursorLevel
	// bufs are the cursor's own leaf buffer (Glass::Cursor::data with its
	// ref count): a leaf the cursor moves to is read into it, so no block
	// read allocates; clone() shares it, and a cursor that moves a shared
	// buffer gets a fresh one (Cursor::init: "if (data && refs() > 1) {
	// --refs(); data = nullptr; }").  Slices into it (Key) stay valid until
	// the cursor next changes leaf, as with libxapian's get_key.
	// bufs 是游标自有的叶子缓冲（带引用计数的 Glass::Cursor::data）：游标移到
	// 某个叶子时读入其中，因此读块不分配；clone() 会共享它，而游标若要移入
	// 共享的缓冲，会重新取一个缓冲（Cursor::init：
	// "if (data && refs() > 1) { --refs(); data = nullptr; }"）。指向它的切片
	// （Key）在游标下一次更换叶子之前保持有效，与 libxapian 的 get_key 一样。
	bufs []*cblock
	// valid reports whether the cursor is positioned on an item.
	// valid 报告游标是否定位在一个条目上。
	valid bool
	// beforeFirst is set by Rewind: the next Next() call moves onto the first
	// entry (an unpositioned cursor never becomes valid through Next()).
	// beforeFirst 由 Rewind 设置：下一次 Next() 调用会移到第一个条目
	// （未定位的游标永远不会通过 Next() 变为有效）。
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
// blockPool 是 malloc 用于游标块缓冲的空闲列表：一个有界的、相当于
// 8 KiB 块的列表，垃圾回收器从不清理它（sync.Pool 每次回收都会被清空，
// 本工作负载的分配速率使每遇到新叶子都会池未命中）。取用和归还都是非
// 阻塞的；池满或池空时只是分配或丢弃。
var blockPool = make(chan *cblock, 512)

// cblock is Glass::Cursor's ref-counted block buffer.
// cblock 是 Glass::Cursor 带引用计数的块缓冲。
type cblock struct {
	data []byte
	refs int
	// n is the block number; shared marks a branch block kept in the
	// table's branchBlocks (block_to_cursor's clone(C[j])).
	// n 是块号；shared 标记保存在表的 branchBlocks 中的分支块
	// （block_to_cursor 的 clone(C[j])）。
	n      uint32
	shared bool
}

// Cursor returns a new unpositioned cursor.
// Cursor 返回一个新的未定位游标。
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
// cursorPool 是 malloc 用于游标的空闲列表：所有者用完的游标会保留其 path、
// 块列表和暂存容量供下一个使用（每次 new GlassCursor 都会分配 C[]；
// malloc 会返回同一块内存）。只有不再被任何列表引用的游标才会被回收。
var cursorPool = make(chan *Cursor, 1024)

// poolTake takes a block buffer of the given size from the free list
// (allocating when it is empty) and poolRelease hands one back.
// poolTake 从空闲列表取一个给定大小的块缓冲（列表为空时分配），
// poolRelease 归还一个。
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
		// 太小：丢弃它并取下一个（或分配）。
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
	// 当该游标仍登记在另一个匹配中时，其 EndMatch 会读取 gen：这次读取与本
	// 自增必须是原子的。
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
// blockFor 是 GlassTable::block_to_cursor 的读取侧：游标在路径索引 k 处
// 已持有的块，如果正是所需的那一个，就复用它。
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
	// 释放该层原先持有的缓冲（共享分支块减少引用，叶子块归还池），除非仍有
	// clone 共享它，此时引用计数会让它保持存活。
	if c.t.reader != nil {
		// A table being written (the writer serves modified blocks): its
		// blocks change under the cursors, so nothing is shared (native
		// cursors rebuild on cursor_version changes).
		// 正在被写入的表（写者提供已修改的块）：其块会在游标脚下变化，所以不
		// 共享任何东西（原生游标在 cursor_version 改变时重建）。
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
		// block_to_cursor：表的分支块通过引用共享（clone(C[j])）；新块只为所有
		// 游标读取一次。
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
			// 读取失败（更新修订号的块：DatabaseModifiedError）时，绝不能把缓冲留在
			// 表的共享分支缓存中：缓存查找不会重复修订号检查，因此之后的查找会把
			// 更新的块当作本快照的一部分接受。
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
	// GlassTable::block_to_cursor："if (j != GET_LEVEL(p)) throw
	// DatabaseCorruptError"。层号不正确的块（因写者复用块而被撕裂的陈旧
	// 快照，或损坏的文件）绝不能当作分支或叶子解析。
	if levelOf(b.data) != k {
		return nil, fmt.Errorf("%w: %s: block %d has level %d, want %d", ErrCorrupt, c.t.name, n, levelOf(b.data), k)
	}
	c.setLevel(k, b)
	return b.data, nil
}

// setLevel installs b as the cursor's block at path index k.
// setLevel 把 b 安装为该游标在路径索引 k 处的块。
func (c *Cursor) setLevel(k int, b *cblock) {
	for len(c.bufs) <= k {
		c.bufs = append(c.bufs, nil)
	}
	c.deref(k)
	c.bufs[k] = b
}

// deref drops the cursor's reference to its block at level k.
// deref 丢弃游标对其第 k 层块的引用。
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
// Clone 是 GlassCursor::clone()：在同一 key 上创建一个新游标，其路径共享
// 本游标的块缓冲（因此留在相同分支块内的查找，如 open_nearby_postlist 的
// 查找，不会读取任何块）。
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
// newCblock 从池中取一个叶子缓冲（Cursor::init 的
// "new char[block_size + 8]"，在 libxapian 中由 malloc 的空闲列表提供）。
func (t *Table) newCblock() *cblock {
	return poolTake(t.blockSize)
}

// poolPut returns an unreferenced buffer to the free list.
// poolPut 把无引用的缓冲归还空闲列表。
func poolPut(b *cblock) {
	poolRelease(b)
}

// release returns the cursor's leaf buffer to the pool once no cursor
// shares it (~Cursor's delete[] data).
// release 在没有任何游标共享叶子缓冲后，把游标的叶子缓冲归还池
// （~Cursor 的 delete[] data）。
func (c *Cursor) release() {
	for k := range c.bufs {
		c.deref(k)
	}
	c.bufs = nil
	// The path pointed into those buffers: a cursor that is used again
	// re-reads its blocks (block_to_cursor with every C[j].n unset).
	// path 指向那些缓冲：再次使用的游标会重新读取其块（block_to_cursor，
	// 所有 C[j].n 均未设置）。
	c.stack = nil
	c.valid = false
}

// BeginMatch marks the start of a match: every posting list opened on the
// table until EndMatch belongs to the match's PostList tree.
// BeginMatch 标记匹配开始：在 EndMatch 之前于该表上打开的每个倒排表都
// 属于该匹配的 PostList 树。
func (t *Table) BeginMatch() {
	t.matchPls = []plRef{}
	t.matchCursors = []cursorRef{}
}

// EndMatch is ~PostListTree: releases every posting list opened since
// BeginMatch, returning their leaf buffers to the pool at once (the C++
// destructors run here; Go's would wait for the next collection).
// EndMatch 是 ~PostListTree：释放从 BeginMatch 以来打开的每个倒排表，
// 立即把它们的叶子缓冲归还池中（C++ 析构函数在此运行；Go 的析构函数则
// 要等到下一次回收）。
func (t *Table) EndMatch() {
	// Registrations made before an object was recycled to its pool are
	// stale: the object may already be another match's (another
	// goroutine's) live list or cursor, so only the current generation is
	// released.
	// 在对象被回收到池之前所做的登记已经过时：该对象可能已经是另一个匹配
	// （另一个 goroutine）的活动列表或游标，因此只释放当前代号的登记。
	for _, ref := range t.matchPls {
		if atomic.LoadUint32(&ref.pl.gen) == ref.gen {
			ref.pl.Release()
		}
	}
	// release() is idempotent (bufs becomes nil), so the cursors behind the
	// released lists are skipped at once here.
	// release() 是幂等的（bufs 会变为 nil），所以已释放列表所对应的游标在
	// 这里会被直接跳过。
	for _, ref := range t.matchCursors {
		if atomic.LoadUint32(&ref.c.gen) == ref.gen {
			ref.c.release()
		}
	}
	t.matchPls = nil
	t.matchCursors = nil
}

// Rewind positions before the first entry; use Next to visit entries in key order.
// Rewind 定位到第一个条目之前；使用 Next 按键顺序访问条目。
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
	// 游标布局遵循 libxapian 的 C[0..level]：stack[0] 是叶子，stack[level] 是
	// 根。从根向下走到最左叶子。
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
			// 叶子：定位在其第一个条目之前。
			path = append(path, cursorLevel{n: child, p: cp, c: dirStart - 2})
		} else {
			path = append(path, cursorLevel{n: child, p: cp, c: dirStart})
		}
	}
	if c.t.level == 0 {
		path[0].c = dirStart - 2
	}
	// Reverse so that index 0 is the leaf.
	// 反转，使索引 0 成为叶子。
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
// findGE 把游标定位到第一个满足 (key, component 1) >= (key, 1) 的条目，
// 或定位到末尾之后。它报告是否存在精确的 key 匹配。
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
		// 定位到截断后的形式，但绝不报告精确匹配（GlassCursor::find_entry 对超长
		// 键强制 found = false）。
		key = key[:maxKeyLen]
	}
	// GlassTable::find descends from the root through the cursor's own
	// path blocks: block_to_cursor() only reads a block when the cursor is
	// not already on it ("if (n == C_[j].get_n()) return;"), so the root and
	// the upper branch blocks are read once per cursor and only a change of
	// leaf costs a read.  stack[level-j] mirrors the native C[j].
	// The cursor's previous path is the search hint of each level (C[j].c),
	// valid only while the level's block is the same (Cursor::init resets c).
	// GlassTable::find 从根开始，沿游标自己的路径块下探：block_to_cursor()
	// 只在游标尚未位于该块上时才读取它（"if (n == C_[j].get_n()) return;"），
	// 因此每个游标只读取一次根块和上层分支块，只有叶子变化才会产生一次读取。
	// stack[level-j] 对应原生的 C[j]。
	// 游标先前的路径是各层的搜索提示（C[j].c），仅当该层的块仍相同时有效
	// （Cursor::init 会重置 c）。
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
		// stack[j-1] 是原生的 C[j-1]（stack[0] 是叶子）。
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
	// 反转：path[0] 是叶子。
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
		// 搜索键位于（可能被截断的）分支键带领我们到达的叶子中所有条目的前面：
		// 最后一个 <= 搜索键的键是前一个叶子的最后一个条目。GlassCursor::find_entry
		// 正是在这里用 prev() 后退。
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
// findInLeaf 返回最后一个 <= (key, component 1) 的叶子条目的目录偏移，
// 以及该条目是否精确匹配。与 libxapian 的 find_in_leaf 一样，当键位于块中
// 所有条目之前时它返回 dirStart-2：截断的分支分隔键可能把搜索引到一个首键
// 大于搜索键的叶子，此时真正的前驱（英文原文此句不完整）。
// searchHint 在路径索引 k 处的块仍为 n 时返回游标先前的位置（否则为 -1）：
// 这是向前读取的游标中搜索的下界。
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
// findInLeaf 是 GlassTable::find_in_leaf(p, item, c, exact)：返回最后一个
// <= key 的目录条目；exact 报告 key 本身是否存在。c 是游标先前的位置
// （没有则为 -1）：向前读取的游标查找位于其当前键之上或相等的键，因此先比较
// 前一个位置和下一个位置，并用它们限定搜索范围。
func findInLeaf(p []byte, key []byte, c int) (pos int, exact bool) {
	end := dirEnd(p)
	lo, hi := dirStart-2, end // directory entries are at dirStart + 2k（中文：目录条目位于 dirStart + 2k）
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
	// 最后两个候选是 lo（可能是 dirStart-2）和 hi（可能是目录末尾）。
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
// findInBranch 是 GlassTable::find_in_branch(p, item, c)：返回指向包含 key
// 的分支的条目；c 是游标先前的位置（没有则为 -1），与 find_in_leaf 中一样
// 用作下界。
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
// FindGE 把游标定位到第一个 key >= key 的条目，并报告是否存在精确匹配。
// 若为 false，游标位于下一个更大的条目（或越过末尾而无效）。
func (c *Cursor) FindGE(key []byte) (bool, error) { return c.findGE(key) }

// Valid reports whether the cursor is positioned on an entry.
// Valid 报告游标是否定位在一个条目上。
func (c *Cursor) Valid() bool { return c.valid }

// Key returns the key of the current item.
// Key 返回当前条目的键。
func (c *Cursor) Key() []byte {
	if !c.valid {
		return nil
	}
	// GlassCursor::get_key copies into current_key: the item lives in the
	// cursor's leaf buffer, which the cursor's next move (or read_tag's
	// step back to a first component) may overwrite.
	// GlassCursor::get_key 会复制到 current_key：条目位于游标的叶子缓冲中，
	// 游标的下一次移动（或 read_tag 回退到首个分量）可能覆盖它。
	return append([]byte(nil), leafItemAt(c.stack[0].p, c.stack[0].c).key...)
}

// Next advances to the next key (skipping tag continuation components).
// Next 前进到下一个键（跳过 tag 的续接分量）。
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
		// 停在某个键的第一个分量，或停在每个非假根开头的空键条目上（它完全没有
		// 标志）。
		if it.firstComponent() || !it.hasComponentField() {
			return nil
		}
	}
}

// nextItem advances by one item, possibly a continuation component.
// nextItem 前进一个条目，可能是续接分量。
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
		// 移到父节点中的下一个条目，然后下降到它的第一个子节点。
		j++
		if j >= len(c.stack) {
			c.valid = false
			return nil
		}
	}
	// Descend to the leftmost leaf under the new position at level j.
	// 下降到第 j 层新位置下的最左叶子。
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
// Prev 后退到前一个条目（它可能是前一个键的续接分量；在键之间移动请用
// PrevKey）。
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
	// 下降到第 j 层新位置下的最右叶子。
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
// PrevKey 移到前一个键的最后一个分量。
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
			// 回退到该键的第一个分量。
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
// Tag 返回当前键的完整 tag。游标必须位于该键的第一个分量上；调用后它停在
// 最后一个分量上。
func (c *Cursor) Tag() ([]byte, error) { return c.TagAppend(nil) }

// TagAppend is GlassCursor::read_tag with current_tag's storage reused: the
// tag of the current key is appended to buf (a posting list keeps one
// buffer per list instead of allocating per chunk).
// TagAppend 是复用 current_tag 存储的 GlassCursor::read_tag：当前键的 tag
// 追加到 buf（倒排表为每个列表保留一个缓冲，而不是每个块都分配）。
func (c *Cursor) TagAppend(buf []byte) ([]byte, error) {
	defer InstrTime(4)()
	if !c.valid {
		return nil, nil
	}
	it := leafItemAt(c.stack[0].p, c.stack[0].c)
	if !it.firstComponent() {
		if !it.hasComponentField() {
			// The null-key entry: an item with no flags and no tag.
			// 空键条目：一个没有标志也没有 tag 的条目。
			return nil, nil
		}
		// The cursor is on a continuation component (which is where FindGE
		// lands when the key is not found exactly).  GlassCursor::read_tag
		// steps back to the first component with prev().
		// 游标位于续接分量上（当键没有精确找到时 FindGE 会落在这里）。
		// GlassCursor::read_tag 会用 prev() 后退到第一个分量。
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
// Get 返回精确键的 tag，不存在时返回 nil。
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
// FindEntryGE 把游标定位到第一个 key >= key 的条目，并报告该键本身是否存在
// （GlassCursor::find_entry_ge）。FindGE 是 find_entry，它停在最后一个 <= key
// 的条目；这里这个变体用于从某个键开始正向扫描。
func (c *Cursor) FindEntryGE(key []byte) (bool, error) {
	exact, err := c.FindGE(key)
	if err != nil || exact {
		return exact, err
	}
	if !c.Valid() {
		// The key precedes every entry: start from the beginning.
		// 键位于所有条目的前面：从头开始。
		if err := c.Rewind(); err != nil {
			return false, err
		}
	}
	// Step past the last entry <= key (or onto the first entry).
	// 越过最后一个 <= key 的条目（或移到第一个条目上）。
	if err := c.Next(); err != nil {
		return false, err
	}
	// Skip the null-key entry that starts the root.
	// 跳过位于根开头的空键条目。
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
// ToEnd 把游标定位到最后一个条目之后（GlassCursor::to_end），这样随后对
// 外部提供的 tag 调用 AssignData 时不会被读取键所干扰。
func (c *Cursor) ToEnd() {
	c.valid = false
	c.beforeFirst = false
}

// Get is a convenience for a one-off exact lookup.
// Get 是用于一次性精确查找的便捷方法。
func (t *Table) Get(key []byte) ([]byte, bool, error) {
	// GlassTable::get_exact_entry uses a cursor of its own; keep one per
	// table instead of taking a block buffer from the pool for every lookup
	// (the lookups of a query are serialized by the storage's read lock).
	// GlassTable::get_exact_entry 使用自己的游标；每张表保留一个，而不是每次
	// 查找都从池中取一个块缓冲（查询的查找由存储的读锁串行化）。
	t.getMu.Lock()
	defer t.getMu.Unlock()
	if t.getCursor == nil {
		t.getCursor = t.Cursor()
	}
	return t.getCursor.Get(key)
}

// rawInflate decompresses a raw deflate stream (zlib windowBits = -15).
// rawInflate 解压原始 deflate 流（zlib windowBits = -15）。
func rawInflate(data []byte) ([]byte, error) {
	fr := flate.NewReader(bytes.NewReader(data))
	defer fr.Close()
	out, err := io.ReadAll(fr)
	if err != nil {
		return nil, fmt.Errorf("glass: %s: corrupt compressed tag: %w", "table", err)
	}
	return out, nil
}
