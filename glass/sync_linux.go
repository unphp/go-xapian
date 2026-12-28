// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/io_utils.h io_sync — prefer
// fdatasync() over fsync(), as the former avoids updating the access time
// (and, on journaling file systems, flushing the metadata journal).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：common/io_utils.h 的 io_sync —— 优先使用 fdatasync() 而不是 fsync()，因为前者不会更新访问时间（在日志文件系统上也不会刷新元数据日志）。

//go:build linux

package glass

import (
	"os"
	"syscall"
)

// ioSync flushes a file's data to disk (io_sync(fd, flags) without
// DB_NO_SYNC / DB_FULL_SYNC).
// ioSync 把文件数据刷新到磁盘（相当于不带 DB_NO_SYNC / DB_FULL_SYNC 的 io_sync(fd, flags)）。
func ioSync(f *os.File) error { return syscall.Fdatasync(int(f.Fd())) }
