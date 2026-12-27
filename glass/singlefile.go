// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/glass/glass_database.cc (single-file), glass_version.cc.
// single-file glass databases
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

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

// singleFileVersionLen is how much of the file libxapian reads to parse the
// version block: it uses a 256-byte buffer starting at the table file's
// offset.  Version data of a database we write always fits.
const singleFileVersionLen = 256

// ErrNotSingleFile reports that a path is not a single-file glass database.
var ErrNotSingleFile = errors.New("glass: not a single-file glass database")

// IsSingleFile reports whether path is a regular file starting with the
// glass version magic (the header libxapian's test_if_single_file_db looks
// for).  It does not validate the rest of the file.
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
type SingleFile struct {
	path string
	f    *os.File
	ver  *Version
}

// OpenSingleFile opens a single-file glass database (a file produced by
// libxapian's xapian-compact --single-file or by Compact with
// CompactOptions.SingleFile).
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
func (s *SingleFile) Path() string { return s.path }

// Version returns the version block parsed when the file was opened (or last
// reloaded with ReloadVersion).
func (s *SingleFile) Version() *Version { return s.ver }

// ReadVersion parses the version block (block 0) from the file.  Like
// libxapian, it reads at most 256 bytes; the rest of the block is padding.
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
func (s *SingleFile) Table(tableID int) (*Table, error) {
	if tableID < 0 || tableID >= NumTables {
		return nil, fmt.Errorf("glass: bad table id %d", tableID)
	}
	return OpenTableFromFile(s.f, tableID, s.ver.Roots[tableID], s.ver.Revision)
}

// Close releases the file handle.
func (s *SingleFile) Close() error {
	if s.f != nil {
		return s.f.Close()
	}
	return nil
}
