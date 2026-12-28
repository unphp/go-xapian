package xapian

import (
	"bytes"
	"encoding/hex"
	"math"
	"math/rand"
	"sort"
	"testing"
)

// Oracle values produced by Xapian 2.2.1's Xapian::sortable_serialise.
// 由 Xapian 2.2.1 的 Xapian::sortable_serialise 生成的参考值。
var sortableOracles = []struct {
	value float64
	hex   string
}{
	{0, "80"},
	{1, "a0"},
	{-1, "5e"},
	{0.5, "9fdc"},
	{-0.5, "6022"},
	{2, "a4"},
	{3.14159, "a6487e7c06e19b80"},
	{-3.5, "5880"},
	{1e-9, "9f684b82fa09b5a540"},
	{123456.789, "e027890327ef9db240"},
	{1e15, "e0ab1afd498d"},
	{89.9, "b99e666666666680"},
	{10, "ad"},
	{50, "b640"},
	{30, "b380"},
	{100001, "e0261a84"},
	{100, "ba40"},
	{0.1, "9fd266666666666680"},
	{1e-300, "904d5b87f0be3cd640"},
	{1e300, "ef75f90f22001d67"},
	{8, "ac"},
	{9, "ac80"},
	{16, "b0"},
	{17, "b040"},
	{0.25, "9fd8"},
	{0.75, "9fde"},
	{1.5, "a2"},
	{-10, "5180"},
	{-0.25, "6026"},
	{0.03125, "9fcc"},
	{0.0625, "9fd0"},
	{0.125, "9fd4"},
	{0.4375, "9fdb"},
}

func TestSortableSerialiseOracle(t *testing.T) {
	for _, tc := range sortableOracles {
		want, err := hex.DecodeString(tc.hex)
		if err != nil {
			t.Fatal(err)
		}
		got, err := SortableSerialise(tc.value)
		if err != nil {
			t.Errorf("SortableSerialise(%v) error: %v", tc.value, err)
			continue
		}
		if !bytes.Equal(got, want) {
			t.Errorf("SortableSerialise(%v) = %x, want %x", tc.value, got, want)
		}
		if u := SortableUnserialise(want); u != tc.value {
			t.Errorf("SortableUnserialise(%x) = %v, want %v", want, u, tc.value)
		}
	}
}

func TestSortableInfinities(t *testing.T) {
	posInf, err := SortableSerialise(math.Inf(1))
	if err != nil || !bytes.Equal(posInf, bytes.Repeat([]byte{0xff}, 9)) {
		t.Errorf("+Inf: got %x, err %v; want ffffffffffffffff", posInf, err)
	}
	negInf, err := SortableSerialise(math.Inf(-1))
	if err != nil || len(negInf) != 0 {
		t.Errorf("-Inf: got %x, err %v; want empty", negInf, err)
	}
	if got := SortableUnserialise(posInf); !math.IsInf(got, 1) {
		t.Errorf("unserialise(+Inf) = %v", got)
	}
	if got := SortableUnserialise(negInf); !math.IsInf(got, -1) {
		t.Errorf("unserialise(-Inf) = %v", got)
	}
	// NaN behaves like +Inf in Xapian's sortable_serialise (NaN < 0 is false).
	// 在 Xapian 的 sortable_serialise 中，NaN 的行为与 +Inf 相同（NaN < 0 为假）。
	nan, err := SortableSerialise(math.NaN())
	if err != nil || !bytes.Equal(nan, bytes.Repeat([]byte{0xff}, 9)) {
		t.Errorf("NaN: got %x, err %v; want 9x ff", nan, err)
	}
	// Negative zero is encoded as zero.
	// 负零被编码为零。
	negZero, err := SortableSerialise(math.Copysign(0, -1))
	if err != nil || !bytes.Equal(negZero, []byte{0x80}) {
		t.Errorf("-0.0: got %x, err %v; want 80", negZero, err)
	}
}

func sortableTestValues() []float64 {
	vals := make([]float64, 0, 512)
	vals = append(vals,
		math.Inf(-1), -1e300, -1e100, -1e15, -123456.789, -100001, -100, -89.9,
		-50, -30, -17, -16, -10, -9, -8, -3.5, -3.14159, -2, -1.5, -1,
		-0.75, -0.5, -0.4375, -0.25, -0.125, -0.1, -0.0625, -0.03125,
		-1e-9, -1e-100, -1e-300, -math.SmallestNonzeroFloat64,
		0,
		math.SmallestNonzeroFloat64, 1e-300, 1e-100, 1e-9, 0.03125, 0.0625,
		0.1, 0.125, 0.25, 0.4375, 0.5, 0.75, 1, 1.5, 2, 3.14159, 8, 9,
		10, 16, 17, 30, 50, 89.9, 100, 100001, 123456.789, 1e15, 1e100,
		1e300, math.MaxFloat64, math.Inf(1),
	)
	// Add powers of two and nearby values, plus deterministic random values.
	// 加入 2 的幂及其邻近值，以及确定性的随机值。
	for e := -1074; e <= 1023; e++ {
		v := math.Ldexp(1, e)
		vals = append(vals, v, -v, math.Nextafter(v, 0), -math.Nextafter(v, 0))
	}
	rng := rand.New(rand.NewSource(20221225))
	for i := 0; i < 400; i++ {
		bits := rng.Uint64()
		v := math.Float64frombits(bits)
		if !math.IsNaN(v) {
			vals = append(vals, v)
		}
	}
	// Deduplicate (by bit pattern, treating -0.0 as 0.0 as Xapian does).
	// 去重（按位模式，并像 Xapian 那样把 -0.0 当作 0.0）。
	seen := make(map[uint64]bool, len(vals))
	uniq := vals[:0]
	for _, v := range vals {
		bits := math.Float64bits(v)
		if v == 0 {
			bits = 0
		}
		if !seen[bits] {
			seen[bits] = true
			uniq = append(uniq, v)
		}
	}
	return uniq
}

func TestSortableRoundTrip(t *testing.T) {
	for _, v := range sortableTestValues() {
		enc, err := SortableSerialise(v)
		if err != nil {
			t.Fatalf("SortableSerialise(%v): %v", v, err)
		}
		dec := SortableUnserialise(enc)
		want := math.Float64bits(v)
		if v == 0 {
			want = 0 // -0.0 is encoded as +0.0 (0x80)（中文：-0.0 被编码为 +0.0（0x80））
		}
		if math.Float64bits(dec) != want {
			t.Errorf("roundtrip(%v) = %v (encoded %x)", v, dec, enc)
		}
	}
}

func TestSortableOrdering(t *testing.T) {
	vals := sortableTestValues()
	// Sort ascending by numeric value (NaN excluded).
	// 按数值升序排序（已排除 NaN）。
	sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })

	var prev []byte
	for _, v := range vals {
		enc, err := SortableSerialise(v)
		if err != nil {
			t.Fatal(err)
		}
		if prev != nil && bytes.Compare(prev, enc) >= 0 {
			t.Fatalf("order broken: %v -> %x, then %v -> %x",
				SortableUnserialise(prev), prev, v, enc)
		}
		prev = enc
	}
}

func TestSortableUnserialiseShortInput(t *testing.T) {
	// numfromstr returns 0 for out-of-range bytes; short inputs must not panic.
	// numfromstr 对越界字节返回 0；短输入不得触发 panic。
	for n := 0; n <= 9; n++ {
		data := bytes.Repeat([]byte{0xa0}, n)
		_ = SortableUnserialise(data)
	}
}
