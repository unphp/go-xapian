// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_compact.cc.
// database compaction
// 移植自 xapian-core 2.2.1：backends/glass/glass_compact.cc。
// 数据库合并（压缩）。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Compaction (Xapian::Compactor / xapian-compact, glass_compact.cc): rewrite a
// database as a fresh revision-1 copy with every table rebuilt by sequential
// insertion.  The result has no free blocks, no superseded revisions and a
// new UUID; it is byte-for-byte a database libxapian creates.
//
// CompactionLevel selects how hard the writer packs each block.
// 合并（Xapian::Compactor / xapian-compact，glass_compact.cc）：将数据库
// 重写为一个全新的修订号 1 副本，每张表都通过顺序插入重建。
// 结果不含空闲块、不含被取代的修订号，并拥有
// 新的 UUID；它与 libxapian 创建的数据库逐字节一致。
//
// CompactionLevel 选择写入器压实每个块的力度。
type CompactionLevel int

const (
	// CompactionStandard rebuilds each table (the default; frees all blocks
	// that earlier revisions left behind).
	// CompactionStandard 重建每张表（默认值；释放较早的修订号
	// 遗留的所有块）。
	CompactionStandard CompactionLevel = iota
	// CompactionFull additionally fills every block as tightly as the format
	// allows (Xapian::Compactor::FULL).
	// CompactionFull 还会在格式允许的范围内尽量填满每个块
	// （Xapian::Compactor::FULL）。
	CompactionFull
	// CompactionFuller is accepted for compatibility and behaves like Full
	// (Xapian::Compactor::FULLER).
	// CompactionFuller 为兼容性而接受，行为与 Full 相同
	// （Xapian::Compactor::FULLER）。
	CompactionFuller
)

// CompactOptions configures Compact.
// CompactOptions 配置 Compact。
type CompactOptions struct {
	// BlockSize is the output block size (2048..65536, power of two); 0 keeps
	// the source's block size.
	// BlockSize 是输出块大小（2048..65536，2 的幂）；0 表示沿用
	// 源数据库的块大小。
	BlockSize int
	// Level selects the compaction level.
	// Level 选择合并级别。
	Level CompactionLevel
	// KeepUUID preserves the source database's UUID instead of generating a
	// new one.  libxapian always generates a new UUID; keeping it is only
	// safe when the compacted copy replaces the original, because replicas
	// identify their master by UUID.
	// KeepUUID 保留源数据库的 UUID，而不是生成
	// 新的 UUID。libxapian 总是生成新 UUID；只有在合并后的副本
	// 替换原始数据库时才安全，因为副本
	// 通过 UUID 识别其主库。
	KeepUUID bool
	// SingleFile writes a single-file database (Xapian: DBCOMPACT_SINGLE_FILE,
	// xapian-compact --single-file) to dst instead of a directory.  The
	// result is block 0 = the version block followed by all tables, and is
	// read-only: open it with OpenSingleFile (or libxapian's Database).
	// A destination file is created or overwritten, as with xapian-compact.
	// SingleFile 写入单文件数据库（Xapian：DBCOMPACT_SINGLE_FILE、
	// xapian-compact --single-file）到 dst，而不是目录。结果中
	// 块 0 = 版本块，后面依次是所有表，且为只读：
	// 请用 OpenSingleFile（或 libxapian 的 Database）打开它。
	// 与 xapian-compact 一样，目标文件会被创建或覆盖。
	SingleFile bool
}

// Compact writes a compacted copy of the glass database src to dst (a
// directory, or a file when opts.SingleFile is set; a directory database is
// only written to a new path).  src may be a directory database or a
// single-file one and is opened read-only; dst ends up at revision 1 with
// the same documents, terms, values, spelling, synonyms and metadata as src
// at its current revision.
// Compact 将 glass 数据库 src 的合并副本写入 dst（一个
// 目录，或当 opts.SingleFile 设置时为一个文件；目录数据库
// 只能写入新路径）。src 可以是目录数据库或
// 单文件数据库，并以只读方式打开；dst 最终处于修订号 1，包含
// 与 src 当前修订号相同的文档、词项、值、拼写、同义词和元数据。
func Compact(src, dst string, opts CompactOptions) error {
	in, err := openDBReader(src)
	if err != nil {
		return err
	}
	defer in.Close()
	v := in.ver
	bs := opts.BlockSize
	if bs == 0 {
		bs = v.Roots[Postlist].BlockSize
	}
	if bs < 2048 || bs > 65536 || bs&(bs-1) != 0 {
		return fmt.Errorf("glass: invalid block size %d", bs)
	}
	if opts.SingleFile {
		return compactSingleFile(in, dst, bs, opts)
	}
	if _, err := ReadVersionFile(dst); err == nil {
		return fmt.Errorf("glass: %s: DatabaseExistsError: destination already exists", dst)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	// Create an empty database at dst with the chosen block size, then copy
	// every entry of every table in key order.  Sequential insertion through
	// the writer produces the same packed layout as libxapian's compactor
	// (set_full_compaction for FULL/FULLER fills blocks maximally).
	// 在 dst 按选定的块大小创建一个空数据库，然后按 key 顺序复制
	// 每张表的所有条目。通过写入器顺序插入会产生
	// 与 libxapian 的合并器相同的紧凑布局
	// （对 FULL/FULLER 调用 set_full_compaction 会尽量填满块）。
	out, err := OpenWritable(dst, Options{Create: true, BlockSize: bs})
	if err != nil {
		return err
	}
	defer out.Close()
	if opts.KeepUUID {
		out.version.UUID = v.UUID
	}
	full := opts.Level != CompactionStandard
	for id := 0; id < NumTables; id++ {
		t, err := in.table(id)
		if err != nil {
			return err
		}
		entries, err := collectTableEntries(t)
		t.Close()
		if err != nil {
			return err
		}
		w := out.writers[id]
		w.fullCompact = full
		if full {
			// libxapian: set_full_compaction(true) resets seq_count so the
			// sequential split mode packs from the start.
			// libxapian：set_full_compaction(true) 会重置 seq_count，使
			// 顺序拆分模式从头开始紧凑打包。
			w.seqCount = 0
		}
		for _, e := range entries {
			if err := w.Set(e.key, e.tag); err != nil {
				return err
			}
		}
	}
	// Carry the statistics, which describe the same contents.  The output is
	// a single revision (revision 1) with a fresh changeset horizon.
	// 沿用这些统计信息，因为它们描述的是相同的内容。输出是
	// 单个修订号（修订号 1），并具有全新的变更集起始点。
	out.version.DocCount = v.DocCount
	out.version.LastDocID = v.LastDocID
	out.version.DocLenLB = v.DocLenLB
	out.version.WdfUB = v.WdfUB
	out.version.DocLenUB = v.DocLenUB
	out.version.TotalLen = v.TotalLen
	out.version.SpellUB = v.SpellUB
	out.version.OldestCS = 0
	// The writers hold the rebuilt tables; commit them as revision 1.  This
	// writes the version file with the new roots and statistics.
	// 写入器持有重建后的表；将它们提交为修订号 1。这会
	// 写出包含新根节点和统计信息的版本文件。
	return out.writeRevision()
}

// tableEntry is one key/tag pair copied by compaction.
// tableEntry 是合并过程中复制的一个键/标签对。
type tableEntry struct{ key, tag []byte }

// collectTableEntries reads a whole table in key order.  The structural
// null-key entry that starts every non-empty root is skipped; the writer
// creates it for the output.
// collectTableEntries 按 key 顺序读取整张表。每个非空根节点开头的
// 结构化空键条目会被跳过；写入器会为输出
// 创建它。
func collectTableEntries(t *Table) ([]tableEntry, error) {
	var out []tableEntry
	c := t.Cursor()
	if err := c.Rewind(); err != nil {
		return nil, err
	}
	for {
		if err := c.Next(); err != nil {
			return nil, err
		}
		if !c.Valid() {
			break
		}
		tag, err := c.Tag()
		if err != nil {
			return nil, err
		}
		key := c.Key()
		if len(key) == 0 {
			continue
		}
		out = append(out, tableEntry{key: append([]byte(nil), key...), tag: tag})
	}
	return out, nil
}

// dbReader abstracts a read-only glass database, directory or single file.
// dbReader 抽象一个只读 glass 数据库，无论是目录还是单文件。
type dbReader struct {
	ver    *Version
	dir    string
	single *SingleFile
}

func openDBReader(path string) (*dbReader, error) {
	if IsSingleFile(path) {
		sf, err := OpenSingleFile(path)
		if err != nil {
			return nil, err
		}
		return &dbReader{ver: sf.Version(), single: sf}, nil
	}
	v, err := ReadVersionFile(path)
	if err != nil {
		return nil, err
	}
	return &dbReader{ver: v, dir: path}, nil
}

func (r *dbReader) table(id int) (*Table, error) {
	if r.single != nil {
		return r.single.Table(id)
	}
	return OpenTable(r.dir, id, r.ver.Roots[id], r.ver.Revision)
}

func (r *dbReader) Close() {
	if r.single != nil {
		_ = r.single.Close()
	}
}

// compactSingleFile writes a single-file database: block 0 is the version
// block, then the six tables one after another with globally unique block
// numbers.  libxapian's compactor carries each table's free list
// first-unused block on to the next table, which is how the table regions
// are packed back to back; we do the same.
// compactSingleFile 写入单文件数据库：块 0 是版本
// 块，然后是按顺序排列的六张表，块号全局唯一。
// libxapian 的合并器会把每张表空闲列表中的
// 首个未使用块传递给下一张表，各表区域就是这样
// 紧密排列的；我们也照此处理。
func compactSingleFile(in *dbReader, dst string, bs int, opts CompactOptions) error {
	v := in.ver
	if abs, err := filepath.Abs(dst); err == nil {
		if srcAbs, err := filepath.Abs(in.pathOrDir()); err == nil && abs == srcAbs {
			return fmt.Errorf("glass: %s: cannot compact a database onto itself", dst)
		}
	}
	full := opts.Level != CompactionStandard
	f, err := os.OpenFile(dst, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
		}
	}()
	out := &Version{
		Revision:  1,
		DocCount:  v.DocCount,
		LastDocID: v.LastDocID,
		DocLenLB:  v.DocLenLB,
		WdfUB:     v.WdfUB,
		DocLenUB:  v.DocLenUB,
		TotalLen:  v.TotalLen,
		SpellUB:   v.SpellUB,
	}
	if opts.KeepUUID {
		out.UUID = v.UUID
	} else if _, err := rand.Read(out.UUID[:]); err != nil {
		return err
	}
	for i := range out.Roots {
		out.Roots[i] = RootInfo{BlockSize: bs, FakeRoot: true, Sequential: true,
			CompressMin: compressMinFor(i)}
	}
	running := uint32(1) // block 0 holds the version block（中文：块 0 存放版本块）
	for id := 0; id < NumTables; id++ {
		t, err := in.table(id)
		if err != nil {
			return err
		}
		entries, err := collectTableEntries(t)
		t.Close()
		if err != nil {
			return err
		}
		if len(entries) == 0 {
			// Empty table: stays a fake root with no blocks, and the next
			// table keeps the same first-unused block.
			// 空表：保持为没有块的伪根节点，下一张表
			// 沿用同一个首个未使用块。
			continue
		}
		fl := &FreeList{FirstUnusedBlock: running}
		root := RootInfo{BlockSize: bs, FakeRoot: true, Sequential: true,
			CompressMin: compressMinFor(id), FreeList: fl.Pack()}
		w, err := newWriterOnFile(f, id, root, 0)
		if err != nil {
			return err
		}
		w.fullCompact = full
		if full {
			w.seqCount = 0
		}
		for _, e := range entries {
			if err := w.Set(e.key, e.tag); err != nil {
				w.Close()
				return err
			}
		}
		ri, _, err := w.Commit(1)
		w.Close()
		if err != nil {
			return err
		}
		out.Roots[id] = ri
		nfl, err := UnpackFreeList(ri.FreeList)
		if err != nil {
			return err
		}
		running = nfl.FirstUnusedBlock
	}
	data := out.Serialise()
	if len(data) > singleFileVersionLen {
		return fmt.Errorf("glass: version block is %d bytes but libxapian reads at most %d",
			len(data), singleFileVersionLen)
	}
	if _, err := f.WriteAt(data, 0); err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < int64(bs) {
		if err := f.Truncate(int64(bs)); err != nil {
			return err
		}
	}
	if err := ioSync(f); err != nil {
		return err
	}
	ok = true
	return f.Close()
}

// pathOrDir returns the path a dbReader was opened from.
// pathOrDir 返回打开 dbReader 时使用的路径。
func (r *dbReader) pathOrDir() string {
	if r.single != nil {
		return r.single.path
	}
	return r.dir
}

// ErrNotGlass reports a path that is not a glass database.
// ErrNotGlass 表示路径不是 glass 数据库。
var ErrNotGlass = errors.New("glass: not a glass database")
