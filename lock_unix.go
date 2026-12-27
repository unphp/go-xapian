//go:build !windows

// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"errors"
	"os"
	"syscall"
)

// errLockWouldBlock reports a non-blocking lock acquisition that found the
// file already locked (another writer holds it).
var errLockWouldBlock = errors.New("lock would block")

// flockExclusive takes an advisory, non-blocking exclusive lock on f.  It is
// held until flockRelease/f.Close; concurrent writers therefore serialise.
func flockExclusive(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return errLockWouldBlock
		}
		return err
	}
	return nil
}

// flockSharedTry attempts a non-blocking shared lock.  held reports whether the
// lock was taken; a false with nil error means "busy — continue without it"
// (the on-disk format stays consistent via atomic meta publication); any hard
// I/O failure is returned as err.
func flockSharedTry(f *os.File) (held bool, err error) {
	switch e := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); {
	case e == nil:
		return true, nil
	case errors.Is(e, syscall.EWOULDBLOCK), errors.Is(e, syscall.EAGAIN):
		return false, nil
	default:
		return false, e
	}
}

// flockRelease drops the lock and closes the file.
func flockRelease(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
