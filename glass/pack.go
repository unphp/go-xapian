// Package glass implements Xapian's "glass" on-disk format (format version
// 2016-03-14, Xapian 1.4/2.x): the version file, the B-tree tables and the
// per-table key/value encodings.  It is pure Go and has no dependency on
// libxapian; the layouts follow xapian-core's backends/glass and common/pack.h.
// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/pack.h, common/posixy_wrapper.h.
// pack_uint / sort-preserving string encodings
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// glass 包实现 Xapian 的 "glass" 磁盘格式（格式版本 2016-03-14，Xapian 1.4/2.x）：
// 版本文件、B 树表和每张表的键/值编码。它是纯 Go 实现，不依赖 libxapian；
// 布局遵循 xapian-core 的 backends/glass 与 common/pack.h。
// 移植自 xapian-core 2.2.1：common/pack.h、common/posixy_wrapper.h。
// pack_uint / 保持排序的字符串编码。

package glass

import (
	"encoding/binary"
	"errors"
	"math"
)

// ErrCorrupt is wrapped by every decode error on a malformed database.
// 每个针对格式错误数据库的解码错误都会包装 ErrCorrupt。
var ErrCorrupt = errors.New("glass: database is corrupt")

// FormatVersion is the glass format version, encoded as
// ((year-2014)<<9 | month<<5 | day).
// FormatVersion 是 glass 格式版本，编码为 ((year-2014)<<9 | month<<5 | day)。
const FormatVersion = (2016-2014)<<9 | 3<<5 | 14

// Magic is the 14-byte magic at the start of the version file.
// Magic 是版本文件开头的 14 字节魔数。
var Magic = []byte{'\x0f', '\x0d', 'X', 'a', 'p', 'i', 'a', 'n', ' ', 'G', 'l', 'a', 's', 's'}

// Table identifiers, in the order used by the version file.
// 表标识符，顺序与版本文件中使用的顺序一致。
const (
	Postlist = iota
	Docdata
	Termlist
	Position
	Spelling
	Synonym
	NumTables
)

// ---------- pack.h primitives ----------
// ---------- pack.h 原语 ----------

// AppendUint appends a LEB128 varint (pack_uint).
// AppendUint 追加一个 LEB128 varint（pack_uint）。
func AppendUint(b []byte, v uint64) []byte {
	for v >= 128 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

// AppendUintLast appends v as raw little-endian bytes (pack_uint_last).
// AppendUintLast 以原始小端字节追加 v（pack_uint_last）。
func AppendUintLast(b []byte, v uint64) []byte {
	for v != 0 {
		b = append(b, byte(v))
		v >>= 8
	}
	return b
}

// AppendString appends a length-prefixed string (pack_string).
// AppendString 追加带长度前缀的字符串（pack_string）。
func AppendString(b []byte, s string) []byte {
	b = AppendUint(b, uint64(len(s)))
	return append(b, s...)
}

// AppendBool appends '0' or '1' (pack_bool).
// AppendBool 追加 '0' 或 '1'（pack_bool）。
func AppendBool(b []byte, v bool) []byte {
	if v {
		return append(b, '1')
	}
	return append(b, '0')
}

// AppendDouble appends an IEEE-754 double, little-endian.
// AppendDouble 追加 IEEE-754 双精度浮点数，小端序。
func AppendDouble(b []byte, v float64) []byte {
	var tmp [8]byte
	binary.LittleEndian.PutUint64(tmp[:], math.Float64bits(v))
	return append(b, tmp[:]...)
}

// AppendUintPreservingSort appends v so that byte-wise order equals numeric
// order (pack_uint_preserving_sort): values < 0x8000 take two big-endian
// bytes; larger values use a leading length marker of 1..6 one-bits followed
// by a zero bit, then (k+2) more big-endian bytes.
// AppendUintPreservingSort 追加 v，使字节序比较等同于数值比较
// （pack_uint_preserving_sort）：小于 0x8000 的值占两个大端字节；
// 更大的值使用由 1..6 个 1 位加一个 0 位组成的前导长度标记，
// 随后再加 (k+2) 个大端字节。
func AppendUintPreservingSort(b []byte, v uint64) []byte {
	if v < 0x8000 {
		return append(b, byte(v>>8), byte(v))
	}
	length := 3
	for x := v >> 22; x != 0; x >>= 7 {
		length++
	}
	mask := byte(0xff) << (10 - length) >> 0
	// mask has (length-2) one bits in the top, which are the length marker.
	// mask 顶部有 (length-2) 个 1 位，即长度标记。
	var out [9]byte
	out[0] = byte(v>>(8*uint(length-1))) | mask
	for i := 1; i < length; i++ {
		out[i] = byte(v >> (8 * uint(length-1-i)))
	}
	return append(b, out[:length]...)
}

// Reader decodes packed values; errors are sticky.
// Reader 解码打包的值；错误是粘滞的。
type Reader struct {
	b   []byte
	i   int
	err error
}

// NewReader returns a reader over b.
// NewReader 返回一个读取 b 的 Reader。
func NewReader(b []byte) *Reader { return &Reader{b: b} }

// Err returns the first error hit, if any.
// Err 返回遇到的第一个错误（如果有）。
func (r *Reader) Err() error { return r.err }

// Pos returns the current byte offset.
// Pos 返回当前字节偏移。
func (r *Reader) Pos() int { return r.i }

// Len returns the total length.
// Len 返回总长度。
func (r *Reader) Len() int { return len(r.b) }

// Skip advances by n bytes.
// Skip 前进 n 字节。
func (r *Reader) Skip(n int) {
	if r.err != nil {
		return
	}
	if n > len(r.b)-r.i {
		r.fail("truncated data")
		return
	}
	r.i += n
}

// Remaining returns the undecoded bytes.
// Remaining 返回尚未解码的字节。
func (r *Reader) Remaining() []byte { return r.b[r.i:] }

func (r *Reader) fail(msg string) {
	if r.err == nil {
		r.err = &CorruptError{Msg: msg, Pos: r.i}
	}
}

// CorruptError describes where decoding failed.
// CorruptError 描述解码失败的位置。
type CorruptError struct {
	Msg string
	Pos int
}

func (e *CorruptError) Error() string {
	return "glass: corrupt data at offset " + itoa(e.Pos) + ": " + e.Msg
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var tmp [20]byte
	i := len(tmp)
	for n > 0 {
		i--
		tmp[i] = byte('0' + n%10)
		n /= 10
	}
	return string(tmp[i:])
}

// Uint decodes pack_uint.
// Uint 解码 pack_uint。
func (r *Reader) Uint() uint64 {
	if r.err != nil {
		return 0
	}
	// Fast path for one- and two-byte values, which dominate (wdfs, small
	// deltas, lengths): a single bounds check each, no loop bookkeeping.
	// 一字节和两字节值的快速路径（它们占绝大多数：wdf、小增量、长度）：
	// 每次只需一次边界检查，没有循环簿记开销。
	b := r.b
	if r.i < len(b) {
		c := b[r.i]
		r.i++
		if c < 128 {
			return uint64(c)
		}
		if r.i < len(b) {
			c2 := b[r.i]
			r.i++
			if c2 < 128 {
				return uint64(c&0x7f) | uint64(c2)<<7
			}
			r.i--
		}
		r.i--
	}
	var v uint64
	var shift uint
	for {
		if r.i >= len(r.b) {
			r.fail("truncated varint")
			return 0
		}
		c := r.b[r.i]
		r.i++
		v |= uint64(c&0x7f) << shift
		if c < 128 {
			return v
		}
		shift += 7
		if shift > 63 {
			r.fail("varint overflow")
			return 0
		}
	}
}

// UintLast decodes pack_uint_last: every remaining byte, little-endian.
// UintLast 解码 pack_uint_last：剩余每个字节，小端序。
func (r *Reader) UintLast() uint64 {
	if r.err != nil {
		return 0
	}
	if len(r.b)-r.i > 8 {
		r.fail("uint_last too long")
		return 0
	}
	var v uint64
	for j := len(r.b) - 1; j >= r.i; j-- {
		v = v<<8 | uint64(r.b[j])
	}
	r.i = len(r.b)
	return v
}

// Str decodes pack_string.
// Str 解码 pack_string。
func (r *Reader) Str() string {
	if r.err != nil {
		return ""
	}
	n := r.Uint()
	if r.err != nil || n > uint64(len(r.b)-r.i) {
		r.fail("truncated string")
		return ""
	}
	s := string(r.b[r.i : r.i+int(n)])
	r.i += int(n)
	return s
}

// Bool decodes pack_bool.
// Bool 解码 pack_bool。
func (r *Reader) Bool() bool {
	if r.err != nil {
		return false
	}
	if r.i >= len(r.b) || (r.b[r.i] != '0' && r.b[r.i] != '1') {
		r.fail("bad bool")
		return false
	}
	v := r.b[r.i] == '1'
	r.i++
	return v
}

// Double decodes an 8-byte little-endian IEEE-754 double.
// Double 解码 8 字节小端序 IEEE-754 双精度浮点数。
func (r *Reader) Double() float64 {
	if r.err != nil {
		return 0
	}
	if len(r.b)-r.i < 8 {
		r.fail("truncated double")
		return 0
	}
	v := math.Float64frombits(binary.LittleEndian.Uint64(r.b[r.i:]))
	r.i += 8
	return v
}

// Byte decodes one byte.
// Byte 解码一个字节。
func (r *Reader) Byte() byte {
	if r.err != nil {
		return 0
	}
	if r.i >= len(r.b) {
		r.fail("truncated byte")
		return 0
	}
	v := r.b[r.i]
	r.i++
	return v
}

// Bytes decodes n raw bytes.
// Bytes 解码 n 个原始字节。
func (r *Reader) Bytes(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b)-r.i {
		r.fail("truncated bytes")
		return nil
	}
	v := r.b[r.i : r.i+n]
	r.i += n
	return v
}

// Rest returns the undecoded bytes and consumes them.
// Rest 返回尚未解码的字节并消费掉它们。
func (r *Reader) Rest() []byte {
	if r.err != nil {
		return nil
	}
	v := r.b[r.i:]
	r.i = len(r.b)
	return v
}

// UintPreservingSort decodes pack_uint_preserving_sort.
// UintPreservingSort 解码 pack_uint_preserving_sort。
func (r *Reader) UintPreservingSort() uint64 {
	if r.err != nil {
		return 0
	}
	if r.i >= len(r.b) {
		r.fail("truncated sortable uint")
		return 0
	}
	first := r.b[r.i]
	if first < 0x80 {
		if len(r.b)-r.i < 2 {
			r.fail("truncated sortable uint")
			return 0
		}
		v := uint64(first)<<8 | uint64(r.b[r.i+1])
		r.i += 2
		return v
	}
	k := 0
	for m := byte(0x80); first&m != 0; m >>= 1 {
		k++
	}
	if first == 0xff || k > 7 {
		r.fail("bad sortable uint length")
		return 0
	}
	total := k + 2
	if len(r.b)-r.i < total {
		r.fail("truncated sortable uint")
		return 0
	}
	mask := byte(0xff) << uint(10-total)
	v := uint64(first &^ mask)
	for j := 1; j < total; j++ {
		v = v<<8 | uint64(r.b[r.i+j])
	}
	r.i += total
	return v
}

// StringPreservingSort decodes pack_string_preserving_sort: the string ends
// at a '\0' not followed by '\xff' (or at the end of data).
// StringPreservingSort 解码 pack_string_preserving_sort：字符串在 '\0'
// 之后不是 '\xff' 处结束（或在数据末尾结束）。
func (r *Reader) StringPreservingSort() string {
	if r.err != nil {
		return ""
	}
	start := r.i
	var out []byte
	for r.i < len(r.b) {
		ch := r.b[r.i]
		r.i++
		if ch == 0 {
			if r.i == len(r.b) || r.b[r.i] != 0xff {
				break
			}
			r.i++
		}
		out = append(out, ch)
	}
	_ = start
	return string(out)
}
