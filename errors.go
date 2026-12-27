// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"errors"
	"fmt"
)

// ErrClosed is returned by methods on a handle that has already been closed.
var ErrClosed = errors.New("xapian: handle is closed")

// ErrReadOnly is returned when a write operation targets a read-only handle.
var ErrReadOnly = errors.New("xapian: database handle is not writable")

// XapianError mirrors the error type/message pairs thrown by libxapian so that
// callers can keep using IsTypeError with the same subtype names.  Type carries
// the exception class name (e.g. "DatabaseNotFoundError", "InvalidArgumentError"),
// Msg its human-readable description.
type XapianError struct {
	Type string
	Msg  string
}

func (e *XapianError) Error() string { return "xapian: " + e.Type + ": " + e.Msg }

func newError(errType, format string, args ...any) error {
	return &XapianError{Type: errType, Msg: fmt.Sprintf(format, args...)}
}

// IsTypeError reports whether err is a *XapianError whose Type equals subtype.
func IsTypeError(err error, subtype string) bool {
	var xe *XapianError
	if errors.As(err, &xe) {
		return xe.Type == subtype
	}
	return false
}
