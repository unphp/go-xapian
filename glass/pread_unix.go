// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// io_read_block's pread(2) for the cursor block reads.  os.File.ReadAt adds
// the internal/poll layer (a mutex and validity checks) on top of the
// syscall; a table's file is a plain regular file, so the descriptor is
// taken once and the pread made directly, as libxapian does.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package glass

import (
	"os"
	"syscall"
)

// tableFD is the file descriptor table reads go through.
type tableFD struct {
	f  *os.File
	fd int
}

func newTableFD(f *os.File) tableFD { return tableFD{f: f, fd: int(f.Fd())} }

// preadAt reads exactly len(buf) bytes at off (a short read is an error,
// like io_read_block's "EOF reading block").
func (t tableFD) preadAt(buf []byte, off int64) error {
	n, err := syscall.Pread(t.fd, buf, off)
	if err != nil {
		return err
	}
	if n != len(buf) {
		return syscall.EIO
	}
	return nil
}
