// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"errors"
	"fmt"
)

// ErrClosed is returned by methods on a handle that has already been closed.
// ErrClosed 由已关闭句柄上的方法返回。
var ErrClosed = errors.New("xapian: handle is closed")

// ErrReadOnly is returned when a write operation targets a read-only handle.
// ErrReadOnly 在写操作作用于只读句柄时返回。
var ErrReadOnly = errors.New("xapian: database handle is not writable")

// XapianError mirrors the error type/message pairs thrown by libxapian so that
// callers can keep using IsTypeError with the same subtype names.  Type carries
// the exception class name (e.g. "DatabaseNotFoundError", "InvalidArgumentError"),
// Msg its human-readable description.
// XapianError 对应 libxapian 抛出的错误类型/消息对，以便调用方
// 可以继续使用相同子类型名调用 IsTypeError。Type 保存异常类名
// （例如 "DatabaseNotFoundError"、"InvalidArgumentError"），
// Msg 是其人类可读描述。
type XapianError struct {
	Type string
	Msg  string
}

func (e *XapianError) Error() string { return "xapian: " + e.Type + ": " + e.Msg }

func newError(errType, format string, args ...any) error {
	return &XapianError{Type: errType, Msg: fmt.Sprintf(format, args...)}
}

// IsTypeError reports whether err is a *XapianError whose Type equals subtype.
// IsTypeError 报告 err 是否为 *XapianError 且其 Type 等于 subtype。
func IsTypeError(err error, subtype string) bool {
	var xe *XapianError
	if errors.As(err, &xe) {
		return xe.Type == subtype
	}
	return false
}
