package xapian

/*
#cgo CFLAGS: -I${SRCDIR}
#include "shim.h"
*/
import "C"

import "errors"

// ErrClosed is returned by methods on a handle that has already been closed.
var ErrClosed = errors.New("xapian: handle is closed")

// ErrReadOnly is returned when a write operation targets a read-only handle.
var ErrReadOnly = errors.New("xapian: database handle is not writable")

// XapianError wraps an exception thrown inside libxapian.  Type carries the
// C++ exception class name (e.g. "DatabaseNotFoundError",
// "InvalidArgumentError"), Msg its human-readable message.
type XapianError struct {
	Type string
	Msg  string
}

func (e *XapianError) Error() string { return "xapian: " + e.Type + ": " + e.Msg }

// IsTypeError reports whether err is a *XapianError whose Type equals subtype.
func IsTypeError(err error, subtype string) bool {
	var xe *XapianError
	if errors.As(err, &xe) {
		return xe.Type == subtype
	}
	return false
}

// lastError snapshots the thread-local error state left by the most recent
// failed shim call.  Call it immediately after observing a NULL/zero/error
// return on the same goroutine.
func lastError() error {
	t := C.GoString(C.gx_last_error_type())
	m := C.GoString(C.gx_last_error_msg())
	if t == "" && m == "" {
		return &XapianError{Type: "Unknown", Msg: "unspecified error"}
	}
	return &XapianError{Type: t, Msg: m}
}
