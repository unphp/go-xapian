// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_version.cc.
// version file (iamglass) serialisation
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_version.cc。
// 版本文件（iamglass）的序列化。

package glass

import (
	"errors"
	"fmt"
	"os"
)

// Table file names, indexed by table id.
// 表文件名，按表 id 索引。
var TableFiles = [NumTables]string{
	"postlist", "docdata", "termlist", "position", "spelling", "synonym",
}

// RootInfo is a table's root block description from the version file.
// RootInfo 是版本文件中某张表的根块描述。
type RootInfo struct {
	Root        uint32 // block number of the root block (0 with fake roots)（中文：根块的块号（fake root 时为 0））
	Level       int    // B-tree level of the root (0 = the root is a leaf)（中文：根所在的 B 树层级（0 表示根就是叶子块））
	NumEntries  uint32
	Sequential  bool // table was written by sequential insertion（中文：表由顺序插入写入）
	FakeRoot    bool // table is empty; the root block is synthesised（中文：表为空；根块是合成出来的）
	BlockSize   int
	CompressMin uint32 // minimum tag length worth compressing（中文：值得压缩的最小 tag 长度）
	FreeList    []byte // serialised freelist state（中文：序列化后的空闲列表状态）
}

// Version is the parsed contents of the version file (iamglass).
// Version 是版本文件（iamglass）解析后的内容。
type Version struct {
	UUID      [16]byte
	Revision  uint32
	Roots     [NumTables]RootInfo
	DocCount  uint32
	LastDocID uint32
	DocLenLB  uint32 // document length lower bound (0 when no documents)（中文：文档长度下界（无文档时为 0））
	WdfUB     uint32 // wdf upper bound（中文：wdf 上界）
	DocLenUB  uint32 // document length upper bound（中文：文档长度上界）
	OldestCS  uint32 // oldest retained changeset revision（中文：保留的最旧变更集修订号）
	TotalLen  uint64 // sum of all document lengths（中文：所有文档长度之和）
	SpellUB   uint32 // spelling word frequency upper bound（中文：拼写词频上界）
}

// ReadVersion parses a version file image.
// ReadVersion 解析版本文件镜像。
func ReadVersion(data []byte) (*Version, error) {
	if len(data) < len(Magic)+2 {
		return nil, fmt.Errorf("%w: version file too short", ErrCorrupt)
	}
	for i, b := range Magic {
		if data[i] != b {
			return nil, fmt.Errorf("%w: magic incorrect", ErrCorrupt)
		}
	}
	v := &Version{}
	version := int(data[len(Magic)])<<8 | int(data[len(Magic)+1])
	if version != FormatVersion {
		return nil, fmt.Errorf("glass: database is format version %d but only %d is supported",
			version, FormatVersion)
	}
	r := NewReader(data[len(Magic)+2:])
	uuid := r.Bytes(16)
	if r.Err() != nil {
		return nil, r.Err()
	}
	copy(v.UUID[:], uuid)
	v.Revision = uint32(r.Uint())
	for i := 0; i < NumTables; i++ {
		root := uint32(r.Uint())
		val := r.Uint()
		numEntries := uint32(r.Uint())
		blockShift := r.Uint()
		compressMin := uint32(r.Uint())
		fl := r.Str()
		if r.Err() != nil {
			return nil, r.Err()
		}
		level := int(val >> 2)
		sequential := val&0x02 != 0
		fake := val&0x01 != 0
		blockSize := int(blockShift << 11)
		if blockSize < 2048 || blockSize > 65536 || blockSize&(blockSize-1) != 0 {
			return nil, fmt.Errorf("%w: invalid block size %d", ErrCorrupt, blockSize)
		}
		if compressMin == 4 {
			compressMin = CompressMin
		}
		v.Roots[i] = RootInfo{Root: root, Level: level, NumEntries: numEntries,
			Sequential: sequential, FakeRoot: fake, BlockSize: blockSize,
			CompressMin: compressMin, FreeList: append([]byte(nil), fl...)}
	}
	// Database statistics.
	// 数据库统计信息。
	if r.Pos() == r.Len() {
		return v, nil
	}
	v.DocCount = uint32(r.Uint())
	v.LastDocID = uint32(r.Uint())
	v.DocLenLB = uint32(r.Uint())
	v.WdfUB = uint32(r.Uint())
	ub := uint32(r.Uint())
	v.OldestCS = uint32(r.Uint())
	v.TotalLen = r.Uint()
	v.SpellUB = uint32(r.Uint())
	if r.Err() != nil {
		return nil, r.Err()
	}
	v.LastDocID += v.DocCount
	v.DocLenUB = ub + v.WdfUB
	return v, nil
}

// CompressMin is the shortest tag length glass bothers to zlib-compress.
// CompressMin 是 glass 会进行 zlib 压缩的最短 tag 长度。
const CompressMin = 18

// Serialise encodes the version file image.
// Serialise 编码版本文件镜像。
func (v *Version) Serialise() []byte {
	b := append([]byte(nil), Magic...)
	b = append(b, byte(FormatVersion>>8), byte(FormatVersion&0xff))
	b = append(b, v.UUID[:]...)
	b = AppendUint(b, uint64(v.Revision))
	for _, rt := range v.Roots {
		b = AppendUint(b, uint64(rt.Root))
		val := uint64(rt.Level) << 2
		if rt.Sequential {
			val |= 0x02
		}
		if rt.FakeRoot {
			val |= 0x01
		}
		b = AppendUint(b, val)
		b = AppendUint(b, uint64(rt.NumEntries))
		bs := rt.BlockSize
		if bs == 0 {
			bs = DefaultBlockSize
		}
		b = AppendUint(b, uint64(bs>>11))
		b = AppendUint(b, uint64(rt.CompressMin))
		b = AppendString(b, string(rt.FreeList))
	}
	b = AppendUint(b, uint64(v.DocCount))
	b = AppendUint(b, uint64(v.LastDocID-v.DocCount))
	b = AppendUint(b, uint64(v.DocLenLB))
	b = AppendUint(b, uint64(v.WdfUB))
	b = AppendUint(b, uint64(v.DocLenUB-v.WdfUB))
	b = AppendUint(b, uint64(v.OldestCS))
	b = AppendUint(b, v.TotalLen)
	b = AppendUint(b, uint64(v.SpellUB))
	return b
}

// addDoc folds a document into the statistics like
// GlassVersion::add_document: the lower bound only tightens (ignoring
// zero), the upper bound only loosens.
// addDoc 按 GlassVersion::add_document 的方式把文档并入统计信息：
// 下界只会收紧（忽略 0），上界只会放宽。
func (v *Version) addDoc(doclen uint32) {
	v.DocCount++
	v.TotalLen += uint64(doclen)
	// min_non_zero: a zero-length document never lowers the bound.
	// min_non_zero：零长度文档从不会拉低下界。
	if v.DocLenLB == 0 || (doclen != 0 && doclen < v.DocLenLB) {
		v.DocLenLB = doclen
	}
	if doclen > v.DocLenUB {
		v.DocLenUB = doclen
	}
}

// checkWdf raises the wdf upper bound (GlassVersion::check_wdf).
// checkWdf 抬高 wdf 上界（GlassVersion::check_wdf）。
func (v *Version) checkWdf(wdf uint32) {
	if wdf > v.WdfUB {
		v.WdfUB = wdf
	}
}

// DefaultBlockSize is glass's default B-tree block size.
// DefaultBlockSize 是 glass 的默认 B 树块大小。
const DefaultBlockSize = 8192

// ErrNoVersion is returned when a directory holds no iamglass file.
// 目录中没有 iamglass 文件时返回 ErrNoVersion。
var ErrNoVersion = errors.New("glass: no iamglass file (not a glass database)")

// ReadVersionFile reads and parses <dir>/iamglass.
// ReadVersionFile 读取并解析 <dir>/iamglass。
func ReadVersionFile(dir string) (*Version, error) {
	data, err := os.ReadFile(dir + "/iamglass")
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrNoVersion
		}
		return nil, err
	}
	return ReadVersion(data)
}

// deleteDocument is GlassVersion::delete_document.
// deleteDocument 是 GlassVersion::delete_document。
func (v *Version) deleteDocument(doclen uint64) {
	v.DocCount--
	v.TotalLen -= doclen
	if v.TotalLen == 0 {
		v.DocLenLB = 0
		v.DocLenUB = 0
		v.WdfUB = 0
	}
}
