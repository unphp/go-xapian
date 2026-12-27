// Copyright (C) 2004,2005,2006,2008,2012,2013,2014,2017,2018 Olly Betts
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: common/bitstream.h, common/bitstream.cc
// (BitWriter::encode/encode_interpolative, BitReader::decode/read_bits/
// decode_interpolative/decode_interpolative_next).
//
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package glass

// Bit stream coding used for position lists (common/bitstream.cc).  Bits are
// written least-significant first.  encode(value, outof) writes `value` in
// the range [0, outof) using the fewest bits, shortening the values in the
// middle of the range when the bit width leaves spare codes.

import "math/bits"

// highestOrderBit returns the position of the highest set bit (1-based), 0 for 0.
func highestOrderBit(v uint32) int {
	return bits.Len32(v)
}

// BitWriter accumulates an LSB-first bit stream.
type BitWriter struct {
	buf  []byte
	acc  uint32
	nBit uint
}

// NewBitWriter returns a writer appending to buf.
func NewBitWriter(buf []byte) *BitWriter { return &BitWriter{buf: buf} }

// Encode writes value in [0, outof).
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
type diStack struct {
	j, k int
	posK uint32
}

// diState is BitReader::DIState.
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
func (s *diState) isNext() bool { return s.j+1 < s.k }

// isInitialized is DIState::is_initialized.
func (s *diState) isInitialized() bool { return s.j <= s.k }

// outof is DIState::outof.
func (s *diState) outof() uint32 {
	return s.posK - s.posJ - uint32(s.k-s.j) + 1
}

// BitReader decodes an LSB-first bit stream.
type BitReader struct {
	p    []byte
	i    int
	acc  uint32
	nBit uint

	diStack   []diStack
	diCurrent diState
}

// NewBitReader returns a reader over p (BitReader::init).
func NewBitReader(p []byte) *BitReader {
	r := &BitReader{p: p}
	r.diCurrent.uninit()
	return r
}

// ReadBits reads count bits (0..32).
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
func (r *BitReader) AtEnd() bool { return r.i >= len(r.p) && r.nBit == 0 }

// Decode reads a value written by BitWriter.Encode with the same outof.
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
func (r *BitReader) DecodeInterpolative(j, k int, posJ, posK uint32) []uint32 {
	return r.decodeInterpolativeIterative(j, k, posJ, posK)
}

// StartInterpolative begins an on-demand interpolative decoding of the
// elements between j and k (BitReader::decode_interpolative); the elements
// are then produced one at a time by InterpolativeNext.
func (r *BitReader) StartInterpolative(j, k int, posJ, posK uint32) {
	r.diStack = r.diStack[:0]
	r.diCurrent.setJ(j, posJ)
	r.diCurrent.setK(k, posK)
}

// InterpolativeNext returns the next element of an on-demand interpolative
// decoding (BitReader::decode_interpolative_next).  It must be called with
// the decoding started and not finished; the final call returns posK.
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
