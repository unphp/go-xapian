// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_table.cc, glass_btreebase.cc, glass_freelist.cc.
// B-tree writing: add/delete/alter, copy-on-write, freelist, block splitting
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_table.cc、glass_btreebase.cc、glass_freelist.cc。
// B 树写入：添加/删除/修改、写时复制、空闲列表、块分裂。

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
// B 树写入器（glass_table.cc 的可写侧）。
// Glass 从不覆盖上一修订号的块：在修改之前，alter() 会把游标路径上仍属于上一修订号的每个块复制到新块（并将旧块标记为空闲），从而让修订号 N 的读者在修订号 N+1 构建期间仍能继续工作。修改过的块由 flush() 写出；commit() 把新的根记录到 RootInfo 中。
// 叶子块保持紧凑：数据项打包在块的末尾，目录从 DIR_START 开始增长；MAX_FREE 是两者之间的唯一间隙，TOTAL_FREE 还会计入删除/替换留下的空洞（由 compact() 消除）。

const (
	blockCapacity = 4
	seqStartPoint = -10
	blkUnused     = ^uint32(0)
)

// FreeList is a table's free block list (glass_freelist.h).
// FreeList 是表的空闲块列表（glass_freelist.h）。
type FreeList struct {
	Revision         uint32
	FirstUnusedBlock uint32
	fl, flEnd, flw   flCursor
	flwAppending     bool
}

type flCursor struct {
	n uint32 // freelist block number（中文：空闲列表块号）
	c int    // read/write offset within that block（中文：该块内的读/写偏移）
}

func (c *flCursor) equal(o flCursor) bool { return c.n == o.n && c.c == o.c }

// Pack serialises the freelist state for the version file.
// Pack 把空闲列表状态序列化，供版本文件使用。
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
// UnpackFreeList 解码序列化后的空闲列表状态。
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
// Writer 是可写的 glass B 树表。
// writerCache 是 Writer 用来缓存已提交块的小型二次机会（clock）缓存。libxapian 的写入器同样只把有限的工作集保留在内存中：块在提交时写出，需要时再重新读取。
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
	// stack 是写游标路径：stack[0] 是叶子块，stack[level] 是根。
	stack       []cursorLevel
	itemCount   uint32
	maxItemSize int
	freelist    *FreeList
	newRev      uint32 // revision being written (revision_number + 1)（中文：正在写入的修订号（revision_number + 1））
	fakedRoot   bool
	sequential  bool
	seqCount    int
	fullCompact bool
	compressMin uint32
	buffer      []byte
	splitP      []byte
	kt          []byte // scratch item under construction（中文：正在构造的临时数据项）
	changedN    uint32
	changedC    int
	modified    bool
	// dirty blocks by number, written on flush
	// 按块号索引的脏块，在 flush 时写出。
	dirty map[uint32][]byte
	// freelist blocks read from disk (block number -> bytes)
	// 从磁盘读入的空闲列表块（块号 -> 字节）。
	flPages map[uint32][]byte
	// flRead is the "p" buffer of GlassFreeList
	// flRead 是 GlassFreeList 的 "p" 缓冲区。
	flRead  []byte
	flHave  bool
	flWrite []byte
	// itemBuf is a reusable buffer for the item being inserted (addKT copies
	// it into the block, so it can be reused for every component of a Set).
	// itemBuf 是待插入数据项的可复用缓冲区（addKT 会把它复制进块中，因此 Set 的每个分量都可复用）。
	itemBuf []byte
	// cache holds committed blocks read by the writer (bounded working set).
	// cache 保存写入器读取的已提交块（有界工作集）。
	cache *writerCache
	// tagBuf and plScratch are reusable scratch buffers for the posting-list
	// merge (chunk tags under construction, and the entry data of the
	// re-flowed chunks).
	// tagBuf 和 plScratch 是倒排表合并用的可复用临时缓冲区（用于构造中的块标签，以及重新排布后的块条目数据）。
	tagBuf    []byte
	plScratch []byte
	// pathBuf is a reusable buffer for find's cursor path.
	// pathBuf 是 find 的游标路径可复用缓冲区。
	pathBuf []cursorLevel
	// tagArena holds copies of chunk tags that could not be returned as a
	// view into a committed block.
	// tagArena 保存无法作为已提交块视图返回的块标签副本。
	tagArena []byte
	// pooled lists the block pool entries this table holds (returned by Close).
	// pooled 列出本表持有的块池条目（由 Close 归还）。
	pooled []*cblock
}

// NewWriter opens the table for writing at revision rev+1.  When create is
// set the file is created/truncated and the table starts empty.
// NewWriter 以修订号 rev+1 打开表用于写入。当 create 置位时，文件会被创建/截断，表从空表开始。
func NewWriter(dir string, tableID int, root RootInfo, rev uint32, create bool) (*Writer, error) {
	return newWriter(nil, dir, tableID, root, rev, create)
}

// newWriterOnFile builds one table inside a single-file database image.  All
// tables of such a database share one file, block numbers are global to it
// (block 0 holds the version block) and the table never closes the file.
// newWriterOnFile 在单文件数据库映像中构建一个表。此类数据库的所有表共享同一个文件，块号在该文件中是全局的（块 0 存放版本块），并且这个表从不关闭该文件。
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
		// 单文件数据库：调用方拥有该文件，块号在其中是全局的。
		f = shared
		w.noClose = true
	} else {
		if create {
			os.Remove(fmt.Sprintf("%s/%s.glass", dir, name))
		}
		// A table with a faked root has no file on disk (libxapian creates
		// the file when the first block is written); open lazily.
		// 根为伪造根的表在磁盘上没有文件（libxapian 会在写入第一个块时创建文件）；因此延迟打开。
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
	// 内嵌的 Table 供从 Writer 获得的只读游标使用（例如值查找路径）；让它通过同一个文件句柄读取，并使用自己的有界缓存，而不是预加载整个映像。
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
	// GlassTable::set_block_size 一次性分配工作缓冲区（清零方式为 zeroed_new）；它们来自块池，并在表关闭时归还，所以这里先清零。
	w.buffer = w.newBlock()
	clear(w.buffer)
	w.splitP = w.newBlock()
	clear(w.splitP)
	w.kt = w.newBlock()
	clear(w.kt)
	// The read-only Table view (used by cursors) must agree with the writer
	// about the root: a faked root is an empty table.
	// 只读 Table 视图（供游标使用）在根信息上必须与写入器一致：伪造根表示空表。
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
	// 写游标路径：C[j] = stack[j]，下标 0 是叶子块。
	if err := w.readRoot(); err != nil {
		if f != nil && !w.noClose {
			f.Close()
		}
		return nil, err
	}
	return w, nil
}

// maxItemSize is the largest item the format allows.
// maxItemSize 是格式允许的最大数据项大小。
const maxItemSize = (0xffff &^ ((iCompressedBit | iLastBit | iFirstBit) << 8)) + 3

// writerBlockCacheLimit bounds the committed-block cache a Writer keeps;
// libxapian's writer likewise uses a small buffered block cache rather than
// holding a whole table in memory.  Blocks are written at commit, so an
// evicted block is simply re-read from the file.
// writerBlockCacheLimit 限制 Writer 保留的已提交块缓存大小；libxapian 的写入器同样使用小型带缓冲的块缓存，而不是把整张表放在内存里。块在提交时写出，因此被淘汰的块只需从文件中重新读取。
const writerBlockCacheLimit = 48

// readBlock overrides Table.readBlock to consult dirty blocks first, then a
// bounded cache of committed blocks, before reading the file.
// readBlock 覆盖 Table.readBlock：先查脏块，再查已提交块的有界缓存，最后才从文件读取。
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
	// block_to_cursor 读入游标自己的块（C_[j].init 只分配一次）：从池中取缓冲区，表关闭时归还。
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
// readRoot 把根加载到写游标（GlassTable::read_root）。
func (w *Writer) readRoot() error {
	if w.fakedRoot {
		p := make([]byte, w.blockSize)
		o := w.blockSize - 2 - 1
		// fake root item: an item of size I2+K1 holds key length 0 and no
		// tag; the stored length is size-3, i.e. zero, with the first/last
		// component bits set (LeafItem_wr::fake_root_item).
		// 伪造根数据项：大小为 I2+K1 的数据项键长为 0 且没有标签；存储的长度为 size-3，即 0，并设置首/末分量位（LeafItem_wr::fake_root_item）。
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
// loadRootPath 把从根到最左叶子块的游标路径按 stack 顺序加载（stack[0] = 叶子块，stack[level] = 根），并检查根块不是来自比正在写入的表更新的修订号。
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
	// 路径最初按根在前的顺序构建；将其反转，使 stack[0] 为叶子块。
	for i, j := 0, len(path)-1; i < j; i, j = i+1, j-1 {
		path[i], path[j] = path[j], path[i]
	}
	w.stack = append(w.stack[:0], path...)
	return nil
}

// syncRoot copies the cursor's root block number into w.root.  A table whose
// root was faked becomes a real one as soon as anything is written.
// syncRoot 把游标的根块号复制到 w.root。根为伪造根的表一旦有写入，就会变成真实的根。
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
// ---------- 空闲列表（glass_freelist.cc） ----------

const (
	flBase     = 8
	flEntryEnd = 4 // offset of the "next freelist block" entry（中文：“下一个空闲列表块”条目的偏移）
)

func (w *Writer) readFLBlock(n uint32) ([]byte, error) {
	if b, ok := w.dirty[n]; ok {
		return b, nil
	}
	if w.f == nil {
		// No file yet: an all-unused freelist block.
		// 尚无文件：返回一个全部未使用的空闲列表块。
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
// getBlock 返回一个空闲块号，必要时扩展文件（GlassFreeList::get_block）。沿链走到下一个空闲列表块时，旧空闲列表块会交给 blkToFree，而不是立即释放：调用方（markBlockUnused）只有在写完自己的条目之后才释放它，从而避免嵌套分配覆盖该条目。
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
// getBlockPlain 是供 markBlockUnused 之外调用方使用的 getBlock。
func (w *Writer) getBlockPlain() uint32 { return w.getBlock(nil) }

// markBlockUnused returns block blk to the free list
// (GlassFreeList::mark_block_unused).
// markBlockUnused 把块 blk 归还到空闲列表（GlassFreeList::mark_block_unused）。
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
		// blk 只有在当前修订号释放之后才空闲，因此不能用作下一个空闲列表块。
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
	// 此处释放的块只有在当前修订号释放之后才空闲（libxapian：“blk is free *after* the current revision gets released”）：它会进入写侧空闲列表块 flw，在提交把 fl_end 推进到它之后，get_block 才会读取它。如果在这里就把条目发布到读侧缓冲区，get_block 就可能在本修订号内再次把这个块分配出去，覆盖读者仍作为上一修订号一部分读取的块。
	if blkToFree != blkUnused {
		w.markBlockUnused(blkToFree)
	}
}

// writeFLBlock stores a freelist block (level 254).
// writeFLBlock 存储一个空闲列表块（层级 254）。
func (w *Writer) writeFLBlock(n uint32, p []byte, rev uint32) {
	setRevision(p, rev)
	binary.BigEndian.PutUint32(p[4:], 0)
	setLevel(p, levelFreelist)
	w.dirty[n] = append([]byte(nil), p...)
}

// flCommit flushes the pending freelist block (GlassFreeList::commit).
// flCommit 刷新待处理的空闲列表块（GlassFreeList::commit）。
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
			// 当两个游标位于同一个块时，GlassFreeList::commit 会把刷新后的块复制到读侧缓冲区。
			copy(w.flRead, w.flWrite)
		}
		w.freelist.flwAppending = true
		fl.flEnd = fl.flw
	}
}

// ---------- cursor navigation on the write path ----------
// ---------- 写路径上的游标导航 ----------

// find positions the write cursor on the last item <= (key, comp) and
// reports an exact match.  It works on in-memory blocks so that later edits
// see earlier ones.
// find 把写游标定位到最后一个 <= (key, comp) 的数据项，并报告是否精确匹配。它作用于内存中的块，以便后续编辑能看到之前的编辑结果。
func (w *Writer) find(key []byte, comp int) (bool, error) {
	truncated := len(key) > maxKeyLen
	if truncated {
		// Position on the truncated form but never report an exact match.
		// 定位到截断形式，但绝不报告精确匹配。
		key = key[:maxKeyLen]
	}
	if w.fakedRoot {
		// Only the fake root item exists; the search key is greater.
		// 此时只存在伪造根数据项；搜索键更大。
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
	// 先根后叶；随后反转路径，使 stack[0] 为叶子块、stack[level] 为根（libxapian 的 C[0..level]）。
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
// findInBranchComp 返回键 <= (key, comp) 的最后一个分支项的索引。分支项的键是其子树中最小的键，因此精确匹配必须下探到该子树（取 >= 一侧）。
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
	// 从第一个数据项前一个槽位开始：比所有数据项都小的键必须插入到最前面（libxapian 的 find_in_leaf 从 DIR_START - D2 开始）。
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
// nextItem 把写游标向前移动一个数据项（任意分量）。
// nextItem 把写游标向前移动一个数据项；当前叶子块用尽时下探到下一个叶子块。越过末尾时返回 false。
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
// alter 为游标路径实现写时复制：路径上每个属于上一修订号的块都会得到新的块号（旧块被释放）和修订号 newRev。本修订号中已经写过的块则原地修改。（GlassTable::alter）
func (w *Writer) alter() { w.alterAt(0) }

// findEntry is GlassCursor::find_entry: like find, but when the key is not
// present and the descent landed before the first item of a leaf (branch
// keys are truncated to the bytes that distinguish them, so the entry before
// the key can be in the previous leaf), step back to it: "C[0].c =
// DIR_START; prev(C, 0)".  The insertion position of add/del is find's (the
// leaf a key sorts into), not this one.
// findEntry 即 GlassCursor::find_entry：与 find 类似，但当键不存在且下探停在某个叶子块第一个数据项之前时（分支键会被截断为足以区分的字节，因此键之前的条目可能位于上一个叶子块），要回退到该条目：“C[0].c = DIR_START; prev(C, 0)”。add/del 使用的插入位置是 find 的位置（键排序落入的叶子块），而不是这个位置。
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
// alterAt 从层级 j 开始执行 alter()；低于 j 的层级已经属于新修订号。
// 与 GlassTable::alter() 一样，路径上的每个旧修订号块都会复制到新块，并更新父块中指向它的指针。该更新会在父块自身被复制*之前*写入父块的内存块，随后循环继续向上，让祖父块得知父块的新块号。已经属于新修订号的块无需处理：上一层已经指向它（与 libxapian 一样，分裂代码会让游标与父块槽位保持一致）。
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
		// 父块刚被复制：它自己的父块必须指向这个副本。
		j++
		n = pn
	}
}

// ensureNew makes stack[j] part of the new revision, copying it to a fresh
// block (and freeing the old one) when it still belongs to a previous
// revision.  It returns the block number and whether a copy was made.
// ensureNew 使 stack[j] 成为新修订号的一部分；当它仍属于上一修订号时，会把它复制到新块（并释放旧块）。它返回块号以及是否进行了复制。
func (w *Writer) ensureNew(j int) (uint32, bool) {
	top := &w.stack[j]
	if revisionOf(top.p) == w.newRev && w.isDirty(top.n) {
		return top.n, false
	}
	w.markBlockUnused(top.n)
	n := w.getBlockPlain()
	// The modified block is the cursor level's own buffer (C_[j].p): take
	// it from the pool rather than allocating; Close returns it.
	// 被修改的块就是游标层级自己的缓冲区（C_[j].p）：从池中获取而不是分配；Close 会归还它。
	cp := append([]byte(nil), top.p...)
	setRevision(cp, w.newRev)
	w.dirty[n] = cp
	top.n = n
	top.p = cp
	return n, true
}

// isDirty reports whether block n was written in the new revision.
// isDirty 报告块 n 是否已在新修订号中写入。
func (w *Writer) isDirty(n uint32) bool {
	_, ok := w.dirty[n]
	return ok
}

// CheckAll validates every block on the cursor path; tests call it after
// operations to catch structural corruption where it is introduced.
// CheckAll 校验游标路径上的每个块；测试在操作之后调用它，以便在结构损坏产生的位置将其捕获。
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
// 如果块的目录指向块外，checkBlock 会带描述信息地 panic；它用于在损坏产生的位置捕获损坏。debugChecks 在 checkBlock 中启用完整的数据项级块不变式扫描（检查每个目录项和数据项范围）。它默认关闭：写路径（addItemToLeaf/Branch、compact、alter）本身已维护不变式，而热搜索路径只需要 O(1) 的目录边界检查。测试和 xapian-check 风格的校验会将它打开。
var debugChecks = false

// SetDebugChecks enables or disables exhaustive B-tree block invariant
// checking on every block the writer touches (verification only; it slows
// writes down considerably).
// SetDebugChecks 启用或禁用对写入器触及的每个块进行彻底的 B 树块不变式检查（仅用于校验；会显著降低写入速度）。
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
// compact 把块中的数据项重新打包到末尾（GlassTable::compact）。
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
// midPoint 在中间附近寻找分裂点（GlassTable::mid_point）。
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
// addItemToLeaf 在目录槽位 c 处插入数据项字节。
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
// addItemToBranch 在目录槽位 c 处插入分支项。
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
// addLeafItem 在游标的叶子槽位处添加一个叶子数据项（GlassTable::add_leaf_item）。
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
		// 只移动目录项（libxapian：对 `residue` 字节做 memmove）；数据项数据留在原处，由 compact() 重新放置槽位。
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
		// 上半部分总是使用新的块号（在上方插入分隔键时，游标必须已经位于它上面）；下半部分保留原来的块号。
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
			// 新根的空键指向下半部分。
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
// splitRoot 在叶子块之上把树增高一层（GlassTable::split_root）。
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
	// 新根位于旧根之上：在下标 level 处追加它。（stack[0] 仍是叶子块。）
	w.stack = append(w.stack, cursorLevel{n: n, p: q, c: dirStart})
	// A null key pointing to the lower half just split off.
	// 一个指向刚刚分裂出去的下半部分的空键。
	item := make([]byte, 7)
	binary.BigEndian.PutUint32(item, splitN)
	item[4] = 0 // key length 0（中文：键长度为 0）
	binary.BigEndian.PutUint16(item[5:], 0)
	w.addBranchItem(item, w.level)
}

// enterKeyAboveLeaf inserts the separating key between split (lower) and p
// (upper) into the parent (GlassTable::enter_key_above_leaf).
// enterKeyAboveLeaf 把 split（下半部分）与 p（上半部分）之间的分隔键插入父块（GlassTable::enter_key_above_leaf）。
func (w *Writer) enterKeyAboveLeaf(split, p []byte) {
	last := leafItemAt(split, dirEnd(split)-2)
	first := leafItemAt(p, dirStart)
	prevKey, newKey := last.key, first.key
	newComp := first.comp
	blockNumber := w.stack[0].n
	// Truncate the key to the shortest prefix that differs from prevKey.
	// 把键截断为与 prevKey 不同的最短前缀。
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
// enterKeyAboveBranch 把上半部分第一个数据项的键插入层级 j（GlassTable::enter_key_above_branch）。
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
// addBranchItem 在层级 j 添加一个分支项（GlassTable::add_branch_item）。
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
		// 只移动目录项（libxapian：对 `residue` 字节做 memmove）；数据项数据留在原处，由 compact() 重新放置槽位。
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
		// 上半部分使用新的块号，下半部分保留原来的块号；两者都是新修订号的块。游标停在上半部分（libxapian 也把 C[j] 留在那里）：下方推进后的父块槽位正好指向那个块。
		w.stack[j].n = newN
		w.stack[j].p = p
		w.dirty[newN] = p
		w.dirty[splitN] = split
		if j == w.level {
			// Growing the tree: the upper half becomes the old root's
			// right sibling under a brand-new root.  splitRoot appends the
			// new level and inserts a null key pointing at the lower half.
			// 树在增长：上半部分成为全新根下旧根的右兄弟。splitRoot 追加新层级并插入一个指向下半部分的空键。
			w.splitRoot(splitN)
			// Now level == j + 1: enter the separating key into the new root
			// after its null-key entry.
			// 此时 level == j + 1：在新根的空键条目之后插入分隔键。
			w.enterKeyAboveBranch(w.level, p)
		} else {
			w.enterKeyAboveBranch(j+1, p)
		}
		// The first key of the upper half is redundant with the branch item
		// just entered above it; nulling it saves space.
		// 上半部分的第一个键与刚刚在其上方插入的分支项重复；把它置空可以节省空间。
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
// ---------- 数据项构造 ----------

// leafItemBytes builds a leaf item from key, component number, tag chunk and
// flags (LeafItem_wr::set_tag).
// leafItemBytes 根据键、分量号、标签块和标志构造叶子数据项（LeafItem_wr::set_tag）。
func leafItemBytes(key []byte, comp int, chunk []byte, compressed bool, i, m int) []byte {
	return buildLeafItem(nil, key, comp, chunk, compressed, i, m)
}

// buildLeafItem appends a leaf item to buf (which may be a reusable buffer)
// and returns the extended slice.
// buildLeafItem 把叶子数据项追加到 buf（可以是可复用缓冲区）并返回扩展后的切片。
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
// Set 把标签赋给键，替换任何先前的值（GlassTable::add）。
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
	L := w.maxItemSize - cd // largest amount of tag data for any chunk（中文：任一块可容纳的最大标签数据量）
	firstL := L + 2         // amount for chunk 1 (no component counter)（中文：第 1 块可容纳的量（无分量计数器））
	if len(tagData) <= firstL {
		// The whole tag clearly fits in one item.
		// 整个标签可以完整放入单个数据项。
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
		// 当能避免额外数据项时，用第一个块填满当前块的剩余空间（GlassTable::add）。游标位于最后一个 <= key 的数据项上，也就是插入点所在的块。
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
// addKT 在游标处插入或替换数据项（GlassTable::add_kt）。
func (w *Writer) addKT(found bool, item []byte) int {
	w.alter()
	// Any write turns a faked root into a real block: the cursor already
	// holds it, so later searches must descend the tree instead of taking
	// the fake-root shortcut.  Record the block the fake root lived in as
	// the root (in a single-file database that is not block 0).
	// 任何写入都会把伪造根变成真实的块：游标已经持有它，因此后续搜索必须沿树向下查找，而不能走伪造根捷径。把伪造根所在的块记录为根（在单文件数据库中它不是块 0）。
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
// deleteLeafItem 删除游标处的叶子数据项（GlassTable::delete_leaf_item）。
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
// deleteBranchItem 删除层级 j 处的分支项（GlassTable::delete_branch_item）。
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
	// 只有一个数据项的根会降低一层（GlassTable::delete_branch_item）。每一步之后都从当前作为根的块重新读取 dir_end。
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
// deleteKT 删除游标处的分量（GlassTable::delete_kt）。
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
// Delete 删除键及其所有分量（GlassTable::del）。删除不存在的键、空键或超过最大长度的键不会产生任何效果。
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
	// 每个分量都通过一次新的搜索定位（分量可能跨叶子块，而且删除会释放游标仍指向的空叶子块）。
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
// Get 返回写视图中 key 的当前标签。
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
// Root 返回反映未提交状态的根信息。
func (w *Writer) Root() RootInfo {
	w.syncRoot()
	return RootInfo{Root: w.root, Level: w.level, NumEntries: w.itemCount,
		Sequential: w.sequential, FakeRoot: w.fakedRoot, BlockSize: w.blockSize,
		CompressMin: w.compressMin, FreeList: w.freelist.Pack()}
}

// Modified reports whether the table changed since it was opened.
// Modified 报告表自打开以来是否发生过变更。
func (w *Writer) Modified() bool { return w.modified }

// writtenBlock is a block written by Commit, for changeset recording.
// writtenBlock 是 Commit 写出的块，用于记录变更集。
type writtenBlock struct {
	n    uint32
	data []byte
}

// Commit writes every modified block and returns the new root information
// together with the blocks written (GlassTable::commit).  The caller then
// records the root in the version file.
// Commit 写出每个已修改的块，并返回新的根信息以及写出的块（GlassTable::commit）。随后调用方把根记录到版本文件中。
func (w *Writer) Commit(rev uint32) (RootInfo, []writtenBlock, error) {
	if !w.modified {
		// Nothing written: the fake root's block (if any) is not persisted
		// and the table stays empty, so just discard it.
		// 没有任何写入：伪造根的块（如果有）不会被持久化，表保持为空，所以直接丢弃它。
		w.dirty = map[uint32][]byte{}
		return w.Root(), nil, nil
	}
	// The cursor path holds the latest in-memory blocks.
	// 游标路径保存着最新的内存块。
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
	// 持久化脏块。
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
	// Glass 从不收缩表文件：释放的块通过空闲列表复用，而且旧修订号的读者可能仍需要它们。
	_ = maxN
	w.modified = false
	// The written blocks are now the committed on-disk content: install them
	// in the bounded cache (replacing any stale cached copy of a reused block
	// number) and drop the dirty map.  Holding every block of every revision
	// would make the writer's footprint the whole table.
	// 已写出的块现在是磁盘上已提交的内容：把它们放入有界缓存（替换复用块号对应的任何陈旧缓存副本），并清空脏块映射。若保留每个修订号的每个块，写入器占用的空间将等同于整张表。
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
	// 把写游标重新定位到已提交的根上。根块已经在内存中（刚刚写过）；不要再分配新的块。
	if err := w.loadRootPath(); err != nil {
		if w.f == nil {
			// Empty table: keep the fake root cursor.
			// 空表：保留伪造根游标。
			return root, written, nil
		}
		return root, written, err
	}
	return root, written, nil
}

// Close flushes nothing; it releases the file handle.
// Close 不刷新任何内容；它释放文件句柄。
func (w *Writer) Close() error {
	w.releaseBlocks()
	if w.f == nil || w.noClose {
		return nil
	}
	return w.f.Close()
}

// newBlock is the writer's block buffer allocation (C_[j].init(block_size)):
// from the shared pool, remembered so Close can return it.
// newBlock 是写入器的块缓冲区分配（C_[j].init(block_size)）：从共享池中获取并记录下来，以便 Close 归还。
func (w *Writer) newBlock() []byte {
	b := poolTake(w.blockSize)
	w.pooled = append(w.pooled, b)
	return b.data
}

// dropBlock returns a block taken and not kept (a failed read).
// dropBlock 归还一个已取出但未保留的块（读取失败时）。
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
// releaseBlocks 归还表的所有池化块（相当于 ~GlassTable 删除 blockcur、buffer 以及游标的 C[]）。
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
// zlibCompress 用原始 deflate 压缩标签；当压缩后的形式并不更小时返回 false（CompressionStream::compress 返回 null）。flateWriters 池化 deflate 编码器：一个 flate.Writer 拥有约 800 KB 的哈希链，而标签是一次压缩一个的（libxapian 为每个流保留一个 z_stream 并调用 deflateReset）。Reset 会复用内部表。这里使用普通空闲列表（不是 sync.Pool），使编码器能跨过垃圾回收存活，而不是在分配压力下被反复重建。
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
	// BestSpeed：在默认级别下，Go 的纯 Go deflate 处理倒排表块时会多花约 40% 的时间，输出则大 3–5%（实测）；压缩级别不属于流格式的一部分，因此原生读取器不受影响。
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
// flateBuf 是压缩标签的池化输出缓冲区。
var flateBufs = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// zlibCompress deflates tag (raw stream, zlib windowBits -15, the format
// libxapian's CompressionStream produces) and reports whether the result
// is smaller than the input.  The returned slice is freshly allocated.
// zlibCompress 对标签进行 deflate（原始流，zlib windowBits 为 -15，即 libxapian 的 CompressionStream 产生的格式），并报告结果是否小于输入。返回的切片是新分配的。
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
// nextKey 把写游标推进到下一个键（跳过后续分量）并返回该键；越过末尾时返回 nil。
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
// ---------- 写视图游标操作 ----------

// FindGE positions the write cursor on the last key <= the search key and
// reports whether it matched exactly, so callers can scan the uncommitted
// view.  A search key that precedes the selected leaf's first item (possible
// because branch keys are truncated) steps back to the previous leaf's last
// entry, like GlassCursor::find_entry.  When there is no such entry the
// cursor is left before the first item (Key returns nil, Next returns the
// first key).
// FindGE 把写游标定位到最后一个 <= 搜索键的键，并报告是否精确匹配，以便调用方扫描未提交的视图。若搜索键位于所选叶子块第一个数据项之前（由于分支键被截断，这是可能的），则像 GlassCursor::find_entry 一样回退到上一个叶子块的最后一个条目。若不存在这样的条目，游标会停在第一个数据项之前（Key 返回 nil，Next 返回第一个键）。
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
		// 没有前驱：让游标停在第一个叶子块第一个数据项之前，使 Next() 从头开始。
		w.stack[0].c = dirStart - 2
	}
	return false, nil
}

// Key returns the key at the cursor (nil when unpositioned or before the
// first entry).
// Key 返回游标处的键（未定位或位于第一个条目之前时返回 nil）。
func (w *Writer) Key() []byte {
	if len(w.stack) == 0 || w.stack[0].c < dirStart || w.stack[0].c >= dirEnd(w.stack[0].p) {
		return nil
	}
	return leafItemAt(w.stack[0].p, w.stack[0].c).key
}

// stepBackItem moves the write cursor to the previous item, crossing into the
// previous leaf when it is at the first entry of its leaf.  It reports false
// when there is no previous item.
// stepBackItem 把写游标移动到前一个数据项；当它位于所在叶子块的第一个条目时，会跨入上一个叶子块。没有前一个数据项时返回 false。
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
	// 下探到层级 j 新位置下最右侧的叶子块。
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
// Tag 返回游标处的完整标签（游标停在键的最后一个分量上）。
func (w *Writer) Tag() ([]byte, error) { return w.tagAtCursor() }

// Next moves to the next key and returns it (nil past the end).
// Next 移动到下一个键并返回它（越过末尾时返回 nil）。
func (w *Writer) Next() ([]byte, error) {
	// The cursor may be on the last component; step to the next item (which
	// can be in the next leaf) and skip continuation components of whatever
	// key follows.  The structural null-key entry that starts every non-fake
	// root's leftmost leaf carries no tag and is not a key: skip it too.
	// 游标可能位于最后一个分量；移动到下一个数据项（可能位于下一个叶子块），并跳过后续键的延续分量。每个非伪造根的最左叶子块开头都有一个结构性空键条目，它不带标签，也不是一个键：同样跳过它。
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
// PrevKey 移动到前一个键并返回它（位于开头时返回 nil）。
func (w *Writer) PrevKey() ([]byte, error) {
	cur := w.Key()
	if cur == nil {
		return nil, nil
	}
	// Search for a key just below cur.
	// 搜索一个刚好小于 cur 的键。
	if _, err := w.find(cur, 1); err != nil {
		return nil, err
	}
	// Step back one item (to the previous key's last component), crossing
	// into the previous leaf when cur is the first entry of its leaf.
	// 回退一个数据项（到前一个键的最后一个分量）；当 cur 是其叶子块的第一个条目时，跨入上一个叶子块。
	ok, err := w.stepBackItem()
	if err != nil || !ok {
		return nil, err
	}
	// Walk back to the first component of that key.
	// 向前回退到该键的第一个分量。
	for !leafItemAt(w.stack[0].p, w.stack[0].c).firstComponent() && leafItemAt(w.stack[0].p, w.stack[0].c).hasComponentField() {
		ok, err = w.stepBackItem()
		if err != nil || !ok {
			return nil, err
		}
	}
	k := w.Key()
	if len(k) == 0 || bytes.Compare(k, cur) >= 0 {
		// Only the structural null key precedes cur.
		// 在 cur 之前只有结构性空键。
		return nil, nil
	}
	return k, nil
}

// EntryCount is GlassTable::get_entry_count: the number of keys in the
// write view.
// EntryCount 即 GlassTable::get_entry_count：写视图中的键数量。
func (w *Writer) EntryCount() (uint32, error) { return w.itemCount, nil }
