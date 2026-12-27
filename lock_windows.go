//go:build windows

// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"os"
	"syscall"
	"unsafe"
)

// errLockWouldBlock reports a non-blocking lock acquisition that found the
// file already locked (another writer holds it).
var errLockWouldBlock = syscall.EBUSY

const (
	lockfileFailImmediately = 0x00000001
	lockfileExclusiveLock   = 0x00000002
)

var (
	modkernel32      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = modkernel32.NewProc("LockFileEx")
	procUnlockFileEx = modkernel32.NewProc("UnlockFileEx")
)

// winOverlapped mirrors the Win32 OVERLAPPED structure (all zero for our
// synchronous use).
type winOverlapped struct {
	Internal     uintptr
	InternalHigh uintptr
	Offset       uint32
	OffsetHigh   uint32
	HEvent       syscall.Handle
}

// flockExclusive takes a non-blocking exclusive byte-range lock covering the
// whole file via LockFileEx.  Windows has no shared/exclusive flock equivalent,
// so reader-side coordination relies on the format's atomic metadata swap and
// immutable segments instead (see loadExisting).
func flockExclusive(f *os.File) error {
	var o winOverlapped
	r1, _, _ := procLockFileEx.Call(
		uintptr(f.Fd()),
		uintptr(lockfileFailImmediately|lockfileExclusiveLock),
		0,
		^uintptr(0), 0, // lock from current offset to EOF+ (max range)
		uintptr(unsafe.Pointer(&o)),
	)
	if r1 == 0 {
		return errLockWouldBlock
	}
	return nil
}

// flockSharedTry is a no-op on Windows: shared reader locks are unnecessary
// because gx.meta swaps atomically and every generation/delta file it references
// is immutable once written.
func flockSharedTry(f *os.File) (held bool, err error) { return false, nil }

// flockRelease drops the lock and closes the file.
func flockRelease(f *os.File) {
	if f == nil {
		return
	}
	var o winOverlapped
	procUnlockFileEx.Call(uintptr(f.Fd()), 0, ^uintptr(0), 0, uintptr(unsafe.Pointer(&o)))
	_ = f.Close()
}
