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
// errLockWouldBlock 报告非阻塞加锁时发现文件已被锁定（另一个写者持有锁）。
var errLockWouldBlock = errors.New("lock would block")

// flockExclusive takes an advisory, non-blocking exclusive lock on f.  It is
// held until flockRelease/f.Close; concurrent writers therefore serialise.
// flockExclusive 对 f 加建议性的非阻塞独占锁。该锁一直持有到
// flockRelease/f.Close 为止；因此并发的写者之间会串行执行。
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
// flockSharedTry 尝试获取非阻塞共享锁。held 报告是否成功取得锁；
// 返回 false 且 err 为 nil 表示“正忙——不加锁继续”
// （磁盘格式通过原子发布 meta 保持一致）；任何硬 I/O 失败都作为 err 返回。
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
// flockRelease 释放锁并关闭文件。
func flockRelease(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
