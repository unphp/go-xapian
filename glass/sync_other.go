// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// io_sync's fallback where fdatasync() is unavailable: fsync()
// (common/io_utils.h).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// io_sync 在 fdatasync() 不可用时的回退：fsync()
// （common/io_utils.h）。

//go:build !linux

package glass

import "os"

func ioSync(f *os.File) error { return f.Sync() }
