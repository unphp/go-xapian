// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// io_read_block's pread(2) for the cursor block reads.  os.File.ReadAt adds
// the internal/poll layer (a mutex and validity checks) on top of the
// syscall; a table's file is a plain regular file, so the descriptor is
// taken once and the pread made directly, as libxapian does.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// io_read_block 的游标块读取使用 pread(2)。os.File.ReadAt 会在系统调用之上
// 增加 internal/poll 层（互斥锁和有效性检查）；表的文件是普通常规文件，
// 因此像 libxapian 那样只取一次文件描述符，直接调用 pread。

//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package glass

import (
	"os"
	"syscall"
)

// tableFD is the file descriptor table reads go through.
// tableFD 是表读取所用的文件描述符。
type tableFD struct {
	f  *os.File
	fd int
}

func newTableFD(f *os.File) tableFD { return tableFD{f: f, fd: int(f.Fd())} }

// preadAt reads exactly len(buf) bytes at off (a short read is an error,
// like io_read_block's "EOF reading block").
// preadAt 从 off 处读取恰好 len(buf) 字节（短读即错误，与 io_read_block 的
// "EOF reading block" 一致）。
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
