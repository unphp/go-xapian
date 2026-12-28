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
// errLockWouldBlock 表示非阻塞方式获取锁时发现文件已被锁定（另一个写者持有该锁）。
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
// winOverlapped 对应 Win32 的 OVERLAPPED 结构（本包的同步用法中所有字段均为零）。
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
// flockExclusive 通过 LockFileEx 对整文件加非阻塞的独占字节范围锁。Windows 没有
// 等价的共享/独占 flock，因此读侧的协调改为依赖格式的原子元数据切换和不可变
// 段（见 loadExisting）。
func flockExclusive(f *os.File) error {
	var o winOverlapped
	r1, _, _ := procLockFileEx.Call(
		uintptr(f.Fd()),
		uintptr(lockfileFailImmediately|lockfileExclusiveLock),
		0,
		^uintptr(0), 0, // lock from current offset to EOF+ (max range)（中文：从当前偏移量锁定到 EOF+（最大范围））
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
// flockSharedTry 在 Windows 上是空操作：不需要共享读锁，因为 gx.meta 原子切换，
// 且它引用的每个代/增量文件在写入后都不可变。
func flockSharedTry(f *os.File) (held bool, err error) { return false, nil }

// flockRelease drops the lock and closes the file.
// flockRelease 释放锁并关闭文件。
func flockRelease(f *os.File) {
	if f == nil {
		return
	}
	var o winOverlapped
	procUnlockFileEx.Call(uintptr(f.Fd()), 0, ^uintptr(0), 0, uintptr(unsafe.Pointer(&o)))
	_ = f.Close()
}
