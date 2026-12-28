package glass

import (
	"bytes"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// The fixture is a glass database created by libxapian 2.2.1 with six
// documents indexed by TermGenerator ("xapian search engine",
// "golang xapian xapian binding", "xapian search engine library",
// "golang xapian search", "library engine", "xapian") plus the synonym
// quick -> fast.
// 该测试夹具是一个由 libxapian 2.2.1 创建的 glass 数据库，包含六个用
// TermGenerator 索引的文档（"xapian search engine"、"golang xapian xapian binding"、
// "xapian search engine library"、"golang xapian search"、"library engine"、"xapian"），
// 外加同义词 quick -> fast。
const fixtureDir = "testdata/small"

func openFixture(t *testing.T) (*Version, []*Table) {
	t.Helper()
	v, err := ReadVersionFile(fixtureDir)
	if err != nil {
		t.Fatal(err)
	}
	if v.DocCount != 6 || v.LastDocID != 6 || v.TotalLen != 17 || v.DocLenLB != 1 || v.DocLenUB != 4 {
		t.Fatalf("version stats = %+v", v)
	}
	tables := make([]*Table, NumTables)
	for id := range tables {
		tb, err := OpenTable(fixtureDir, id, v.Roots[id], v.Revision)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tb.Close() })
		tables[id] = tb
	}
	return v, tables
}

// entries returns every key/tag pair of a table (including the leading
// null-key entry glass stores in every non-empty root).
// entries 返回表中的所有 key/tag 对（包括 glass 在每个非空根中存储的开头
// null-key 条目）。
func entries(t *testing.T, tb *Table) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	c := tb.Cursor()
	if err := c.Rewind(); err != nil {
		t.Fatal(err)
	}
	for {
		if err := c.Next(); err != nil {
			t.Fatal(err)
		}
		if !c.Valid() {
			return out
		}
		tag, err := c.Tag()
		if err != nil {
			t.Fatal(err)
		}
		out[string(c.Key())] = tag
	}
}

func TestReadVersionFile(t *testing.T) {
	v, _ := openFixture(t)
	if v.Revision != 1 {
		t.Fatalf("revision = %d", v.Revision)
	}
	if !v.Roots[Spelling].FakeRoot || v.Roots[Postlist].FakeRoot {
		t.Fatalf("root info = %+v", v.Roots)
	}
	again, err := ReadVersion(v.Serialise())
	if err != nil {
		t.Fatal(err)
	}
	if again.DocCount != v.DocCount || again.Revision != v.Revision || again.UUID != v.UUID ||
		again.Roots[Postlist].Root != v.Roots[Postlist].Root || !bytes.Equal(again.Roots[Postlist].FreeList, v.Roots[Postlist].FreeList) {
		t.Fatalf("version round trip mismatch: %+v vs %+v", again, v)
	}
}

func TestIterateTables(t *testing.T) {
	_, tables := openFixture(t)
	docdata := entries(t, tables[Docdata])
	if len(docdata) != 7 {
		t.Fatalf("docdata entries = %d", len(docdata))
	}
	if got := string(docdata["\x00\x01"]); got != "xapian search engine" {
		t.Fatalf("docdata[1] = %q", got)
	}
	if got := string(docdata["\x00\x02"]); got != "golang xapian xapian binding" {
		t.Fatalf("docdata[2] = %q", got)
	}
	syn := entries(t, tables[Synonym])
	if !bytes.Equal(syn["quick"], []byte("dfast")) {
		t.Fatalf("synonym[quick] = %x", syn["quick"])
	}
	pos := entries(t, tables[Position])
	if !bytes.Equal(pos["engine\x00\x00\x01"], []byte{3}) ||
		!bytes.Equal(pos["binding\x00\x00\x02"], []byte{4}) {
		t.Fatalf("position entries = %x / %x", pos["engine\x00\x00\x01"], pos["binding\x00\x00\x02"])
	}
	post := entries(t, tables[Postlist])
	if _, ok := post["\x00\xe0"]; !ok {
		t.Fatalf("postlist has no doclen list")
	}
	for _, term := range []string{"binding", "engine", "golang", "library", "search", "xapian"} {
		if _, ok := post[term]; !ok {
			t.Fatalf("postlist lacks term %q", term)
		}
	}
	for id, tb := range tables {
		if tb.Empty() {
			continue
		}
		for key, want := range entries(t, tb) {
			got, found, err := tb.Get([]byte(key))
			if err != nil || !found || !bytes.Equal(got, want) {
				t.Fatalf("table %d: Get(%x) = %x, %v, %v; want %x", id, key, got, found, err, want)
			}
		}
	}
}

func TestPackRoundTrip(t *testing.T) {
	for _, v := range []uint64{0, 1, 0x7fff, 0x8000, 0x8001, 1 << 20, 1 << 21, 1 << 22, 1 << 40, 1<<63 + 7} {
		b := AppendUintPreservingSort(nil, v)
		r := NewReader(b)
		if got := r.UintPreservingSort(); r.Err() != nil || got != v {
			t.Fatalf("sortable uint %d: got %d, err %v", v, got, r.Err())
		}
	}
	vals := []uint64{0, 1, 100, 0x7fff, 0x8000, 0x8001, 0xffff, 0x10000, 1 << 22, 1 << 28, 1 << 40}
	for i := 0; i+1 < len(vals); i++ {
		a, b := AppendUintPreservingSort(nil, vals[i]), AppendUintPreservingSort(nil, vals[i+1])
		if bytes.Compare(a, b) >= 0 {
			t.Fatalf("order broken between %d and %d", vals[i], vals[i+1])
		}
	}
}

func parsePosts(s string) []PostlistEntry {
	var out []PostlistEntry
	for _, part := range strings.Fields(s) {
		var did, wdf int
		fmt.Sscanf(part, "%d/%d", &did, &wdf)
		out = append(out, PostlistEntry{DocID: uint32(did), Wdf: uint32(wdf)})
	}
	return out
}

func TestDecodePostingLists(t *testing.T) {
	_, tables := openFixture(t)
	want := map[string]struct {
		tf   uint32
		cf   uint64
		post string
	}{
		"binding": {1, 1, "2/1"},
		"engine":  {3, 3, "1/1 3/1 5/1"},
		"golang":  {2, 2, "2/1 4/1"},
		"library": {2, 2, "3/1 5/1"},
		"search":  {3, 3, "1/1 3/1 4/1"},
		"xapian":  {5, 6, "1/1 2/2 3/1 4/1 6/1"},
	}
	for term, w := range want {
		pl, err := ReadPostingList(tables[Postlist], term)
		if err != nil {
			t.Fatalf("%s: %v", term, err)
		}
		if pl.TermFreq != w.tf || pl.CollectionFreq != w.cf || !reflect.DeepEqual(pl.Entries, parsePosts(w.post)) {
			t.Fatalf("%s: tf=%d cf=%d entries=%v", term, pl.TermFreq, pl.CollectionFreq, pl.Entries)
		}
		// Re-encoding must reproduce libxapian's tag byte for byte.
		// 重新编码必须逐字节重现 libxapian 的 tag。
		firstKey, firstTag, keys, tags := EncodePostingList(term, pl, 2000)
		got, found, _ := tables[Postlist].Get(firstKey)
		if !found || !bytes.Equal(got, firstTag) || len(keys) != 0 || len(tags) != 0 {
			t.Fatalf("%s: re-encoded tag %x != stored %x", term, firstTag, got)
		}
	}
	// The document length list is the posting list of the empty term.
	// 文档长度列表就是空词的倒排表。
	dl, err := ReadPostingList(tables[Postlist], "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dl.Entries, parsePosts("1/3 2/4 3/4 4/3 5/2 6/1")) {
		t.Fatalf("doclen list = %v", dl.Entries)
	}
	firstKey, firstTag, _, _ := EncodePostingList("", dl, 2000)
	if got, _, _ := tables[Postlist].Get(firstKey); !bytes.Equal(got, firstTag) {
		t.Fatalf("doclen tag %x != stored %x", firstTag, got)
	}
}

func TestDecodeTermLists(t *testing.T) {
	_, tables := openFixture(t)
	want := map[uint32]struct {
		doclen uint32
		terms  string
	}{
		1: {3, "engine/1 search/1 xapian/1"},
		2: {4, "binding/1 golang/1 xapian/2"},
		3: {4, "engine/1 library/1 search/1 xapian/1"},
		4: {3, "golang/1 search/1 xapian/1"},
		5: {2, "engine/1 library/1"},
		6: {1, "xapian/1"},
	}
	for did, w := range want {
		tag, found, err := tables[Termlist].Get(TermlistKey(did))
		if err != nil || !found {
			t.Fatalf("doc %d: %v %v", did, err, found)
		}
		tl, err := DecodeTermList(tag)
		if err != nil {
			t.Fatalf("doc %d: %v", did, err)
		}
		var sb strings.Builder
		for i, e := range tl.Entries {
			if i > 0 {
				sb.WriteByte(' ')
			}
			fmt.Fprintf(&sb, "%s/%d", e.Term, e.Wdf)
		}
		if tl.DocLen != w.doclen || sb.String() != w.terms {
			t.Fatalf("doc %d: doclen=%d terms=%q", did, tl.DocLen, sb.String())
		}
		if re := EncodeTermList(tl.DocLen, tl.Entries); !bytes.Equal(re, tag) {
			t.Fatalf("doc %d: re-encoded termlist %x != stored %x", did, re, tag)
		}
	}
}

func TestDecodePositions(t *testing.T) {
	_, tables := openFixture(t)
	want := map[string][]uint32{
		"engine\x00\x00\x01": {3}, "engine\x00\x00\x03": {3}, "engine\x00\x00\x05": {2},
		"binding\x00\x00\x02": {4}, "search\x00\x00\x01": {2}, "xapian\x00\x00\x01": {1}, "xapian\x00\x00\x03": {1}, "xapian\x00\x00\x04": {2}, "xapian\x00\x00\x06": {1}, "search\x00\x00\x03": {2}, "xapian\x00\x00\x02": {2, 3},
	}
	for key, positions := range want {
		tag, found, err := tables[Position].Get([]byte(key))
		if err != nil || !found {
			t.Fatalf("%x: %v %v", key, err, found)
		}
		got, err := DecodePositions(tag)
		if err != nil || !reflect.DeepEqual(got, positions) {
			t.Fatalf("%x: positions %v, %v", key, got, err)
		}
		if re := EncodePositions(positions); !bytes.Equal(re, tag) {
			t.Fatalf("%x: re-encoded %x != stored %x", key, re, tag)
		}
	}
	// Random position lists must round-trip, including the interpolated
	// interior and the shortened-code ranges.
	// 随机位置列表必须能往返编解码，包括插值的内部与缩短编码的范围。
	rng := rand.New(rand.NewSource(7))
	for n := 2; n < 40; n++ {
		pos := make([]uint32, n)
		prev := uint32(0)
		for i := range pos {
			prev += uint32(rng.Intn(50)) + 1
			pos[i] = prev
		}
		got, err := DecodePositions(EncodePositions(pos))
		if err != nil || !reflect.DeepEqual(got, pos) {
			t.Fatalf("positions %v -> %v (%v)", pos, got, err)
		}
	}
}

func TestBitStreamAgainstReference(t *testing.T) {
	// BitWriter::encode(value, outof) with outof 11 (bitstream.cc): 5 spare
	// codes exist at width 4, so the middle values 3..7 take 3 bits and the
	// others take 4.  Eight back-to-back codes therefore take 3 bytes for
	// 3-bit values and 4 bytes for 4-bit values, which pins the width rule.
	// 以 outof 11 调用 BitWriter::encode(value, outof)（bitstream.cc）：宽度 4 有
	// 5 个备用码，因此中间值 3..7 用 3 位，其余用 4 位。连续八个码因而对 3 位值占
	// 3 字节、对 4 位值占 4 字节，从而固定了宽度规则。
	for value := uint32(0); value < 11; value++ {
		want := 4
		if value >= 3 && value <= 7 {
			want = 3
		}
		w := NewBitWriter(nil)
		for i := 0; i < 8; i++ {
			w.Encode(value, 11)
		}
		if len(w.Bytes()) != want {
			t.Fatalf("value %d: 8 codes take %d bytes, want %d", value, len(w.Bytes()), want)
		}
		r := NewBitReader(w.Bytes())
		for i := 0; i < 8; i++ {
			if back := r.Decode(11); back != value {
				t.Fatalf("value %d decoded as %d", value, back)
			}
		}
	}
	if !NewBitReader(nil).AtEnd() {
		t.Fatal("empty reader not at end")
	}
}

func TestSynonymsAndSpellingWords(t *testing.T) {
	_, tables := openFixture(t)
	tag, found, err := tables[Synonym].Get([]byte("quick"))
	if err != nil || !found {
		t.Fatalf("synonym quick: %v %v", err, found)
	}
	if syns := DecodeSynonyms(tag); !reflect.DeepEqual(syns, []string{"fast"}) {
		t.Fatalf("synonyms(quick) = %v", syns)
	}
	if re := EncodeSynonyms([]string{"fast"}); !bytes.Equal(re, tag) {
		t.Fatalf("synonym tag %x != stored %x", re, tag)
	}
	words := []string{"apple", "applesauce", "banana", "band", "bandana"}
	if back, err := DecodeSpellingWords(EncodeSpellingWords(words)); err != nil || !reflect.DeepEqual(back, words) {
		t.Fatalf("spelling words %v -> %v (%v)", words, back, err)
	}
}
