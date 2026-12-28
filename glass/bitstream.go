// Copyright (C) 2004,2005,2006,2008,2012,2013,2014,2017,2018 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/bitstream.h, common/bitstream.cc
// (BitWriter::encode/encode_interpolative, BitReader::decode/read_bits/
// decode_interpolative/decode_interpolative_next).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：common/bitstream.h、common/bitstream.cc
// （BitWriter::encode/encode_interpolative、BitReader::decode/read_bits/
// decode_interpolative/decode_interpolative_next）。

package glass

// Bit stream coding used for position lists (common/bitstream.cc).  Bits are
// written least-significant first.  encode(value, outof) writes `value` in
// the range [0, outof) using the fewest bits, shortening the values in the
// middle of the range when the bit width leaves spare codes.
// 用于位置列表的位流编码（common/bitstream.cc）。位按最低有效位在前写入。
// encode(value, outof) 用最少的位数把 `value` 写入范围 [0, outof)，
// 当位宽留下空闲码时会缩短范围中间的值。

import "math/bits"

// highestOrderBit returns the position of the highest set bit (1-based), 0 for 0.
// highestOrderBit 返回最高置位的位置（从 1 开始），0 返回 0。
func highestOrderBit(v uint32) int {
	return bits.Len32(v)
}

// BitWriter accumulates an LSB-first bit stream.
// BitWriter 累积一个最低有效位在前的位流。
type BitWriter struct {
	buf  []byte
	acc  uint32
	nBit uint
}

// NewBitWriter returns a writer appending to buf.
// NewBitWriter 返回一个追加到 buf 的写入器。
func NewBitWriter(buf []byte) *BitWriter { return &BitWriter{buf: buf} }

// Encode writes value in [0, outof).
// Encode 将 value 写入 [0, outof)。
func (w *BitWriter) Encode(value, outof uint32) {
	if outof == 0 {
		panic("glass: BitWriter.Encode with empty range")
	}
	nbits := uint(highestOrderBit(outof - 1))
	spare := uint32(1)<<nbits - outof
	if spare != 0 {
		midStart := (outof - spare) / 2
		if value >= midStart+spare {
			value = (value - (midStart + spare)) | 1<<(nbits-1)
		} else if value >= midStart {
			nbits--
		}
	}
	if nbits+w.nBit > 32 {
		w.acc |= value << w.nBit
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		value >>= 8
		nbits -= 8
	}
	w.acc |= value << w.nBit
	w.nBit += nbits
	for w.nBit >= 8 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc >>= 8
		w.nBit -= 8
	}
}

// Bytes flushes any partial byte and returns the stream.
// Bytes 刷出所有未完整的字节并返回位流。
func (w *BitWriter) Bytes() []byte {
	if w.nBit > 0 {
		w.buf = append(w.buf, byte(w.acc))
		w.acc = 0
		w.nBit = 0
	}
	return w.buf
}

// EncodeInterpolative writes pos[j+1..k-1] by interpolative coding between
// the known endpoints pos[j] and pos[k].
// EncodeInterpolative 通过已知端点 pos[j] 与 pos[k] 之间的插值编码
// 写入 pos[j+1..k-1]。
func (w *BitWriter) EncodeInterpolative(pos []uint32, j, k int) {
	for j+1 < k {
		mid := j + (k-j)/2
		outof := pos[k] - pos[j] + uint32(j) - uint32(k) + 1
		lowest := pos[j] + uint32(mid) - uint32(j)
		w.Encode(pos[mid]-lowest, outof)
		w.EncodeInterpolative(pos, j, mid)
		j = mid
	}
}

// diStack is BitReader::DIStack.
// diStack 即 BitReader::DIStack。
type diStack struct {
	j, k int
	posK uint32
}

// diState is BitReader::DIState.
// diState 即 BitReader::DIState。
type diState struct {
	diStack
	posJ uint32
}

func (s *diState) setJ(j int, posJ uint32) {
	s.j = j
	s.posJ = posJ
}

func (s *diState) setK(k int, posK uint32) {
	s.k = k
	s.posK = posK
}

func (s *diState) uninit() {
	s.j = 1
	s.k = 0
}

// isNext is DIState::is_next.
// isNext 即 DIState::is_next。
func (s *diState) isNext() bool { return s.j+1 < s.k }

// isInitialized is DIState::is_initialized.
// isInitialized 即 DIState::is_initialized。
func (s *diState) isInitialized() bool { return s.j <= s.k }

// outof is DIState::outof.
// outof 即 DIState::outof。
func (s *diState) outof() uint32 {
	return s.posK - s.posJ - uint32(s.k-s.j) + 1
}

// BitReader decodes an LSB-first bit stream.
// BitReader 解码最低有效位在前的位流。
type BitReader struct {
	p    []byte
	i    int
	acc  uint32
	nBit uint

	diStack   []diStack
	diCurrent diState
}

// NewBitReader returns a reader over p (BitReader::init).
// NewBitReader 返回读取 p 的读取器（BitReader::init）。
func NewBitReader(p []byte) *BitReader {
	r := &BitReader{p: p}
	r.diCurrent.uninit()
	return r
}

// ReadBits reads count bits (0..32).
// ReadBits 读取 count 位（0..32）。
func (r *BitReader) ReadBits(count uint) uint32 {
	if count > 25 {
		half := uint(16)
		lo := r.ReadBits(half)
		return lo | r.ReadBits(count-half)<<half
	}
	for r.nBit < count {
		var b byte
		if r.i < len(r.p) {
			b = r.p[r.i]
		}
		r.i++
		r.acc |= uint32(b) << r.nBit
		r.nBit += 8
	}
	var result uint32
	if count < 32 {
		result = r.acc & (uint32(1)<<count - 1)
	} else {
		result = r.acc
	}
	r.acc >>= count
	r.nBit -= count
	return result
}

// AtEnd reports whether every input byte has been consumed (no bits left).
// AtEnd 报告是否已消费完所有输入字节（没有剩余位）。
func (r *BitReader) AtEnd() bool { return r.i >= len(r.p) && r.nBit == 0 }

// Decode reads a value written by BitWriter.Encode with the same outof.
// Decode 读取由 BitWriter.Encode 以相同 outof 写入的值。
func (r *BitReader) Decode(outof uint32) uint32 {
	nbits := uint(highestOrderBit(outof - 1))
	spare := uint32(1)<<nbits - outof
	midStart := (outof - spare) / 2
	if spare != 0 {
		pos := r.ReadBits(nbits - 1)
		if pos < midStart {
			if r.ReadBits(1) != 0 {
				pos += midStart + spare
			}
		}
		return pos
	}
	return r.ReadBits(nbits)
}

// DecodeInterpolative reads the interior positions written by
// EncodeInterpolative for the range (j, k) with endpoints posJ and posK, and
// returns them in index order (index j+1 .. k-1).
// DecodeInterpolative 读取 EncodeInterpolative 写入的、范围为 (j, k)、
// 端点为 posJ 与 posK 的内部位置，并按索引顺序（索引 j+1 .. k-1）
// 返回。
func (r *BitReader) DecodeInterpolative(j, k int, posJ, posK uint32) []uint32 {
	return r.decodeInterpolativeIterative(j, k, posJ, posK)
}

// StartInterpolative begins an on-demand interpolative decoding of the
// elements between j and k (BitReader::decode_interpolative); the elements
// are then produced one at a time by InterpolativeNext.
// StartInterpolative 开始对 j 与 k 之间的元素进行按需插值解码
// （BitReader::decode_interpolative）；随后由 InterpolativeNext 逐个
// 产生这些元素。
func (r *BitReader) StartInterpolative(j, k int, posJ, posK uint32) {
	r.diStack = r.diStack[:0]
	r.diCurrent.setJ(j, posJ)
	r.diCurrent.setK(k, posK)
}

// InterpolativeNext returns the next element of an on-demand interpolative
// decoding (BitReader::decode_interpolative_next).  It must be called with
// the decoding started and not finished; the final call returns posK.
// InterpolativeNext 返回按需插值解码的下一个元素
// （BitReader::decode_interpolative_next）。调用时必须已经开始解码且尚未
// 结束；最后一次调用返回 posK。
func (r *BitReader) InterpolativeNext() uint32 {
	for len(r.diStack) != 0 || r.diCurrent.isNext() {
		if !r.diCurrent.isNext() {
			posRet := r.diCurrent.posK
			r.diCurrent.diStack = r.diStack[len(r.diStack)-1]
			r.diStack = r.diStack[:len(r.diStack)-1]
			mid := (r.diCurrent.j + r.diCurrent.k) / 2
			r.diCurrent.setJ(mid, posRet)
			return posRet
		}
		r.diStack = append(r.diStack, r.diCurrent.diStack)
		mid := (r.diCurrent.j + r.diCurrent.k) / 2
		posMid := r.Decode(r.diCurrent.outof()) + (r.diCurrent.posJ + uint32(mid-r.diCurrent.j))
		r.diCurrent.setK(mid, posMid)
	}
	return r.diCurrent.posK
}

// decodeInterpolativeIterative mirrors BitReader::decode_interpolative_next.
// decodeInterpolativeIterative 对应 BitReader::decode_interpolative_next。
func (r *BitReader) decodeInterpolativeIterative(j, k int, posJ, posK uint32) []uint32 {
	out := make([]uint32, k-j-1)
	type fr struct {
		j, k int
		pj   uint32
		pk   uint32
	}
	var stack []fr
	cur := fr{j: j, k: k, pj: posJ, pk: posK}
	for len(stack) > 0 || cur.j+1 < cur.k {
		if cur.j+1 >= cur.k {
			posRet := cur.pk
			cur = stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			mid := (cur.j + cur.k) / 2
			out[mid-j-1] = posRet
			cur = fr{j: mid, k: cur.k, pj: posRet, pk: cur.pk}
			continue
		}
		stack = append(stack, cur)
		mid := (cur.j + cur.k) / 2
		outof := cur.pk - cur.pj + uint32(cur.j) - uint32(cur.k) + 1
		posMid := r.Decode(outof) + (cur.pj + uint32(mid) - uint32(cur.j))
		cur = fr{j: cur.j, k: mid, pj: cur.pj, pk: posMid}
	}
	return out
}
