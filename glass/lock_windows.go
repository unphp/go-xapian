//go:build windows

// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/flint_lock.cc.
// writer lock
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const lockfileExclusiveLock = 0x2

// flockExclusive takes an exclusive lock on the first byte of f, which
// serialises writers because every writer takes the same lock.
func flockExclusive(f *os.File) error {
	ol := new(syscall.Overlapped)
	r, _, err := procLockFileEx.Call(f.Fd(), lockfileExclusiveLock, 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	if r == 0 {
		return err
	}
	return nil
}

// flockRelease releases the lock taken by flockExclusive.
func flockRelease(f *os.File) {
	ol := new(syscall.Overlapped)
	r, _, _ := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	_ = r
}

// flockShared takes a shared lock on f (Windows has no shared LockFileEx
// without the LOCKFILE_FAIL_IMMEDIATELY dance, so serialise exclusively).
func flockShared(f *os.File) error { return flockExclusive(f) }
