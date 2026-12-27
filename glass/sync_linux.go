// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/io_utils.h io_sync — prefer
// fdatasync() over fsync(), as the former avoids updating the access time
// (and, on journaling file systems, flushing the metadata journal).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

//go:build linux

package glass

import (
	"os"
	"syscall"
)

// ioSync flushes a file's data to disk (io_sync(fd, flags) without
// DB_NO_SYNC / DB_FULL_SYNC).
func ioSync(f *os.File) error { return syscall.Fdatasync(int(f.Fd())) }
