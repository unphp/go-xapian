// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: api/sortableserialise.cc.
// sortable serialisation
// 移植自 xapian-core 2.2.1：api/sortableserialise.cc。
// 可排序序列化。
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.

package xapian

import (
	"math"
)

// Sorting functions for floating point values, matching Xapian 2.2.1's
// Xapian::sortable_serialise and Xapian::sortable_unserialise byte for byte.
//
// The encoding preserves numeric order under lexicographic byte comparison:
// negative infinity -> "" < negative values < 0x80 ("zero") < positive
// values < 0xff...ff (positive infinity).  Trailing zero bytes are stripped.
// 用于浮点值的排序函数，与 Xapian 2.2.1 的
// Xapian::sortable_serialise 和 Xapian::sortable_unserialise 逐字节一致。
//
// 该编码在按字节字典序比较时保持数值顺序：
// 负无穷 -> "" < 负数 < 0x80（“零”）< 正数
// < 0xff...ff（正无穷）。末尾的零字节会被去掉。

// byteAt returns data[pos] or 0 when pos is outside data (matching C++'s
// numfromstr helper).
// byteAt 返回 data[pos]，pos 超出 data 范围时返回 0（与 C++ 的
// numfromstr 辅助函数一致）。
func byteAt(data []byte, pos int) byte {
	if pos < 0 || pos >= len(data) {
		return 0
	}
	return data[pos]
}

// SortableSerialise encodes value into a byte string whose lexicographic order
// matches the numeric order of the values, following Xapian's algorithm.
// The returned error is always nil; it exists for API compatibility.
// SortableSerialise 将 value 编码为字节串，其字典序
// 与数值顺序一致，遵循 Xapian 的算法。
// 返回的错误始终为 nil；保留它是为了 API 兼容。
func SortableSerialise(value float64) ([]byte, error) {
	// Handle infinities and NaN first: frexp() has an unspecified exponent
	// for those values.
	// 先处理无穷大和 NaN：frexp() 对这类值的指数
	// 未作规定。
	if math.IsInf(value, 0) || math.IsNaN(value) {
		if value < 0 {
			return nil, nil // negative infinity（中文：负无穷）
		}
		buf := make([]byte, 9)
		for i := range buf {
			buf[i] = 0xff
		}
		return buf, nil // positive infinity (and NaN)（中文：正无穷（以及 NaN））
	}

	mantissa, exponent := math.Frexp(value)
	if mantissa == 0.0 || exponent < -2039 {
		return []byte{0x80}, nil
	}
	if exponent > 2055 {
		if value < 0 {
			return nil, nil
		}
		buf := make([]byte, 9)
		for i := range buf {
			buf[i] = 0xff
		}
		return buf, nil
	}

	negative := mantissa < 0
	if negative {
		mantissa = -mantissa
	}

	// Encoding of first byte: [ Sm | Se | Le | exponent bits / ... ]
	// Sm: sign of mantissa (1 = positive/zero, 0 = negative)
	// Se: sign of exponent (Sm for positive/zero, !Sm for negative)
	// Le: length of exponent (!Se for 3 bits, Se for 11 bits)
	// 首字节的编码：[ Sm | Se | Le | 指数位 / ... ]
	// Sm：尾数符号（1 = 正/零，0 = 负）
	// Se：指数符号（正/零时为 Sm，负时为 !Sm）
	// Le：指数长度（!Se 表示 3 位，Se 表示 11 位）
	var next byte = 0xe0
	if negative {
		next = 0
	}

	// Bias the exponent by 8 so small integers get short encodings.
	// 将指数偏移 8，使小整数获得较短的编码。
	exponent -= 8
	exponentNegative := exponent < 0
	if exponentNegative {
		exponent = -exponent
		next ^= 0x60
	}

	var buf [9]byte
	length := 0
	if exponent < 8 {
		next ^= 0x20
		next |= byte(exponent << 2)
		if negative != exponentNegative {
			next ^= 0x1c
		}
	} else {
		next |= byte(exponent >> 6)
		if negative != exponentNegative {
			next ^= 0x1f
		}
		buf[length] = next
		length++
		next = byte(exponent << 2)
		if negative != exponentNegative {
			next ^= 0xfc
		}
	}

	// Convert the 52 (or 53) bits of the mantissa into two 32-bit words.
	// 将尾数的 52（或 53）位转换为两个 32 位字。
	if negative {
		mantissa *= 1 << 26
	} else {
		mantissa *= 1 << 27
	}
	word1 := uint32(mantissa)
	mantissa -= float64(word1)
	word2 := uint32(mantissa * 4294967296.0) // 1<<32（中文：1<<32，即 2 的 32 次方）

	if negative {
		// Negating the mantissa reverses the order for negative numbers.
		// 对负数而言，对尾数取负会反转顺序。
		word1 = -word1
		if word2 != 0 {
			word1++
		}
		word2 = -word2
	}

	word1 &= 0x03ffffff
	next |= byte(word1 >> 24)
	buf[length] = next
	length++
	buf[length] = byte(word1 >> 16)
	length++
	buf[length] = byte(word1 >> 8)
	length++
	buf[length] = byte(word1)
	length++
	buf[length] = byte(word2 >> 24)
	length++
	buf[length] = byte(word2 >> 16)
	length++
	buf[length] = byte(word2 >> 8)
	length++
	buf[length] = byte(word2)
	length++

	for length > 0 && buf[length-1] == 0 {
		length--
	}
	return append([]byte(nil), buf[:length]...), nil
}

// SortableUnserialise decodes a byte string produced by SortableSerialise back
// into its float64 value, matching Xapian::sortable_unserialise.
// SortableUnserialise 将由 SortableSerialise 生成的字节串解码回
// 其 float64 值，与 Xapian::sortable_unserialise 一致。
func SortableUnserialise(data []byte) float64 {
	// Zero.
	// 零。
	if len(data) == 1 && data[0] == 0x80 {
		return 0.0
	}
	// Positive infinity.
	// 正无穷。
	if len(data) == 9 {
		allFF := true
		for _, b := range data {
			if b != 0xff {
				allFF = false
				break
			}
		}
		if allFF {
			return math.Inf(1)
		}
	}
	// Negative infinity.
	// 负无穷。
	if len(data) == 0 {
		return math.Inf(-1)
	}

	first := byteAt(data, 0)
	i := 0
	first ^= (first & 0xc0) >> 1
	negative := (first & 0x80) == 0
	exponentNegative := (first & 0x40) != 0
	explen := (first & 0x20) == 0
	exponent := int(first & 0x1f)
	if !explen {
		exponent >>= 2
		if negative != exponentNegative {
			exponent ^= 0x07
		}
	} else {
		i++
		first = byteAt(data, i)
		exponent <<= 6
		exponent |= int(first >> 2)
		if negative != exponentNegative {
			exponent ^= 0x07ff
		}
	}

	word1 := uint32(first&0x03) << 24
	i++
	word1 |= uint32(byteAt(data, i)) << 16
	i++
	word1 |= uint32(byteAt(data, i)) << 8
	i++
	word1 |= uint32(byteAt(data, i))

	var word2 uint32
	if i < len(data) {
		i++
		word2 = uint32(byteAt(data, i)) << 24
		i++
		word2 |= uint32(byteAt(data, i)) << 16
		i++
		word2 |= uint32(byteAt(data, i)) << 8
		i++
		word2 |= uint32(byteAt(data, i))
	}

	if negative {
		word1 = -word1
		if word2 != 0 {
			word1++
		}
		word2 = -word2
		word1 &= 0x03ffffff
	}
	if !negative {
		word1 |= 1 << 26
	}

	mantissa := 0.0
	if word2 != 0 {
		mantissa = float64(word2) / 4294967296.0
	}
	mantissa += float64(word1)
	if negative {
		mantissa /= 1 << 26
	} else {
		mantissa /= 1 << 27
	}

	if exponentNegative {
		exponent = -exponent
	}
	exponent += 8
	if negative {
		mantissa = -mantissa
	}
	return math.Ldexp(mantissa, exponent)
}
