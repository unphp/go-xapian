// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_database.cc (single-file), glass_version.cc.
// single-file glass databases
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
//
// 移植自 xapian-core 2.2.1：backends/glass/glass_database.cc（单文件部分）、glass_version.cc。
// 单文件 glass 数据库。

package glass

import (
	"errors"
	"fmt"
	"io"
	"os"
)

// Single-file glass databases
//
// libxapian can collapse a whole database into one file
// (Xapian::DBCOMPACT_SINGLE_FILE, xapian-compact --single-file).  The file
// is block 0 = the version file (padded with zeroes), followed by the six
// tables whose block numbers are global to the file: block n lives at
// n*blockSize.  Unlike a directory database it is read-only: libxapian
// refuses to open such a database writable (a regular file is interpreted as
// a stub file there), and the replication protocol cannot serve one either
// because it sends per-table files by name.
//
// The container was introduced for distributing read-only databases as one
// file (copy, ship, mount ro).  A directory database can be converted back
// and forth with Compact (a single-file source is accepted too).
//
// 单文件 glass 数据库
//
// libxapian 可以把整个数据库合并成一个文件
// （Xapian::DBCOMPACT_SINGLE_FILE，xapian-compact --single-file）。
// 文件中块 0 是版本文件（用零填充），随后是六张表，
// 各表的块号在整个文件中是全局的：块 n 位于 n*blockSize。
// 与目录数据库不同，它是只读的：libxapian 拒绝以可写方式
// 打开这类数据库（在那里普通文件会被当作桩文件处理），
// 复制协议也无法提供它，因为复制协议按名称发送各表的文件。
//
// 引入该容器是为了把只读数据库作为单个文件分发
// （复制、传输、只读挂载）。目录数据库可以用 Compact
// 双向转换（也接受单文件作为源）。

// singleFileVersionLen is how much of the file libxapian reads to parse the
// version block: it uses a 256-byte buffer starting at the table file's
// offset.  Version data of a database we write always fits.
//
// singleFileVersionLen 是 libxapian 解析版本块时从文件中读取的字节数：
// 它从表文件的偏移处开始使用一个 256 字节的缓冲区。
// 我们写入的数据库的版本数据总能放得下。
const singleFileVersionLen = 256

// ErrNotSingleFile reports that a path is not a single-file glass database.
//
// ErrNotSingleFile 表示某个路径不是单文件 glass 数据库。
var ErrNotSingleFile = errors.New("glass: not a single-file glass database")

// IsSingleFile reports whether path is a regular file starting with the
// glass version magic (the header libxapian's test_if_single_file_db looks
// for).  It does not validate the rest of the file.
//
// IsSingleFile 报告 path 是否为以 glass 版本魔数为开头的普通文件
// （即 libxapian 的 test_if_single_file_db 所查找的头部）。
// 它不校验文件的其余部分。
func IsSingleFile(path string) bool {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() < int64(len(Magic)) {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [14]byte
	if _, err := io.ReadFull(f, hdr[:len(Magic)]); err != nil {
		return false
	}
	return string(hdr[:len(Magic)]) == string(Magic)
}

// SingleFile is a read-only handle on a single-file glass database.
//
// SingleFile 是单文件 glass 数据库的只读句柄。
type SingleFile struct {
	path string
	f    *os.File
	ver  *Version
}

// OpenSingleFile opens a single-file glass database (a file produced by
// libxapian's xapian-compact --single-file or by Compact with
// CompactOptions.SingleFile).
//
// OpenSingleFile 打开一个单文件 glass 数据库（该文件由
// libxapian 的 xapian-compact --single-file 生成，或由 Compact 使用
// CompactOptions.SingleFile 生成）。
func OpenSingleFile(path string) (*SingleFile, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, ErrNotSingleFile
	}
	s := &SingleFile{path: path, f: f}
	v, err := s.ReadVersion()
	if err != nil {
		f.Close()
		return nil, err
	}
	s.ver = v
	return s, nil
}

// Path returns the file path.
//
// Path 返回文件路径。
func (s *SingleFile) Path() string { return s.path }

// Version returns the version block parsed when the file was opened (or last
// reloaded with ReloadVersion).
//
// Version 返回打开文件时（或最近一次调用 ReloadVersion 重新加载时）
// 解析得到的版本块。
func (s *SingleFile) Version() *Version { return s.ver }

// ReadVersion parses the version block (block 0) from the file.  Like
// libxapian, it reads at most 256 bytes; the rest of the block is padding.
//
// ReadVersion 从文件中解析版本块（块 0）。与 libxapian 一样，
// 它最多读取 256 字节；块中其余部分为填充。
func (s *SingleFile) ReadVersion() (*Version, error) {
	var buf [singleFileVersionLen]byte
	n, err := s.f.ReadAt(buf[:], 0)
	if err != nil && err != io.EOF && n < len(Magic) {
		return nil, err
	}
	if n < len(Magic)+2 {
		return nil, fmt.Errorf("%w: single-file database too short", ErrCorrupt)
	}
	return ReadVersion(buf[:n])
}

// ReloadVersion re-reads the version block and returns whether the database
// changed since the handle was opened.
//
// ReloadVersion 重新读取版本块，并返回自句柄打开以来数据库
// 是否发生了变化。
func (s *SingleFile) ReloadVersion() (bool, error) {
	v, err := s.ReadVersion()
	if err != nil {
		return false, err
	}
	changed := v.Revision != s.ver.Revision || v.UUID != s.ver.UUID
	s.ver = v
	return changed, nil
}

// Table opens one table of the database.  All tables share the file; Close
// on a table leaves it open.
//
// Table 打开数据库中的一张表。所有表共享该文件；
// 在表上调用 Close 不会关闭这个共享文件。
func (s *SingleFile) Table(tableID int) (*Table, error) {
	if tableID < 0 || tableID >= NumTables {
		return nil, fmt.Errorf("glass: bad table id %d", tableID)
	}
	return OpenTableFromFile(s.f, tableID, s.ver.Roots[tableID], s.ver.Revision)
}

// Close releases the file handle.
//
// Close 释放文件句柄。
func (s *SingleFile) Close() error {
	if s.f != nil {
		return s.f.Close()
	}
	return nil
}
