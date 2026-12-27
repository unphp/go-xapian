// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_compact.cc.
// database compaction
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
type CompactionLevel int

const (
	// CompactionStandard rebuilds each table (the default; frees all blocks
	// that earlier revisions left behind).
	CompactionStandard CompactionLevel = iota
	// CompactionFull additionally fills every block as tightly as the format
	// allows (Xapian::Compactor::FULL).
	CompactionFull
	// CompactionFuller is accepted for compatibility and behaves like Full
	// (Xapian::Compactor::FULLER).
	CompactionFuller
)

// CompactOptions configures Compact.
type CompactOptions struct {
	// BlockSize is the output block size (2048..65536, power of two); 0 keeps
	// the source's block size.
	BlockSize int
	// Level selects the compaction level.
	Level CompactionLevel
	// KeepUUID preserves the source database's UUID instead of generating a
	// new one.  libxapian always generates a new UUID; keeping it is only
	// safe when the compacted copy replaces the original, because replicas
	// identify their master by UUID.
	KeepUUID bool
	// SingleFile writes a single-file database (Xapian: DBCOMPACT_SINGLE_FILE,
	// xapian-compact --single-file) to dst instead of a directory.  The
	// result is block 0 = the version block followed by all tables, and is
	// read-only: open it with OpenSingleFile (or libxapian's Database).
	// A destination file is created or overwritten, as with xapian-compact.
	SingleFile bool
}

// Compact writes a compacted copy of the glass database src to dst (a
// directory, or a file when opts.SingleFile is set; a directory database is
// only written to a new path).  src may be a directory database or a
// single-file one and is opened read-only; dst ends up at revision 1 with
// the same documents, terms, values, spelling, synonyms and metadata as src
// at its current revision.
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
	return out.writeRevision()
}

// tableEntry is one key/tag pair copied by compaction.
type tableEntry struct{ key, tag []byte }

// collectTableEntries reads a whole table in key order.  The structural
// null-key entry that starts every non-empty root is skipped; the writer
// creates it for the output.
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
	running := uint32(1) // block 0 holds the version block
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
func (r *dbReader) pathOrDir() string {
	if r.single != nil {
		return r.single.path
	}
	return r.dir
}

// ErrNotGlass reports a path that is not a glass database.
var ErrNotGlass = errors.New("glass: not a glass database")
