// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_version.cc.
// version file (iamglass) serialisation
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"errors"
	"fmt"
	"os"
)

// Table file names, indexed by table id.
var TableFiles = [NumTables]string{
	"postlist", "docdata", "termlist", "position", "spelling", "synonym",
}

// RootInfo is a table's root block description from the version file.
type RootInfo struct {
	Root        uint32 // block number of the root block (0 with fake roots)
	Level       int    // B-tree level of the root (0 = the root is a leaf)
	NumEntries  uint32
	Sequential  bool // table was written by sequential insertion
	FakeRoot    bool // table is empty; the root block is synthesised
	BlockSize   int
	CompressMin uint32 // minimum tag length worth compressing
	FreeList    []byte // serialised freelist state
}

// Version is the parsed contents of the version file (iamglass).
type Version struct {
	UUID      [16]byte
	Revision  uint32
	Roots     [NumTables]RootInfo
	DocCount  uint32
	LastDocID uint32
	DocLenLB  uint32 // document length lower bound (0 when no documents)
	WdfUB     uint32 // wdf upper bound
	DocLenUB  uint32 // document length upper bound
	OldestCS  uint32 // oldest retained changeset revision
	TotalLen  uint64 // sum of all document lengths
	SpellUB   uint32 // spelling word frequency upper bound
}

// ReadVersion parses a version file image.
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
const CompressMin = 18

// Serialise encodes the version file image.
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
func (v *Version) addDoc(doclen uint32) {
	v.DocCount++
	v.TotalLen += uint64(doclen)
	// min_non_zero: a zero-length document never lowers the bound.
	if v.DocLenLB == 0 || (doclen != 0 && doclen < v.DocLenLB) {
		v.DocLenLB = doclen
	}
	if doclen > v.DocLenUB {
		v.DocLenUB = doclen
	}
}

// checkWdf raises the wdf upper bound (GlassVersion::check_wdf).
func (v *Version) checkWdf(wdf uint32) {
	if wdf > v.WdfUB {
		v.WdfUB = wdf
	}
}

// DefaultBlockSize is glass's default B-tree block size.
const DefaultBlockSize = 8192

// ErrNoVersion is returned when a directory holds no iamglass file.
var ErrNoVersion = errors.New("glass: no iamglass file (not a glass database)")

// ReadVersionFile reads and parses <dir>/iamglass.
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
func (v *Version) deleteDocument(doclen uint64) {
	v.DocCount--
	v.TotalLen -= doclen
	if v.TotalLen == 0 {
		v.DocLenLB = 0
		v.DocLenUB = 0
		v.WdfUB = 0
	}
}
