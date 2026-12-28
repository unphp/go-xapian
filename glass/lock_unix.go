//go:build !windows

// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: backends/flint_lock.cc.
// writer lock
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：backends/flint_lock.cc。
// 写者锁

package glass

import (
	"os"
	"syscall"
)

// flockExclusive takes an exclusive advisory lock on f (blocking).
// flockExclusive takes the writer lock without waiting, like libxapian's
// FlintLock (LOCK_EX|LOCK_NB): a concurrent writer gets EWOULDBLOCK, which
// the caller reports as DatabaseLockError, instead of blocking the process
// (the wire server opens writable handles on behalf of clients).
// flockExclusive 对 f 获取独占建议锁（阻塞式）。
// flockExclusive 像 libxapian 的 FlintLock 一样以不等待的方式获取写者锁
// （LOCK_EX|LOCK_NB）：并发写者会得到 EWOULDBLOCK，调用方将其报告为
// DatabaseLockError，而不是阻塞进程（wire 服务器会代表客户端打开可写句柄）。
func flockExclusive(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == syscall.EWOULDBLOCK {
			return syscall.EWOULDBLOCK
		}
		if err != syscall.EINTR {
			return err
		}
	}
}

// flockRelease releases the advisory lock on f.
// flockRelease 释放 f 上的建议锁。
func flockRelease(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// flockShared takes a shared advisory lock on f (blocking).
// flockShared 对 f 获取共享建议锁（阻塞式）。
func flockShared(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
		if err != syscall.EINTR {
			return err
		}
	}
}
