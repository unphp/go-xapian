// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_changes.cc.
// changesets
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/glass/glass_changes.cc。
// 变更集（changesets）

package glass

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Changesets (glass_changes.cc): a changeset file records the blocks written
// by one commit so a replica at revision N can advance to N+1 without a full
// copy.  Layout:
//
//	"GlassChanges" 0x04 <pack_uint old_rev> <pack_uint new_rev> <0x00>
//	then a sequence of entries:
//	  <table | blocksize<<3> <pack_uint block number> <block bytes>
//	  0xfe <pack_uint new_rev> <pack_uint len> <version file bytes>
//	and a final 0xff.
//
// Files are named changes<old_rev> in the database directory and only kept
// when XAPIAN_MAX_CHANGESETS is set (as in libxapian).
// 变更集（glass_changes.cc）：变更集文件记录一次提交所写入的各个块，
// 使位于修订号 N 的副本可以前进到 N+1，而无需整库复制。布局：
//
//	"GlassChanges" 0x04 <pack_uint old_rev> <pack_uint new_rev> <0x00>
//	随后是一系列条目：
//	  <table | blocksize<<3> <pack_uint block number> <block bytes>
//	  0xfe <pack_uint new_rev> <pack_uint len> <version file bytes>
//	最后是 0xff。
//
// 文件在数据库目录中命名为 changes<old_rev>，
// 且仅在设置 XAPIAN_MAX_CHANGESETS 时才保留（与 libxapian 一致）。

// ChangesMagic starts every changeset file.
// ChangesMagic 是每个变更集文件的开头。
const ChangesMagic = "GlassChanges"

// ChangesVersion is the changeset format version (CHANGES_VERSION).
// ChangesVersion 是变更集格式版本（CHANGES_VERSION）。
const ChangesVersion = 4

// changesetWriter collects the blocks written during one commit.
// changesetWriter 收集一次提交期间写入的各个块。
type changesetWriter struct {
	buf     []byte
	oldRev  uint32
	newRev  uint32
	skipped int
}

// startChangeset opens a changeset for the revision being written.
// startChangeset 为正在写入的修订号打开一个变更集。
func (db *DB) startChangeset() error {
	// GlassChanges::start re-reads XAPIAN_MAX_CHANGESETS every time; a set
	// (even empty) variable overrides the configured retention, an empty
	// value meaning 0.
	// GlassChanges::start 每次都会重新读取 XAPIAN_MAX_CHANGESETS；
	// 该变量一旦设置（即使为空）就覆盖已配置的保留数量，
	// 空值表示 0。
	if p, ok := os.LookupEnv("XAPIAN_MAX_CHANGESETS"); ok {
		n := uint32(0)
		if p != "" {
			var err error
			n, err = parseNonNegative(p)
			if err != nil {
				return fmt.Errorf("glass: InvalidArgumentError: XAPIAN_MAX_CHANGESETS must be a non-negative integer")
			}
		}
		db.maxChangesets = n
	}
	if db.maxChangesets == 0 || db.baseRev == 0 {
		// No changeset for the first revision either (libxapian).
		// 第一个修订号也不生成变更集（与 libxapian 一致）。
		return nil
	}
	cw := &changesetWriter{oldRev: db.baseRev, newRev: db.baseRev + 1}
	cw.buf = append(cw.buf, ChangesMagic...)
	cw.buf = append(cw.buf, ChangesVersion)
	cw.buf = AppendUint(cw.buf, uint64(cw.oldRev))
	cw.buf = AppendUint(cw.buf, uint64(cw.newRev))
	cw.buf = append(cw.buf, 0x00) // safe to apply to a live database（中文：可安全应用到正在使用的数据库）
	db.changes = cw
	return nil
}

// parseNonNegative parses a decimal non-negative integer.
// parseNonNegative 解析十进制非负整数。
func parseNonNegative(s string) (uint32, error) {
	if s == "" {
		return 0, errors.New("empty")
	}
	var n uint64
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, errors.New("not a digit")
		}
		n = n*10 + uint64(s[i]-'0')
		if n > 0xffffffff {
			return 0, errors.New("overflow")
		}
	}
	return uint32(n), nil
}

// recordBlock notes a block written to a table during the commit.
// recordBlock 记录一次提交期间写入某个表的块。
func (db *DB) recordBlock(tableID int, blockNumber uint32, block []byte) {
	if db.changes == nil {
		return
	}
	v := 0
	for bs := 2048; bs < len(block); bs <<= 1 {
		v++
	}
	db.changes.buf = append(db.changes.buf, byte(tableID|v<<3))
	db.changes.buf = AppendUint(db.changes.buf, uint64(blockNumber))
	db.changes.buf = append(db.changes.buf, block...)
}

// recordVersion notes the new version file.
// recordVersion 记录新的版本文件。
func (db *DB) recordVersion(rev uint32, data []byte) {
	if db.changes == nil {
		return
	}
	db.changes.buf = append(db.changes.buf, 0xfe)
	db.changes.buf = AppendUint(db.changes.buf, uint64(rev))
	db.changes.buf = AppendUint(db.changes.buf, uint64(len(data)))
	db.changes.buf = append(db.changes.buf, data...)
}

// finishChangeset writes the changeset file and prunes old ones.
// finishChangeset 写出变更集文件并清理旧文件。
func (db *DB) finishChangeset() error {
	cw := db.changes
	db.changes = nil
	if cw == nil || len(cw.buf) == 0 {
		return nil
	}
	cw.buf = append(cw.buf, 0xff)
	path := filepath.Join(db.dir, fmt.Sprintf("changes%d", cw.oldRev))
	tmp := path + "tmp"
	if err := os.WriteFile(tmp, cw.buf, 0o644); err != nil {
		return err
	}
	if f, err := os.Open(tmp); err == nil {
		if err := ioSync(f); err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
		f.Close()
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	// Keep only maxChangesets most recent files.
	// 只保留最新的 maxChangesets 个文件。
	if cw.newRev > db.maxChangesets {
		stop := cw.newRev - db.maxChangesets
		for db.oldestChangeset < stop {
			os.Remove(filepath.Join(db.dir, fmt.Sprintf("changes%d", db.oldestChangeset)))
			db.oldestChangeset++
		}
	}
	db.version.OldestCS = db.oldestChangeset
	return nil
}

// Changeset is a parsed changeset file.
// Changeset 是解析后的变更集文件。
type Changeset struct {
	StartRev, EndRev uint32
	// Entries in file order.  Block entries carry the table, block number and
	// bytes; the version entry (if any) carries the version file image.
	// 按文件中的顺序排列的条目。块条目携带表、块编号和字节；
	// 版本条目（如果有）携带版本文件的映像。
	Entries []ChangesetEntry
}

// ChangesetEntry is one record of a changeset.
// ChangesetEntry 是变更集的一条记录。
type ChangesetEntry struct {
	Table     int // -1 for the version-file entry（中文：-1 表示版本文件条目）
	Block     uint32
	Data      []byte
	IsVersion bool
}

// ErrBadChangeset reports a malformed changeset.
// ErrBadChangeset 表示变更集格式错误。
var ErrBadChangeset = errors.New("glass: bad changeset")

// ErrChangesetRevision marks a changeset whose start revision does not match
// the database (libxapian's NetworkError "Changeset supplied is for wrong
// revision number").
// ErrChangesetRevision 标记起始修订号与数据库不匹配的变更集
// （libxapian 的 NetworkError "Changeset supplied is for wrong revision number"）。
var ErrChangesetRevision = errors.New("glass: changeset is for wrong revision")

// ReadChangeset parses a changeset file image.
// ReadChangeset 解析变更集文件的映像。
func ReadChangeset(data []byte) (*Changeset, error) {
	if len(data) < len(ChangesMagic)+1 {
		return nil, fmt.Errorf("%w: too short", ErrBadChangeset)
	}
	if string(data[:len(ChangesMagic)]) != ChangesMagic {
		return nil, fmt.Errorf("%w: magic", ErrBadChangeset)
	}
	r := NewReader(data[len(ChangesMagic):])
	if r.Byte() != ChangesVersion {
		return nil, fmt.Errorf("%w: version", ErrBadChangeset)
	}
	cs := &Changeset{}
	cs.StartRev = uint32(r.Uint())
	cs.EndRev = uint32(r.Uint())
	flag := r.Byte()
	if r.Err() != nil || cs.EndRev <= cs.StartRev || flag != 0 {
		return nil, fmt.Errorf("%w: header", ErrBadChangeset)
	}
	for {
		op := r.Byte()
		if r.Err() != nil {
			return nil, fmt.Errorf("%w: truncated", ErrBadChangeset)
		}
		if op == 0xff {
			if r.Pos() != r.Len() {
				return nil, fmt.Errorf("%w: junk at end", ErrBadChangeset)
			}
			return cs, nil
		}
		if op == 0xfe {
			rev := uint32(r.Uint())
			n := int(r.Uint())
			body := r.Bytes(n)
			if r.Err() != nil || rev != cs.EndRev {
				return nil, fmt.Errorf("%w: version entry", ErrBadChangeset)
			}
			cs.Entries = append(cs.Entries, ChangesetEntry{Table: -1, Data: body, IsVersion: true})
			continue
		}
		table := int(op & 0x07)
		v := int(op >> 3)
		if table >= NumTables || v > 5 {
			return nil, fmt.Errorf("%w: block header", ErrBadChangeset)
		}
		blockNumber := uint32(r.Uint())
		block := r.Bytes(2048 << v)
		if r.Err() != nil {
			return nil, fmt.Errorf("%w: block data", ErrBadChangeset)
		}
		cs.Entries = append(cs.Entries, ChangesetEntry{Table: table, Block: blockNumber, Data: block})
	}
}

// ApplyChangeset applies a changeset to the glass database in dir, which must
// be at StartRev.  Blocks are written in place (the replica holds the writer
// lock); the version file is replaced last so the database moves to EndRev
// atomically.
// ApplyChangeset 把变更集应用到 dir 中的 glass 数据库，该数据库必须处于 StartRev。
// 块就地写入（副本持有写者锁）；版本文件最后替换，
// 使数据库原子地前进到 EndRev。
func ApplyChangeset(dir string, cs *Changeset) error {
	return applyChangeset(dir, cs, true)
}

// applyChangeset applies cs.  With checkRevision false the database's
// revision is not compared with the changeset's start revision: libxapian's
// offline apply (valid=false) skips that check because a commit racing a
// whole-database copy can leave the copied version file newer than the
// copy's header revision.  The version entry in the changeset still sets the
// final revision.
// applyChangeset 应用 cs。当 checkRevision 为 false 时，
// 不会把数据库的修订号与变更集的起始修订号比较：
// libxapian 的离线应用（valid=false）会跳过该检查，
// 因为与整库复制并发的提交可能使复制出的版本文件
// 比副本头部的修订号更新。变更集中的版本条目仍会设置最终修订号。
func applyChangeset(dir string, cs *Changeset, checkRevision bool) error {
	lock, err := lockChangesetDir(dir)
	if err != nil {
		return err
	}
	defer releaseChangesetDir(lock)
	v, err := ReadVersionFile(dir)
	if err != nil {
		return err
	}
	if checkRevision && v.Revision != cs.StartRev {
		return fmt.Errorf("%w: changeset is for revision %d but database is at %d", ErrChangesetRevision, cs.StartRev, v.Revision)
	}
	files := [NumTables]*os.File{}
	defer func() {
		for _, f := range files {
			if f != nil {
				f.Close()
			}
		}
	}()
	for _, e := range cs.Entries {
		if e.IsVersion {
			for _, f := range files {
				if f != nil {
					if err := ioSync(f); err != nil {
						return err
					}
				}
			}
			tmp := filepath.Join(dir, "v.rtmp")
			if err := os.WriteFile(tmp, e.Data, 0o644); err != nil {
				return err
			}
			if err := os.Rename(tmp, filepath.Join(dir, "iamglass")); err != nil {
				return err
			}
			continue
		}
		f := files[e.Table]
		if f == nil {
			f, err = os.OpenFile(filepath.Join(dir, TableFiles[e.Table]+".glass"), os.O_WRONLY|os.O_CREATE, 0o644)
			if err != nil {
				return err
			}
			files[e.Table] = f
		}
		if _, err := f.WriteAt(e.Data, int64(e.Block)*int64(len(e.Data))); err != nil {
			return err
		}
	}
	return nil
}

// lockChangesetDir takes the replica writer lock (libxapian's FlintLock in
// GlassDatabaseReplicator).
// lockChangesetDir 获取副本的写者锁（libxapian 中
// GlassDatabaseReplicator 的 FlintLock）。
func lockChangesetDir(dir string) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, "flintlock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := flockExclusive(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("glass: %s: DatabaseLockError: database is locked by another writer", dir)
	}
	return f, nil
}

func releaseChangesetDir(f *os.File) {
	if f != nil {
		flockRelease(f)
		f.Close()
	}
}

func readChangesetUint(r *bufio.Reader) (uint64, error) {
	var v uint64
	for shift := uint(0); ; shift += 7 {
		if shift >= 64 {
			return 0, fmt.Errorf("%w: varint overflow", ErrBadChangeset)
		}
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint64(b&0x7f) << shift
		if b&0x80 == 0 {
			return v, nil
		}
	}
}

// changesetTruncated turns an unexpected EOF into a malformed-changeset
// error; other read errors (network timeouts etc) propagate unchanged.
// changesetTruncated 把意外的 EOF 转换为变更集格式错误；
// 其他读取错误（网络超时等）原样传播。
func changesetTruncated(err error, what string) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return fmt.Errorf("%w: truncated %s", ErrBadChangeset, what)
	}
	return err
}

func readChangesetFull(r *bufio.Reader, buf []byte, what string) error {
	if _, err := io.ReadFull(r, buf); err != nil {
		return changesetTruncated(err, what)
	}
	return nil
}

// readChangesetHeaderFromFile reads only the header of a changeset file
// (magic, version, start/end revisions and flag), leaving the body unread and
// the file offset untouched (libxapian's get_changeset_revisions).
// readChangesetHeaderFromFile 只读取变更集文件的头部
// （魔数、版本、起始/结束修订号和标志），不读取正文，
// 也不改变文件偏移（libxapian 的 get_changeset_revisions）。
func readChangesetHeaderFromFile(f *os.File) (start, end uint32, err error) {
	var buf [64]byte
	n, rerr := f.ReadAt(buf[:], 0)
	if rerr != nil && rerr != io.EOF {
		return 0, 0, rerr
	}
	data := buf[:n]
	if len(data) < len(ChangesMagic) || string(data[:len(ChangesMagic)]) != ChangesMagic {
		return 0, 0, fmt.Errorf("%w: magic", ErrBadChangeset)
	}
	r := NewReader(data[len(ChangesMagic):])
	if r.Byte() != ChangesVersion {
		return 0, 0, fmt.Errorf("%w: version", ErrBadChangeset)
	}
	start64 := r.Uint()
	if r.Err() != nil || start64 > 0xffffffff {
		return 0, 0, fmt.Errorf("%w: Couldn't read a valid start revision from changeset", ErrBadChangeset)
	}
	end64 := r.Uint()
	if r.Err() != nil || end64 > 0xffffffff {
		return 0, 0, fmt.Errorf("%w: Couldn't read a valid end revision from changeset", ErrBadChangeset)
	}
	if end64 <= start64 {
		return 0, 0, fmt.Errorf("%w: Changeset start revision is not less than end revision", ErrBadChangeset)
	}
	// get_changeset_revisions does not look at the changeset type flag.
	// get_changeset_revisions 不查看变更集的类型标志。
	return uint32(start64), uint32(end64), nil
}

// applyChangesetFromReader applies a changeset read from a stream as it
// arrives (GlassDatabaseReplicator::apply_changeset_from_conn): block data is
// written straight to the table files instead of being buffered whole.  It
// returns the changeset's end revision.  With checkRevision false the
// database's revision is not compared with the start revision (libxapian's
// offline copy path).
// applyChangesetFromReader 在从流中读入变更集时逐步应用
// （GlassDatabaseReplicator::apply_changeset_from_conn）：
// 块数据直接写入表文件，而不是整体缓冲。它返回变更集的结束修订号。
// 当 checkRevision 为 false 时，不把数据库的修订号与起始修订号比较
// （libxapian 的离线复制路径）。
func applyChangesetFromReader(dir string, r io.Reader, checkRevision bool) (uint32, error) {
	lock, err := lockChangesetDir(dir)
	if err != nil {
		return 0, err
	}
	defer releaseChangesetDir(lock)

	br := bufio.NewReaderSize(r, 64*1024)
	magic := make([]byte, len(ChangesMagic))
	if err := readChangesetFull(br, magic, "magic"); err != nil {
		return 0, err
	}
	if string(magic) != ChangesMagic {
		return 0, fmt.Errorf("%w: magic", ErrBadChangeset)
	}
	ver, err := br.ReadByte()
	if err != nil {
		return 0, changesetTruncated(err, "version")
	}
	if ver != ChangesVersion {
		return 0, fmt.Errorf("%w: version", ErrBadChangeset)
	}
	start, err := readChangesetUint(br)
	if err != nil {
		return 0, changesetTruncated(err, "start revision")
	}
	end, err := readChangesetUint(br)
	if err != nil {
		return 0, changesetTruncated(err, "end revision")
	}
	flag, err := br.ReadByte()
	if err != nil {
		return 0, changesetTruncated(err, "changeset type")
	}
	// libxapian rejects any changes_type != 0 (a "dangerous" changeset
	// cannot be applied to a live database).
	// libxapian 拒绝任何 changes_type != 0 的变更集
	// （"危险"变更集不能应用到正在使用的数据库）。
	if end <= start || flag != 0 {
		return 0, fmt.Errorf("%w: header", ErrBadChangeset)
	}
	if checkRevision {
		v, err := ReadVersionFile(dir)
		if err != nil {
			return 0, err
		}
		if v.Revision != uint32(start) {
			return 0, fmt.Errorf("%w: changeset is for revision %d but database is at %d",
				ErrChangesetRevision, start, v.Revision)
		}
	}
	files := [NumTables]*os.File{}
	defer func() {
		for _, f := range files {
			if f != nil {
				f.Close()
			}
		}
	}()
	blockBuf := make([]byte, 65536)
	for {
		op, err := br.ReadByte()
		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return 0, fmt.Errorf("%w: truncated", ErrBadChangeset)
			}
			return 0, err
		}
		if op == 0xff {
			if _, err := br.ReadByte(); err != io.EOF {
				if err == nil {
					return 0, fmt.Errorf("%w: junk at end", ErrBadChangeset)
				}
				return 0, err
			}
			for _, f := range files {
				if f != nil {
					if err := ioSync(f); err != nil {
						return 0, err
					}
				}
			}
			return uint32(end), nil
		}
		if op == 0xfe {
			_, err = readChangesetUint(br) // rev is unpacked but not checked (libxapian)（中文：rev 被解包但不检查（libxapian））
			if err != nil {
				return 0, changesetTruncated(err, "version entry")
			}
			size, err := readChangesetUint(br)
			if err != nil {
				return 0, changesetTruncated(err, "version size")
			}
			// libxapian's network apply unpacks rev but does not compare it
			// with the changeset's end revision (only GlassChanges::check
			// does, for files on disk).
			// libxapian 的网络应用会解包 rev，但不将其与变更集的结束修订号比较
			// （只有磁盘文件上的 GlassChanges::check 会这样比较）。
			if size > 1<<30 {
				return 0, fmt.Errorf("%w: Invalid version file size in changeset", ErrBadChangeset)
			}
			for _, f := range files {
				if f != nil {
					if err := ioSync(f); err != nil {
						return 0, err
					}
				}
			}
			tmp := filepath.Join(dir, "v.rtmp")
			f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
			if err != nil {
				return 0, err
			}
			if _, err := io.CopyN(f, br, int64(size)); err != nil {
				f.Close()
				os.Remove(tmp)
				return 0, changesetTruncated(err, "version data")
			}
			if err := ioSync(f); err != nil {
				f.Close()
				os.Remove(tmp)
				return 0, err
			}
			if err := f.Close(); err != nil {
				os.Remove(tmp)
				return 0, err
			}
			if err := os.Rename(tmp, filepath.Join(dir, "iamglass")); err != nil {
				os.Remove(tmp)
				return 0, err
			}
			continue
		}
		table := int(op & 0x07)
		v := int((op >> 3) & 0x0f)
		if table >= NumTables || v > 5 {
			return 0, fmt.Errorf("%w: block header", ErrBadChangeset)
		}
		bs := 2048 << v
		blockNumber, err := readChangesetUint(br)
		if err != nil {
			return 0, changesetTruncated(err, "block number")
		}
		if err := readChangesetFull(br, blockBuf[:bs], "block data"); err != nil {
			return 0, err
		}
		f := files[table]
		if f == nil {
			f, err = os.OpenFile(filepath.Join(dir, TableFiles[table]+".glass"),
				os.O_WRONLY|os.O_CREATE, 0o644)
			if err != nil {
				return 0, err
			}
			files[table] = f
		}
		if _, err := f.WriteAt(blockBuf[:bs], int64(blockNumber)*int64(bs)); err != nil {
			return 0, err
		}
	}
}
