// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// tableFD where the pread(2) fast path is not available: os.File.ReadAt.
// tableFD 在 pread(2) 快速路径不可用时的实现：使用 os.File.ReadAt。
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package glass

import "os"

type tableFD struct {
	f *os.File
}

func newTableFD(f *os.File) tableFD { return tableFD{f: f} }

func (t tableFD) preadAt(buf []byte, off int64) error {
	_, err := t.f.ReadAt(buf, off)
	return err
}
