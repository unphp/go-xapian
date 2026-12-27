//go:build !windows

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
)

// flockExclusive takes an exclusive advisory lock on f (blocking).
// flockExclusive takes the writer lock without waiting, like libxapian's
// FlintLock (LOCK_EX|LOCK_NB): a concurrent writer gets EWOULDBLOCK, which
// the caller reports as DatabaseLockError, instead of blocking the process
// (the wire server opens writable handles on behalf of clients).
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
func flockRelease(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
}

// flockShared takes a shared advisory lock on f (blocking).
func flockShared(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH)
		if err != syscall.EINTR {
			return err
		}
	}
}
