// Copyright (C) The Xapian developers (original C++ code).
// Copyright (C) 2026 unphp (Go port).
//
// Ported from xapian-core 2.2.1: net/remoteserver.cc, net/remotetcpserver.cc, net/remoteconnection.cc, api/remotedatabase.cc.
// remote protocol server (wire protocol version 47)
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
// 移植自 xapian-core 2.2.1：net/remoteserver.cc、net/remotetcpserver.cc、net/remoteconnection.cc、api/remotedatabase.cc。
// 远程协议服务端（线路协议版本 47）

package xapian

// Xapian remote wire protocol (protocol version 47.0, as spoken by Xapian
// 2.2.1's xapian-progsrv / xapian-tcpsrv and Xapian::RemoteDatabase).
//
// Framing: every message is [type:1 byte][length: LEB128 uint][body].
// Integers inside bodies use Xapian's pack.h encoding:
//   - pack_uint:        little-endian base-128 varint (high bit = continue)
//   - pack_uint_last:   raw little-endian bytes, only valid at the end of a body
//   - pack_string:      pack_uint(length) + bytes
//   - pack_bool:        '0' or '1'
//   - serialise_double: 8 bytes, IEEE-754, little-endian
//
// This file provides both directions:
//   - ServeXapianWire: a server so native Xapian clients (RemoteDatabase) can
//     use a pure-Go database;
//   - OpenRemoteXapian: a client so this package can use a native
//     xapian-progsrv/xapian-tcpsrv, with query evaluation performed by the
//     server exactly as Xapian's own client does.
// Xapian 远程线路协议（协议版本 47.0，即 Xapian 2.2.1 的
// xapian-progsrv / xapian-tcpsrv 与 Xapian::RemoteDatabase 使用的协议）。
//
// 分帧：每条消息为 [type:1 字节][length: LEB128 uint][body]。
// 消息体内部的整数使用 Xapian 的 pack.h 编码：
//   - pack_uint:        小端 base-128 varint（最高位 = 继续）
//   - pack_uint_last:   原始小端字节，仅在该消息末尾有效
//   - pack_string:      pack_uint(length) + 字节
//   - pack_bool:        '0' 或 '1'
//   - serialise_double: 8 字节，IEEE-754，小端
//
// 本文件提供双向支持：
//   - ServeXapianWire：一个服务端，使原生 Xapian 客户端（RemoteDatabase）
//     能够使用纯 Go 数据库；
//   - OpenRemoteXapian：一个客户端，使本包能够使用原生的
//     xapian-progsrv/xapian-tcpsrv，查询由服务端求值，
//     与 Xapian 自带客户端的行为完全一致。

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
)

const (
	xapianProtocolMajor = 47
	xapianProtocolMinor = 0
)

// Message types (client -> server); values match Xapian's message_type enum.
// 消息类型（客户端 -> 服务端）；取值与 Xapian 的 message_type 枚举一致。
const (
	msgAllTerms = iota
	msgCollFreq
	msgDocument
	msgTermExists
	msgTermFreq
	msgValueStats
	msgKeepAlive
	msgDocLength
	msgQuery
	msgTermList
	msgPositionList
	msgPostList
	msgReopen
	msgUpdate
	msgAddDocument
	msgCancel
	msgDeleteDocumentTerm
	msgCommit
	msgReplaceDocument
	msgReplaceDocumentTerm
	msgDeleteDocument
	msgWriteAccess
	msgGetMetadata
	msgSetMetadata
	msgAddSpelling
	msgRemoveSpelling
	msgGetMSet
	msgShutdown
	msgMetadataKeyList
	msgFreqs
	msgUniqueTerms
	msgWdfDocMax
	msgPositionListCount
	msgReconstructText
	msgSynonymTermList
	msgSynonymKeyList
	msgAddSynonym
	msgRemoveSynonym
	msgClearSynonyms
	msgRequestDocument
	msgMax
)

// Reply types (server -> client); values match Xapian's reply_type enum.
// 回复类型（服务端 -> 客户端）；取值与 Xapian 的 reply_type 枚举一致。
const (
	replyUpdate = iota
	replyException
	replyDone
	replyAllTerms
	replyCollFreq
	replyDocData
	replyTermDoesntExist
	replyTermExists
	replyTermFreq
	replyValueStats
	replyDocLength
	replyStats
	replyTermList
	replyPositionList
	replyPostListHeader
	replyPostList
	replyValue
	replyAddDocument
	replyResults
	replyMetadata
	replyMetadataKeyList
	replyFreqs
	replyUniqueTerms
	replyWdfDocMax
	replyPositionListCount
	replyRemoveSpelling
	replyTermListHeader
	replyReconstructText
	replySynonymTermList
	replySynonymKeyList
)

// ---------- pack.h primitives ----------
// ---------- pack.h 基础原语 ----------

func appendUint(b []byte, v uint64) []byte {
	for v >= 128 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

// appendUintLast appends v as raw little-endian bytes (pack_uint_last).
// appendUintLast 把 v 以原始小端字节追加（pack_uint_last）。
func appendUintLast(b []byte, v uint64) []byte {
	for v != 0 {
		b = append(b, byte(v))
		v >>= 8
	}
	return b
}

func appendString(b []byte, s string) []byte {
	b = appendUint(b, uint64(len(s)))
	return append(b, s...)
}

func appendBool(b []byte, v bool) []byte {
	if v {
		return append(b, '1')
	}
	return append(b, '0')
}

func appendDouble(b []byte, v float64) []byte {
	var tmp [8]byte
	binary.LittleEndian.PutUint64(tmp[:], math.Float64bits(v))
	return append(b, tmp[:]...)
}

// wireReader decodes a message body.
// wireReader 解码消息体。
type wireReader struct {
	b   []byte
	i   int
	err error
}

func (r *wireReader) fail(msg string) {
	if r.err == nil {
		r.err = newError("NetworkError", "bad message (%s)", msg)
	}
}

func (r *wireReader) uint() uint64 {
	if r.err != nil {
		return 0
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

// uintLast decodes pack_uint_last: every remaining byte, little-endian.
// uintLast 解码 pack_uint_last：剩余的所有字节，小端。
func (r *wireReader) uintLast() uint64 {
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

func (r *wireReader) str() string {
	if r.err != nil {
		return ""
	}
	n := r.uint()
	if r.err != nil || n > uint64(len(r.b)-r.i) {
		r.fail("truncated string")
		return ""
	}
	s := string(r.b[r.i : r.i+int(n)])
	r.i += int(n)
	return s
}

func (r *wireReader) boolean() bool {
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

func (r *wireReader) double() float64 {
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

func (r *wireReader) byteVal() byte {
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

func (r *wireReader) rest() []byte {
	if r.err != nil {
		return nil
	}
	b := r.b[r.i:]
	r.i = len(r.b)
	return b
}

// ---------- Query serialisation (api/queryinternal.cc) ----------
// ---------- 查询序列化（api/queryinternal.cc） ----------

const (
	multiwayAnd  = 0x80 | 0<<3
	multiwayOr   = 0x80 | 1<<3
	multiwayNot  = 0x80 | 2<<3
	multiwayXor  = 0x80 | 3<<3
	multiwayMay  = 0x80 | 4<<3
	multiwayFlt  = 0x80 | 5<<3
	multiwaySyn  = 0x80 | 6<<3
	multiwayEli  = 0x80 | 13<<3
	multiwayNear = 0x80 | 14<<3
	multiwayPhr  = 0x80 | 15<<3
)

var wireMultiwayCodes = map[byte]QueryOp{
	0: OpAnd, 1: OpOr, 2: OpAndNot, 3: OpXor, 4: OpAndMaybe, 5: OpFilter,
	6: OpSynonym, 13: OpEliteSet, 14: OpNear, 15: OpPhrase,
}

// serialiseQuery encodes a query tree the way Xapian::Query::serialise does.
// A nil tree encodes as an empty string (a null Query), which matches nothing.
// serialiseQuery 按 Xapian::Query::serialise 的方式编码查询树。
// nil 树编码为空字符串（空查询），它不匹配任何文档。
func serialiseQuery(n *queryNode) []byte {
	if n == nil {
		return nil
	}
	var b []byte
	switch n.op {
	case opMatchAll:
		return []byte{0x0f}
	case opTerm:
		// Code 1: wqf == 1, position 0.
		// 编码 1：wqf == 1，位置 0。
		if len(n.term) == 0 {
			return []byte{0x0f}
		}
		if len(n.term) >= 16 {
			b = append(b, 0x50)
			b = appendUint(b, uint64(len(n.term))-16)
		} else {
			b = append(b, 0x50|byte(len(n.term)))
		}
		return append(b, n.term...)
	case OpScaleWeight:
		b = append(b, 0x0d)
		b = appendDouble(b, n.scale)
		return append(b, serialiseQuery(firstSub(n))...)
	case OpValueRange, OpValueGe, OpValueLe:
		lo, hi := n.value, n.value2
		if n.op == OpValueRange && hi == "" && strings.Contains(lo, "..") {
			// Legacy nodes built by string concatenation.
			// 由字符串拼接构建的旧式节点。
			lo, hi, _ = strings.Cut(lo, "..")
		}
		slot := byte(15)
		if n.slot < 15 {
			slot = byte(n.slot)
		}
		switch n.op {
		case OpValueGe:
			b = append(b, 0x30|slot)
			if n.slot >= 15 {
				b = appendUint(b, uint64(n.slot)-15)
			}
			b = appendString(b, lo)
		case OpValueLe:
			// Encoded as a range with an empty lower bound.
			// 编码为下界为空的区间。
			b = append(b, 0x20|slot)
			if n.slot >= 15 {
				b = appendUint(b, uint64(n.slot)-15)
			}
			b = append(b, 0)
			b = appendString(b, hi)
		default:
			b = append(b, 0x20|slot)
			if n.slot >= 15 {
				b = appendUint(b, uint64(n.slot)-15)
			}
			b = appendString(b, n.value)
			b = appendString(b, n.value2)
		}
		return b
	case OpWildcard:
		b = append(b, 0x0b)
		b = appendUint(b, 0) // max_expansion: unlimited（中文：max_expansion：无限制）
		b = append(b, 0, byte(OpOr))
		// Xapian's QueryParser drops a trailing '*' (the pattern "eng" means
		// every term starting with "eng"); its server treats a literal '*'
		// in the pattern as no match, so strip it for the wire.
		// Xapian 的 QueryParser 会去掉末尾的 '*'（模式 "eng" 表示
		// 以 "eng" 开头的每个词）；其服务端会把模式中的字面 '*'
		// 视为不匹配，因此在发送到线路前将其去掉。
		return appendString(b, n.prefix+strings.TrimSuffix(n.term, "*"))
	case OpEditDistance:
		b = append(b, 0x0a)
		b = appendUint(b, 0)
		b = append(b, 0, byte(OpOr))
		b = appendUint(b, uint64(n.distance))
		b = appendUint(b, uint64(len(n.prefix)))
		return appendString(b, n.prefix+n.term)
	case OpAnd, OpOr, OpAndNot, OpXor, OpAndMaybe, OpFilter, OpSynonym,
		OpEliteSet, OpNear, OpPhrase:
		var first byte
		switch n.op {
		case OpAnd:
			first = multiwayAnd
		case OpOr:
			first = multiwayOr
		case OpAndNot:
			first = multiwayNot
		case OpXor:
			first = multiwayXor
		case OpAndMaybe:
			first = multiwayMay
		case OpFilter:
			first = multiwayFlt
		case OpSynonym:
			first = multiwaySyn
		case OpEliteSet:
			first = multiwayEli
		case OpNear:
			first = multiwayNear
		case OpPhrase:
			first = multiwayPhr
		}
		subs := realSubs(n)
		if len(subs) < 8 {
			b = append(b, first|byte(len(subs)))
		} else {
			b = append(b, first)
			b = appendUint(b, uint64(len(subs))-8)
		}
		// Operators with code >= 13 carry a parameter (window / set size).
		// code >= 13 的运算符携带一个参数（窗口 / 集合大小）。
		if first >= multiwayEli {
			param := uint64(n.distance)
			if n.op == OpPhrase || n.op == OpNear {
				// Our distance is the slop; Xapian stores terms + slop, with
				// the default window being terms + 9.
				// 我们的距离是 slop；Xapian 存储的是 terms + slop，
				// 默认窗口为 terms + 9。
				slop := uint64(n.distance)
				if n.distance == defaultPositionalWindow {
					slop = 9
				}
				param = uint64(len(subs)) + slop
			}
			b = appendUint(b, param)
		}
		for _, s := range subs {
			b = append(b, serialiseQuery(s)...)
		}
		return b
	}
	// Unknown operator: encode as MatchNothing rather than fail the query.
	// 未知运算符：编码为 MatchNothing，而不是让查询失败。
	return []byte{0x00}
}

// realSubs returns the non-nil operands of n.
// realSubs 返回 n 的非 nil 操作数。
func realSubs(n *queryNode) []*queryNode {
	var out []*queryNode
	for _, s := range n.sub {
		if s != nil {
			out = append(out, s)
		}
	}
	return out
}

func firstSub(n *queryNode) *queryNode {
	if len(n.sub) == 0 {
		return nil
	}
	return n.sub[0]
}

// unserialiseQuery decodes Xapian's Query serialisation into a queryNode.
// unserialiseQuery 把 Xapian 的查询序列化解码为 queryNode。
func unserialiseQuery(b []byte) (*queryNode, error) {
	if len(b) == 0 {
		return &queryNode{op: OpAnd}, nil
	}
	r := &wireReader{b: b}
	n := unserialiseQueryNode(r)
	if r.err != nil {
		return nil, r.err
	}
	return n, nil
}

func unserialiseQueryNode(r *wireReader) *queryNode {
	if r.err != nil {
		return nil
	}
	ch := r.byteVal()
	if r.err != nil {
		return nil
	}
	switch ch >> 5 {
	case 4, 5, 6, 7: // multi-way operator（中文：多路运算符）
		nsubs := int(ch & 0x07)
		code := (ch >> 3) & 0x0f
		if nsubs == 0 {
			nsubs = int(r.uint()) + 8
		}
		var parameter uint64
		if code >= 13 {
			parameter = r.uint()
		}
		op, known := wireMultiwayCodes[code]
		if !known {
			r.fail("unknown multi-way operator")
			return nil
		}
		n := &queryNode{op: op}
		if op == OpPhrase || op == OpNear {
			// The parameter is the window (terms + slop); store the slop.
			// 参数是窗口（terms + slop）；存储 slop。
			if parameter > uint64(nsubs) {
				n.distance = uint32(parameter - uint64(nsubs))
			} else {
				n.distance = 1
			}
		} else {
			n.distance = uint32(parameter)
		}
		for i := 0; i < nsubs; i++ {
			sub := unserialiseQueryNode(r)
			if r.err != nil {
				return nil
			}
			n.sub = append(n.sub, sub)
		}
		return n
	case 2, 3: // term（中文：词）
		length := int(ch & 0x0f)
		if length == 0 {
			length = int(r.uint()) + 16
		}
		if length > len(r.b)-r.i {
			r.fail("truncated term")
			return nil
		}
		term := string(r.b[r.i : r.i+length])
		r.i += length
		code := (ch >> 4) & 0x03
		wqf := uint64(0)
		if code > 0 {
			wqf = 1
		}
		if code == 3 {
			wqf = r.uint()
		}
		if code >= 2 {
			r.uint() // position within a phrase; order is the subquery order（中文：短语内的位置；顺序即子查询顺序）
		}
		if wqf == 0 {
			// A term with wqf 0 contributes nothing, like MatchNothing.
			// wqf 为 0 的词不贡献任何内容，就像 MatchNothing。
			return &queryNode{op: OpAnd}
		}
		return &queryNode{op: opTerm, term: term}
	case 1: // value range / GE / LE（中文：值范围 / GE / LE）
		slot := int(ch & 15)
		if slot == 15 {
			slot = int(r.uint()) + 15
		}
		begin := r.str()
		if ch&0x10 != 0 {
			return &queryNode{op: OpValueGe, slot: ValueSlot(slot), value: begin}
		}
		end := r.str()
		if begin == "" {
			return &queryNode{op: OpValueLe, slot: ValueSlot(slot), value: end}
		}
		return &queryNode{op: OpValueRange, slot: ValueSlot(slot), value: begin, value2: end}
	case 0:
		switch ch & 0x1f {
		case 0x00:
			return &queryNode{op: OpAnd}
		case 0x0a: // edit distance（中文：编辑距离）
			r.uint() // max_expansion（中文：max_expansion）
			r.byteVal()
			r.byteVal()
			dist := r.uint()
			prefixLen := r.uint()
			pattern := r.str()
			if prefixLen > uint64(len(pattern)) {
				prefixLen = uint64(len(pattern))
			}
			return &queryNode{op: OpEditDistance, prefix: pattern[:prefixLen], term: pattern[prefixLen:], distance: uint32(dist)}
		case 0x0b: // wildcard（中文：通配符）
			r.uint() // max_expansion（中文：max_expansion）
			r.byteVal()
			r.byteVal()
			pattern := r.str()
			// Xapian's OP_WILDCARD treats a pattern without '*'/'?' as a
			// prefix (the QueryParser emits "eng" for "eng*").
			// Xapian 的 OP_WILDCARD 把不含 '*'/'?' 的模式视为前缀
			// （QueryParser 对 "eng*" 会生成 "eng"）。
			if !strings.ContainsAny(pattern, "*?") {
				pattern += "*"
			}
			return &queryNode{op: OpWildcard, term: pattern}
		case 0x0d: // scale weight（中文：缩放权重）
			scale := r.double()
			sub := unserialiseQueryNode(r)
			return &queryNode{op: OpScaleWeight, scale: scale, sub: []*queryNode{sub}}
		case 0x0e, 0x0f:
			// Xapian::Query::MatchAll: every document, weight 0.
			// Xapian::Query::MatchAll：每个文档，权重为 0。
			return &queryNode{op: opMatchAll}
		}
	}
	r.fail("unknown query serialisation")
	return nil
}

// opMatchAll is an internal leaf matching every live document with weight 0
// (Xapian::Query::MatchAll).
// opMatchAll 是一个内部叶子，以权重 0 匹配每个存活文档
// （Xapian::Query::MatchAll）。
const opMatchAll QueryOp = -2

// ---------- Stats, RSet, Document, Error serialisation ----------
// ---------- 统计、RSet、文档、错误序列化 ----------

type wireTermFreq struct {
	termfreq, reltermfreq, collfreq uint64
}

// serialiseStats encodes Xapian::Weight::Internal.  Terms must be sorted.
// serialiseStats 编码 Xapian::Weight::Internal。词必须是有序的。
func serialiseStats(totalLength, collectionSize, rsetSize uint64,
	doclenLB, doclenUB, uniqueLB, uniqueUB uint64,
	terms []string, freqs map[string]wireTermFreq) []byte {
	var b []byte
	b = appendUint(b, totalLength)
	b = appendUint(b, collectionSize)
	b = appendUint(b, rsetSize)
	b = appendUint(b, doclenLB)
	b = appendUint(b, doclenUB-doclenLB)
	b = appendUint(b, uniqueLB)
	b = appendUint(b, uniqueUB-uniqueLB)
	b = appendBool(b, false) // have_max_part（中文：have_max_part）
	b = appendUint(b, uint64(len(terms)))
	prev := ""
	for _, term := range terms {
		reuse := commonPrefixLen(prev, term, 255)
		if reuse == len(prev) && len(term) <= 255 {
			b = append(b, byte(len(term)))
		} else {
			b = append(b, byte(reuse))
			b = appendUint(b, uint64(len(term)-reuse))
		}
		b = append(b, term[reuse:]...)
		f := freqs[term]
		b = appendUint(b, f.termfreq)
		if rsetSize != 0 {
			b = appendUint(b, f.reltermfreq)
		}
		b = appendUint(b, f.collfreq)
		prev = term
	}
	return b
}

// wireStats is Xapian::Weight::Internal.
// wireStats 即 Xapian::Weight::Internal。
type wireStats struct {
	totalLength, collectionSize, rsetSize  uint64
	doclenLB, doclenUB, uniqueLB, uniqueUB uint64
	haveMaxPart                            bool
	termfreqs                              map[string]wireTermFreq
}

func unserialiseStats(body []byte) (*wireStats, error) {
	r := &wireReader{b: body}
	s := &wireStats{termfreqs: map[string]wireTermFreq{}}
	s.totalLength = r.uint()
	s.collectionSize = r.uint()
	s.rsetSize = r.uint()
	s.doclenLB = r.uint()
	s.doclenUB = s.doclenLB + r.uint()
	s.uniqueLB = r.uint()
	s.uniqueUB = s.uniqueLB + r.uint()
	s.haveMaxPart = r.boolean()
	n := r.uint()
	term := ""
	for ; n > 0 && r.err == nil; n-- {
		if r.i >= len(r.b) {
			r.fail("truncated stats")
			break
		}
		reuse := int(r.b[r.i])
		r.i++
		var addLen int
		if reuse <= len(term) {
			term = term[:reuse]
			addLen = int(r.uint())
			if addLen > len(r.b)-r.i {
				r.fail("truncated stats term")
				break
			}
		} else {
			addLen = reuse - len(term)
		}
		term += string(r.b[r.i : r.i+addLen])
		r.i += addLen
		f := wireTermFreq{termfreq: r.uint()}
		if s.rsetSize != 0 {
			f.reltermfreq = r.uint()
		}
		f.collfreq = r.uint()
		if s.haveMaxPart {
			r.double()
		}
		s.termfreqs[term] = f
	}
	if r.err != nil {
		return nil, newError("SerialisationError", "bad stats: %v", r.err)
	}
	return s, nil
}

func serialiseRSet(docs []uint32) []byte {
	sorted := append([]uint32(nil), docs...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var b []byte
	var last uint64
	for _, d := range sorted {
		b = appendUint(b, uint64(d)-last-1)
		last = uint64(d)
	}
	return b
}

// unserialiseRSet decodes a serialised RSet (delta-encoded sorted docids).
// unserialiseRSet 解码序列化的 RSet（增量编码的有序 docid）。
func unserialiseRSet(b []byte) []uint32 {
	r := &wireReader{b: b}
	var docs []uint32
	var did uint64
	for r.i < len(r.b) && r.err == nil {
		did += r.uint() + 1
		docs = append(docs, uint32(did))
	}
	return docs
}

// serialiseWireDocument encodes a document for MSG_ADDDOCUMENT.
// serialiseWireDocument 为 MSG_ADDDOCUMENT 编码一个文档。
func serialiseWireDocument(rec *docRecord, terms []termPosting) []byte {
	var b []byte
	slots := make([]int, 0, len(rec.Values))
	for slot := range rec.Values {
		slots = append(slots, int(slot))
	}
	sort.Ints(slots)
	b = appendUint(b, uint64(len(slots)))
	for _, slot := range slots {
		b = appendUint(b, uint64(slot))
		b = appendString(b, rec.Values[ValueSlot(slot)])
	}
	b = appendUint(b, uint64(len(terms)))
	for _, t := range terms {
		b = appendString(b, t.Term)
		b = appendUint(b, uint64(t.Wdf))
		b = appendUint(b, uint64(len(t.Pos)))
		var old uint64
		for _, p := range t.Pos {
			b = appendUint(b, uint64(p)-old)
			old = uint64(p)
		}
	}
	return append(b, rec.Data...)
}

func unserialiseWireDocument(body []byte) (*docRecord, []termPosting, error) {
	r := &wireReader{b: body}
	rec := &docRecord{Values: map[ValueSlot]string{}}
	n := r.uint()
	for ; n > 0 && r.err == nil; n-- {
		slot := r.uint()
		rec.Values[ValueSlot(slot)] = r.str()
	}
	var terms []termPosting
	n = r.uint()
	for ; n > 0 && r.err == nil; n-- {
		t := termPosting{Term: r.str()}
		t.Wdf = uint32(r.uint())
		np := r.uint()
		var pos uint64
		for ; np > 0 && r.err == nil; np-- {
			pos += r.uint()
			t.Pos = append(t.Pos, uint32(pos))
		}
		if t.Wdf == 0 && len(t.Pos) == 0 {
			t.Wdf = 1
		}
		terms = append(terms, t)
	}
	if r.err != nil {
		return nil, nil, newError("SerialisationError", "bad document: %v", r.err)
	}
	rec.Data = string(r.rest())
	return rec, terms, nil
}

// wireErrorCodes maps Xapian error type names to their wire codes
// (xapian/errordispatch.h).
// wireErrorCodes 把 Xapian 错误类型名映射到其线路编码
// （xapian/errordispatch.h）。
var wireErrorCodes = map[string]byte{
	"AssertionError": 0, "InvalidArgumentError": 1, "InvalidOperationError": 2,
	"UnimplementedError": 3, "DatabaseError": 4, "DatabaseCorruptError": 5,
	"DatabaseCreateError": 6, "DatabaseLockError": 7, "DatabaseModifiedError": 8,
	"DatabaseOpeningError": 9, "DatabaseVersionError": 10, "DocNotFoundError": 11,
	"FeatureUnavailableError": 12, "InternalError": 13, "NetworkError": 14,
	"NetworkTimeoutError": 15, "QueryParserError": 16, "SerialisationError": 17,
	"RangeError": 18, "WildcardError": 19, "DatabaseNotFoundError": 20,
	"DatabaseClosedError": 21,
}

var wireErrorNames = func() map[byte]string {
	m := map[byte]string{}
	for name, code := range wireErrorCodes {
		m[code] = name
	}
	return m
}()

// serialiseWireError encodes an error as REPLY_EXCEPTION.
// serialiseWireError 把错误编码为 REPLY_EXCEPTION。
func serialiseWireError(err error) []byte {
	code := wireErrorCodes["InternalError"]
	msg := "Unknown remote exception type"
	var xe *XapianError
	if errors.As(err, &xe) {
		if c, found := wireErrorCodes[xe.Type]; found {
			code = c
		}
		msg = xe.Msg
	} else if err != nil {
		msg = err.Error()
	}
	b := []byte{code}
	b = appendString(b, "")
	return appendString(b, msg)
}

// wrapWireError turns a REPLY_EXCEPTION body into a *XapianError.
// wrapWireError 把 REPLY_EXCEPTION 消息体转换为 *XapianError。
func wrapWireError(body []byte, context string) error {
	if len(body) == 0 {
		return newError("InternalError", "Unknown remote exception type")
	}
	r := &wireReader{b: body}
	code := r.byteVal()
	remoteCtx := r.str()
	msg := r.str()
	errStr := string(r.rest())
	name := wireErrorNames[code]
	if name == "" {
		return newError("InternalError", "Unknown remote exception type")
	}
	if context != "" {
		if remoteCtx != "" {
			msg += "; context was: " + remoteCtx
		}
		msg += " (" + context + ")"
	}
	if errStr != "" {
		msg += " (" + errStr + ")"
	}
	return newError(name, "%s", msg)
}

// ---------- connection ----------
// ---------- 连接 ----------

type wireConn struct {
	r *bufio.Reader
	w io.Writer

	writeMu sync.Mutex
}

func newWireConn(rw io.ReadWriter) *wireConn {
	return &wireConn{r: bufio.NewReaderSize(rw, 64<<10), w: rw}
}

func (c *wireConn) readMessage() (byte, []byte, error) {
	first, err := c.r.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	var length uint64
	var shift uint
	for {
		b, err := c.r.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		length |= uint64(b&0x7f) << shift
		if b < 128 {
			break
		}
		shift += 7
		if shift > 63 {
			return 0, nil, newError("NetworkError", "message length overflow")
		}
	}
	if length > 1<<31 {
		return 0, nil, newError("NetworkError", "message too large: %d bytes", length)
	}
	// Do not trust the announced length with the allocator: copy exactly
	// `length` bytes, growing the buffer only as data actually arrives, so a
	// peer that announces a huge body without sending it cannot exhaust
	// memory.
	// 不要直接按对方声明的长度分配内存：只复制恰好 `length` 个字节，
	// 并仅在数据实际到达时扩展缓冲区，
	// 这样声称有巨大消息体却不发送的对端无法耗尽内存。
	var buf bytes.Buffer
	if _, err := io.CopyN(&buf, c.r, int64(length)); err != nil {
		return 0, nil, newError("NetworkError", "short read: %v", err)
	}
	return first, buf.Bytes(), nil
}

func (c *wireConn) send(typ byte, body []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	hdr := []byte{typ}
	hdr = appendUint(hdr, uint64(len(body)))
	if _, err := c.w.Write(hdr); err != nil {
		return err
	}
	if len(body) > 0 {
		if _, err := c.w.Write(body); err != nil {
			return err
		}
	}
	return nil
}

// commonPrefixLen returns the length of the common prefix of a and b, capped
// at max.
// commonPrefixLen 返回 a 与 b 的公共前缀长度，上限为 max。
func commonPrefixLen(a, b string, max int) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n > max {
		n = max
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

// appendFrontCoded appends term to b using front-coding against prev, as the
// REPLY_ALLTERMS / REPLY_TERMLIST / synonym lists do.
// appendFrontCoded 使用相对 prev 的前端编码把 term 追加到 b，
// 与 REPLY_ALLTERMS / REPLY_TERMLIST / 同义词列表的做法一致。
func appendFrontCoded(b []byte, prev, term string) []byte {
	reuse := commonPrefixLen(prev, term, 255)
	b = append(b, byte(reuse))
	b = appendUint(b, uint64(len(term)-reuse))
	return append(b, term[reuse:]...)
}

// decodeFrontCodedList decodes a front-coded term list, optionally followed
// by one packed integer per entry.
// decodeFrontCodedList 解码前端编码的词表，
// 其后可以选择性地每个条目跟一个打包整数。
func decodeFrontCodedList(body []byte, withFreq bool) ([]string, []uint64, error) {
	r := &wireReader{b: body}
	var terms []string
	var freqs []uint64
	prev := ""
	for r.i < len(r.b) && r.err == nil {
		reuse := int(r.byteVal())
		if reuse > len(prev) {
			r.fail("bad front-coded list")
			break
		}
		addLen := int(r.uint())
		if addLen > len(r.b)-r.i {
			r.fail("truncated front-coded list")
			break
		}
		term := prev[:reuse] + string(r.b[r.i:r.i+addLen])
		r.i += addLen
		terms = append(terms, term)
		if withFreq {
			freqs = append(freqs, r.uint())
		}
		prev = term
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	return terms, freqs, nil
}

// ---------- server ----------
// ---------- 服务端 ----------

// ServeXapianWire serves db to one native Xapian client over rwc using
// Xapian's remote protocol (version 47).  It blocks until the client
// disconnects, sends MSG_SHUTDOWN, or the stream fails; rwc is closed on
// return.  Queries are evaluated on this side, as with xapian-progsrv.
// ServeXapianWire 通过 rwc 使用 Xapian 远程协议（版本 47）为单个原生 Xapian 客户端
// 提供 db。它会阻塞，直到客户端断开、发送 MSG_SHUTDOWN 或流出错；
// 返回时会关闭 rwc。查询在本端求值，与 xapian-progsrv 一致。
func ServeXapianWire(db *Database, rwc io.ReadWriteCloser) error {
	return serveXapianWire(db, rwc, nil)
}

func serveXapianWire(db *Database, rwc io.ReadWriteCloser, shared *sync.Mutex) error {
	if db == nil || db.st == nil {
		return newError("InvalidArgumentError", "ServeXapianWire: nil database")
	}
	if rwc == nil {
		return newError("InvalidArgumentError", "ServeXapianWire: nil stream")
	}
	defer rwc.Close()
	s := &wireServer{db: db, conn: newWireConn(rwc), shared: shared, serverWritable: db.writable}
	return s.run()
}

// ServeXapianWireStdio serves one native Xapian client over stdin/stdout, for
// use with Xapian::RemoteDatabase("..", "program") / xapian-progsrv.
// ServeXapianWireStdio 通过 stdin/stdout 为单个原生 Xapian 客户端提供服务，
// 用于 Xapian::RemoteDatabase("..", "program") / xapian-progsrv。
func ServeXapianWireStdio(db *Database) error {
	return ServeXapianWire(db, &stdioReadWriteCloser{r: os.Stdin, w: os.Stdout})
}

// ListenXapianWire listens on addr and serves native Xapian clients; each
// connection is handled in its own goroutine.  It returns when Accept fails.
// Like xapian-tcpsrv, every connection gets its own handle opened
// read-only; a client requesting write access (MSG_WRITEACCESS) upgrades
// its own connection to a writable handle, and the on-disk lock makes a
// second concurrent writer fail with DatabaseLockError.  When db is a
// writable database with an on-disk path, db is closed before serving (the
// server itself must not hold the writer lock) and must not be used after
// this call.
// ListenXapianWire 在 addr 上监听并服务原生 Xapian 客户端；
// 每个连接都在自己的 goroutine 中处理。Accept 失败时返回。
// 与 xapian-tcpsrv 一样，每个连接都会获得一个以只读方式打开的独立句柄；
// 请求写权限（MSG_WRITEACCESS）的客户端会把自己的连接升级为可写句柄，
// 磁盘锁会让第二个并发写者以 DatabaseLockError 失败。
// 如果 db 是带磁盘路径的可写数据库，服务前会关闭 db
// （服务器自身不得持有写者锁），且此调用之后不得再使用 db。
func ListenXapianWire(db *Database, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	// Like xapian-tcpsrv (a RemoteServer per connection), every connection
	// gets its own handle opened read-only, so a MSG_REOPEN from one
	// client never swaps tables under another.  A client that asks for
	// write access (MSG_WRITEACCESS) upgrades its own connection to a
	// writable handle; the on-disk lock makes a second writer fail with
	// DatabaseLockError, as with libxapian.  Only a database without a
	// reopenable path (in-memory, composite) is shared, serialised by
	// shared.
	// 与 xapian-tcpsrv（每个连接一个 RemoteServer）一样，
	// 每个连接都会获得一个以只读方式打开的独立句柄，
	// 因此一个客户端的 MSG_REOPEN 绝不会在另一个客户端脚下更换表。
	// 请求写权限（MSG_WRITEACCESS）的客户端会把自己的连接升级为可写句柄；
	// 磁盘锁会让第二个写者以 DatabaseLockError 失败，与 libxapian 一致。
	// 只有没有可重新打开路径的数据库（内存库、复合库）才被共享，
	// 并由 shared 串行化。
	var shared sync.Mutex
	path, reopenable := databasePath(db)
	serverWritable := db.writable
	if reopenable && serverWritable {
		// Like xapian-tcpsrv (which opens the database DB_CREATE_OR_OPEN
		// only to check it is writable, then closes it before serving),
		// the server process holds no writer lock: a connection's
		// MSG_WRITEACCESS opens the writable handle and the on-disk lock
		// arbitrates between connections.  The caller's writable handle is
		// released here; it must not be used afterwards.
		// 与 xapian-tcpsrv 一样（它仅以 DB_CREATE_OR_OPEN 打开数据库
		// 以确认其可写，然后在提供服务前关闭），
		// 服务端进程不持有写者锁：连接的 MSG_WRITEACCESS 会打开可写句柄，
		// 由磁盘锁在连接之间仲裁。调用方的可写句柄在此处被释放；
		// 之后不得再使用它。
		db.Close()
		ro, err := openServerHandle(path, db, false)
		if err != nil {
			return err
		}
		defer ro.Close()
		db = ro
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go func(c net.Conn) {
			h, sh := db, &shared
			if reopenable {
				sh = nil
				if own, err := openServerHandle(path, db, false); err == nil {
					h = own
				}
			}
			srv := &wireServer{db: h, conn: newWireConn(c), shared: sh,
				serverWritable: serverWritable, serverPath: path}
			defer rwcClose(c)
			_ = srv.run()
			srv.closeHandles(db)
		}(conn)
	}
}

// rwcClose closes a connection, ignoring errors.
// rwcClose 关闭连接，忽略错误。
func rwcClose(c net.Conn) { _ = c.Close() }

// openServerHandle opens a per-connection handle of the same kind as the
// server's database in the requested mode.
// openServerHandle 以请求的模式打开一个与服务端数据库同类型的
// 每连接句柄。
func openServerHandle(path string, like *Database, writable bool) (*Database, error) {
	if like.glass {
		if writable {
			return OpenWritableGlass(path)
		}
		return OpenGlass(path)
	}
	if writable {
		return OpenWritable(path)
	}
	return Open(path)
}

// databasePath reports the on-disk path of a single on-disk database (glass
// directory/single file or this package's own format); false for composite
// or in-memory handles.
// databasePath 报告单个磁盘数据库的磁盘路径
// （glass 目录/单文件或本包自有格式）；
// 复合句柄或内存句柄返回 false。
func databasePath(db *Database) (string, bool) {
	switch st := db.st.(type) {
	case *lockedGlassStorage:
		return st.dir, true
	case *diskStorage:
		return st.path, true
	case *glassWritableStorage:
		return st.path, true
	}
	return "", false
}

type wireServer struct {
	db   *Database
	conn *wireConn
	// shared serialises every use of db when the handle is shared between
	// connections (nil when this connection owns its handle).
	// 当句柄在连接之间共享时，shared 串行化对 db 的每次使用
	// （本连接独有句柄时为 nil）。
	shared *sync.Mutex
	loaded *Database // a read-only handle reopened after an on-disk change（中文：磁盘发生变化后重新打开的只读句柄）
	// writable is set once the client requested write access
	// (MSG_WRITEACCESS); the database handle must be writable for that.
	// 客户端请求写权限（MSG_WRITEACCESS）后会设置 writable；
	// 为此数据库句柄必须是可写的。
	writable bool
	// serverWritable/serverPath describe the server's database: a writable
	// server lets a connection upgrade its own handle on MSG_WRITEACCESS.
	// serverWritable/serverPath 描述服务端的数据库：
	// 可写服务端允许连接在 MSG_WRITEACCESS 时升级自己的句柄。
	serverWritable bool
	serverPath     string
	// own tracks the handles this connection opened itself.
	// own 跟踪本连接自己打开的句柄。
	own []*Database
}

func (s *wireServer) send(typ byte, body []byte) { _ = s.conn.send(typ, body) }

func (s *wireServer) sendError(err error) {
	_ = s.conn.send(replyException, serialiseWireError(err))
}

func (s *wireServer) run() error {
	// Handshake: the server speaks first with REPLY_UPDATE.
	// 握手：服务端先发送 REPLY_UPDATE。
	s.locked(s.msgUpdate)
	for {
		typ, body, err := s.conn.readMessage()
		if err != nil {
			return err
		}
		if typ == msgShutdown {
			return nil
		}
		if typ >= msgMax {
			s.sendError(newError("InvalidArgumentError", "Unexpected message type %d", typ))
			continue
		}
		s.locked(func() { s.dispatch(typ, body) })
	}
}

// locked runs f with the shared-handle mutex when there is one.
// 存在共享句柄互斥锁时，locked 持锁运行 f。
func (s *wireServer) locked(f func()) {
	if s.shared != nil {
		s.shared.Lock()
		defer s.shared.Unlock()
	}
	f()
}

func (s *wireServer) dispatch(typ byte, body []byte) {
	defer func() {
		if r := recover(); r != nil {
			s.sendError(newError("InternalError", "server panic: %v", r))
		}
	}()
	switch typ {
	case msgAllTerms:
		s.msgAllTerms(string(body))
	case msgCollFreq:
		var v uint64
		if ti, ok := s.db.st.TermInfo(string(body)); ok {
			v = ti.TotalWdf
		}
		s.send(replyCollFreq, appendUintLast(nil, v))
	case msgDocument:
		s.msgDocument(body)
	case msgTermExists:
		if _, ok := s.db.st.TermInfo(string(body)); ok {
			s.send(replyTermExists, nil)
		} else {
			s.send(replyTermDoesntExist, nil)
		}
	case msgTermFreq:
		var v uint64
		if ti, ok := s.db.st.TermInfo(string(body)); ok {
			v = uint64(ti.DocFreq)
		}
		s.send(replyTermFreq, appendUintLast(nil, v))
	case msgValueStats:
		s.msgValueStats(body)
	case msgKeepAlive:
		s.send(replyDone, nil)
	case msgDocLength:
		r := &wireReader{b: body}
		var v uint64
		if rec, err := s.db.st.GetDoc(uint32(r.uintLast())); err == nil && rec != nil {
			v = uint64(rec.DocLen)
		}
		s.send(replyDocLength, appendUintLast(nil, v))
	case msgQuery:
		s.msgQuery(body)
	case msgTermList:
		r := &wireReader{b: body}
		s.msgTermList(uint32(r.uintLast()))
	case msgPositionList:
		s.msgPositionList(body)
	case msgPostList:
		s.msgPostList(string(body))
	case msgReopen:
		s.msgReopen()
	case msgUpdate:
		s.msgUpdate()
	case msgAddDocument:
		s.msgAddDocument(body)
	case msgCancel:
		s.send(replyDone, nil)
	case msgDeleteDocumentTerm:
		term := string(body)
		s.requireWrite(func() { s.finish(s.db.DeleteDocumentByTerm(term)) })
	case msgCommit:
		s.requireWrite(func() { s.finish(s.db.st.Commit()) })
	case msgReplaceDocument:
		s.msgReplaceDocument(body)
	case msgReplaceDocumentTerm:
		s.msgReplaceDocumentTerm(body)
	case msgDeleteDocument:
		r := &wireReader{b: body}
		s.requireWrite(func() { s.finish(s.db.DeleteDocument(uint(r.uintLast()))) })
	case msgWriteAccess:
		s.msgWriteAccess()
	case msgGetMetadata:
		// db->get_metadata(key): the empty string when the key is unset (or
		// the backend keeps no metadata).
		// db->get_metadata(key)：键未设置时返回空字符串
		// （或后端不保存元数据）。
		s.send(replyMetadata, []byte(s.db.Metadata(string(body))))
	case msgSetMetadata:
		s.requireWrite(func() { s.send(replyDone, nil) }) // no metadata support（中文：不支持元数据）
	case msgAddSpelling:
		s.msgAddSpelling(body)
	case msgRemoveSpelling:
		s.msgRemoveSpelling(body)
	case msgGetMSet:
		// Only valid inside msgQuery; report a protocol error.
		// 仅在 msgQuery 内有效；否则报告协议错误。
		s.sendError(newError("NetworkError", "Unexpected MSG_GETMSET"))
	case msgMetadataKeyList:
		s.send(replyMetadataKeyList, nil)
	case msgFreqs:
		var b []byte
		if ti, ok := s.db.st.TermInfo(string(body)); ok {
			b = appendUint(b, uint64(ti.DocFreq))
			b = appendUintLast(b, ti.TotalWdf)
		} else {
			b = appendUint(b, 0)
			b = appendUintLast(b, 0)
		}
		s.send(replyFreqs, b)
	case msgUniqueTerms:
		r := &wireReader{b: body}
		did := uint32(r.uintLast())
		terms, err := s.docTerms(did)
		if err != nil {
			s.sendError(err)
			return
		}
		s.send(replyUniqueTerms, appendUintLast(nil, uint64(len(terms))))
	case msgWdfDocMax:
		r := &wireReader{b: body}
		did := uint32(r.uintLast())
		terms, err := s.docTerms(did)
		if err != nil {
			s.sendError(err)
			return
		}
		var max uint64
		for _, t := range terms {
			if uint64(t.Wdf) > max {
				max = uint64(t.Wdf)
			}
		}
		s.send(replyWdfDocMax, appendUintLast(nil, max))
	case msgPositionListCount:
		r := &wireReader{b: body}
		did := uint32(r.uint())
		// libxapian starts from termlist_begin(did): a missing document is
		// a DocNotFoundError, not a count of 0.
		// libxapian 从 termlist_begin(did) 开始：缺失的文档会得到 DocNotFoundError，
		// 而不是计数 0。
		if rec, err := s.db.st.GetDoc(did); err != nil {
			s.sendError(err)
			return
		} else if rec == nil {
			s.sendError(newError("DocNotFoundError", "Document id %d not found", did))
			return
		}
		posts, err := s.db.st.Postings(string(r.rest()))
		if err != nil {
			s.sendError(err)
			return
		}
		s.send(replyPositionListCount, appendUintLast(nil, uint64(len(postingPositions(posts, did)))))
	case msgReconstructText:
		s.send(replyReconstructText, nil)
	case msgSynonymTermList:
		var b []byte
		prev := ""
		for _, syn := range s.synonyms(string(body)) {
			b = appendFrontCoded(b, prev, syn)
			prev = syn
		}
		s.send(replySynonymTermList, b)
	case msgSynonymKeyList:
		var b []byte
		prev := ""
		for _, key := range s.synonymKeys() {
			if !strings.HasPrefix(key, string(body)) {
				continue
			}
			b = appendFrontCoded(b, prev, key)
			prev = key
		}
		s.send(replySynonymKeyList, b)
	case msgAddSynonym:
		r := &wireReader{b: body}
		term := r.str()
		syn := string(r.rest())
		s.requireWrite(func() { s.finish(s.db.AddSynonym(term, syn)) })
	case msgRemoveSynonym:
		r := &wireReader{b: body}
		term := r.str()
		syn := string(r.rest())
		s.requireWrite(func() { s.finish(s.db.RemoveSynonym(term, syn)) })
	case msgClearSynonyms:
		s.requireWrite(func() { s.finish(s.db.ClearSynonyms(string(body))) })
	case msgRequestDocument:
		s.send(replyDone, nil)
	default:
		s.sendError(newError("InvalidArgumentError", "Unexpected message type %d", typ))
	}
}

// finish replies REPLY_DONE for a completed write, or the error.
// finish 对完成的写入回复 REPLY_DONE，或回复错误。
func (s *wireServer) finish(err error) {
	if err != nil {
		s.sendError(err)
		return
	}
	s.send(replyDone, nil)
}

// requireWrite runs fn only when the client holds write access.
// requireWrite 仅在客户端持有写权限时运行 fn。
func (s *wireServer) requireWrite(fn func()) {
	if !s.writable {
		s.sendError(newError("InvalidOperationError", "Server is read-only"))
		return
	}
	fn()
}

func (s *wireServer) msgWriteAccess() {
	if !s.serverWritable {
		s.sendError(newError("InvalidOperationError", "Server is read-only"))
		return
	}
	if !s.db.writable {
		// Upgrade this connection's own handle (RemoteServer::write_access);
		// the on-disk lock makes a concurrent writer fail like libxapian.
		// 升级本连接自己的句柄（RemoteServer::write_access）；
		// 磁盘锁会让并发写者像 libxapian 一样失败。
		w, err := openServerHandle(s.serverPath, s.db, true)
		if err != nil {
			s.sendError(err)
			return
		}
		s.own = append(s.own, w)
		s.db = w
	}
	s.writable = true
	s.msgUpdate()
}

// closeHandles closes the handles this connection opened (the server's own
// handle is left alone).
// closeHandles 关闭本连接打开的句柄（服务端自己的句柄保持不变）。
func (s *wireServer) closeHandles(server *Database) {
	for _, h := range s.own {
		h.Close()
	}
	if s.db != nil && s.db != server && !containsHandle(s.own, s.db) {
		s.db.Close()
	}
	s.own = nil
}

func containsHandle(hs []*Database, h *Database) bool {
	for _, x := range hs {
		if x == h {
			return true
		}
	}
	return false
}

func (s *wireServer) msgUpdate() {
	st := s.db.st
	var b []byte
	b = append(b, xapianProtocolMajor, xapianProtocolMinor)
	numDocs := uint64(st.DocCount())
	b = appendUint(b, numDocs)
	b = appendUint(b, uint64(st.NextDocID()-1)-numDocs)
	var lb, ub uint64
	if numDocs > 0 {
		lb, ub = s.docLengthBounds()
	}
	b = appendUint(b, lb)
	b = appendUint(b, ub-lb)
	b = appendBool(b, s.hasPositions())
	b = appendUint(b, st.TotalDocLen())
	// libxapian appends the database uuid (raw, not length-prefixed).
	// libxapian 追加数据库 uuid（原始字节，不带长度前缀）。
	s.send(replyUpdate, append(b, s.db.UUID()...))
}

// docLengthBounds returns the minimum and maximum document length.
// docLengthBounds 返回最小和最大文档长度。
func (s *wireServer) docLengthBounds() (uint64, uint64) {
	next := s.db.st.NextDocID()
	lb, ub := uint64(math.MaxUint32), uint64(0)
	for id := uint32(1); id < next; id++ {
		if p, ok := s.db.st.(docLenProvider); ok {
			l := uint64(p.DocLen(id))
			if l == 0 {
				continue
			}
			if l < lb {
				lb = l
			}
			if l > ub {
				ub = l
			}
			continue
		}
		rec, err := s.db.st.GetDoc(id)
		if err != nil || rec == nil {
			continue
		}
		if uint64(rec.DocLen) < lb {
			lb = uint64(rec.DocLen)
		}
		if uint64(rec.DocLen) > ub {
			ub = uint64(rec.DocLen)
		}
	}
	if lb > ub {
		lb, ub = 0, 0
	}
	return lb, ub
}

// hasPositions reports whether any document carries positional information.
// hasPositions 报告是否有任意文档携带位置信息。
func (s *wireServer) hasPositions() bool {
	for _, term := range s.db.st.AllTerms() {
		posts, err := s.db.st.Postings(term)
		if err != nil {
			continue
		}
		for i := range posts {
			if len(posts[i].Pos) > 0 {
				return true
			}
		}
	}
	return false
}

func (s *wireServer) msgAllTerms(prefix string) {
	var b []byte
	prev := prefix
	for _, term := range s.db.st.AllTerms() {
		if !strings.HasPrefix(term, prefix) {
			continue
		}
		b = appendFrontCoded(b, prev, term)
		ti, _ := s.db.st.TermInfo(term)
		b = appendUint(b, uint64(ti.DocFreq))
		prev = term
	}
	s.send(replyAllTerms, b)
}

func (s *wireServer) msgValueStats(body []byte) {
	r := &wireReader{b: body}
	slot := ValueSlot(r.uintLast())
	freq := uint64(0)
	lower, upper := "", ""
	next := s.db.st.NextDocID()
	for id := uint32(1); id < next; id++ {
		rec, err := s.db.st.GetDoc(id)
		if err != nil || rec == nil {
			continue
		}
		v, ok := rec.Values[slot]
		if !ok {
			continue
		}
		freq++
		if freq == 1 || v < lower {
			lower = v
		}
		if v > upper {
			upper = v
		}
	}
	b := appendUint(nil, freq)
	b = appendString(b, lower)
	b = append(b, upper...)
	s.send(replyValueStats, b)
}

// docTerms returns a document's terms, falling back to a term scan when the
// storage has no per-document term lists.
// docTerms 返回文档的词，当存储没有每文档词表时回退到扫描词。
func (s *wireServer) docTerms(did uint32) ([]termPosting, error) {
	if p, ok := s.db.st.(docTermsProvider); ok {
		terms, err := p.DocTerms(did)
		if err == nil || !errors.Is(err, errDocTermsUnavailable) {
			return terms, err
		}
	}
	var out []termPosting
	for _, term := range s.db.st.AllTerms() {
		posts, err := s.db.st.Postings(term)
		if err != nil {
			return nil, err
		}
		if idx := postingIndex(posts, did); idx >= 0 {
			out = append(out, termPosting{Term: term, Wdf: posts[idx].Wdf, Pos: posts[idx].Pos})
		}
	}
	return out, nil
}

// postingIndex returns the index of did in a docid-sorted list, or -1.
// postingIndex 返回 did 在按 docid 排序的列表中的索引，或 -1。
func postingIndex(posts []posting, did uint32) int {
	lo, hi := 0, len(posts)
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		if posts[m].DocID < did {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo < len(posts) && posts[lo].DocID == did {
		return lo
	}
	return -1
}

func (s *wireServer) msgTermList(did uint32) {
	rec, err := s.db.st.GetDoc(did)
	if err != nil {
		s.sendError(err)
		return
	}
	if rec == nil {
		s.sendError(newError("DocNotFoundError", "Document not found"))
		return
	}
	terms, err := s.docTerms(did)
	if err != nil {
		s.sendError(err)
		return
	}
	b := appendUint(nil, uint64(rec.DocLen))
	b = appendUintLast(b, uint64(len(terms)))
	s.send(replyTermListHeader, b)
	b = nil
	prev := ""
	for _, t := range terms {
		b = appendFrontCoded(b, prev, t.Term)
		ti, _ := s.db.st.TermInfo(t.Term)
		b = appendUint(b, uint64(t.Wdf))
		b = appendUint(b, uint64(ti.DocFreq))
		prev = t.Term
	}
	s.send(replyTermList, b)
}

func (s *wireServer) msgDocument(body []byte) {
	r := &wireReader{b: body}
	did := uint32(r.uintLast())
	rec, err := s.db.st.GetDoc(did)
	if err != nil {
		s.sendError(err)
		return
	}
	if rec == nil {
		s.sendError(newError("DocNotFoundError", "Document not found"))
		return
	}
	s.send(replyDocData, []byte(rec.Data))
	slots := make([]int, 0, len(rec.Values))
	for slot := range rec.Values {
		slots = append(slots, int(slot))
	}
	sort.Ints(slots)
	for _, slot := range slots {
		b := appendUint(nil, uint64(slot))
		s.send(replyValue, append(b, rec.Values[ValueSlot(slot)]...))
	}
	s.send(replyDone, nil)
}

func (s *wireServer) msgPostList(term string) {
	posts, err := s.db.st.Postings(term)
	if err != nil {
		s.sendError(err)
		return
	}
	s.send(replyPostListHeader, appendUintLast(nil, uint64(len(posts))))
	var b []byte
	var last uint64
	for _, p := range posts {
		b = appendUint(b, uint64(p.DocID)-last-1)
		b = appendUint(b, uint64(p.Wdf))
		last = uint64(p.DocID)
	}
	s.send(replyPostList, b)
}

// positionDeltas packs a position list as deltas from the previous position
// (first delta from -1), as MSG_POSITIONLIST replies do.
// positionDeltas 把位置列表打包为相对前一位置的增量
// （首个增量相对 -1），与 MSG_POSITIONLIST 回复的做法一致。
func positionDeltas(pos []uint32) []byte {
	sorted := append([]uint32(nil), pos...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var b []byte
	var last int64 = -1
	for _, v := range sorted {
		b = appendUint(b, uint64(int64(v)-last-1))
		last = int64(v)
	}
	return b
}

func (s *wireServer) msgPositionList(body []byte) {
	r := &wireReader{b: body}
	did := uint32(r.uint())
	posts, err := s.db.st.Postings(string(r.rest()))
	if err != nil {
		s.sendError(err)
		return
	}
	var b []byte
	if idx := postingIndex(posts, did); idx >= 0 {
		b = positionDeltas(posts[idx].Pos)
	}
	s.send(replyPositionList, b)
}

// msgReopen reloads the database if its on-disk state changed, as
// Xapian::Database::reopen() does for a read-only handle.
// 若数据库的磁盘状态发生变化，msgReopen 会重新加载它，
// 与 Xapian::Database::reopen() 对只读句柄的行为一致。
func (s *wireServer) msgReopen() {
	if s.writable {
		s.send(replyDone, nil)
		return
	}
	changed, err := s.db.Reopen()
	if err != nil || !changed {
		s.send(replyDone, nil)
		return
	}
	s.msgUpdate()
}

func (s *wireServer) msgAddDocument(body []byte) {
	s.requireWrite(func() {
		rec, terms, err := unserialiseWireDocument(body)
		if err != nil {
			s.sendError(err)
			return
		}
		did, err := s.db.st.Add(rec, terms)
		if err != nil {
			s.sendError(err)
			return
		}
		s.send(replyAddDocument, appendUintLast(nil, uint64(did)))
	})
}

func (s *wireServer) msgReplaceDocument(body []byte) {
	r := &wireReader{b: body}
	did := uint32(r.uint())
	doc := append([]byte(nil), r.rest()...)
	s.requireWrite(func() {
		rec, terms, err := unserialiseWireDocument(doc)
		if err != nil {
			s.sendError(err)
			return
		}
		s.finish(s.db.st.Replace(did, rec, terms))
	})
}

func (s *wireServer) msgReplaceDocumentTerm(body []byte) {
	r := &wireReader{b: body}
	unique := r.str()
	doc := r.rest()
	s.requireWrite(func() {
		rec, terms, err := unserialiseWireDocument(doc)
		if err != nil {
			s.sendError(err)
			return
		}
		did, err := s.replaceByTerm(unique, rec, terms)
		if err != nil {
			s.sendError(err)
			return
		}
		s.send(replyAddDocument, appendUintLast(nil, uint64(did)))
	})
}

// replaceByTerm implements replace_document(unique_term, doc) at the storage
// level: an upsert keyed by a term carried by exactly one document.
// replaceByTerm 在存储层实现 replace_document(unique_term, doc)：
// 以恰好由一个文档携带的词为键执行 upsert。
func (s *wireServer) replaceByTerm(unique string, rec *docRecord, terms []termPosting) (uint32, error) {
	posts, err := s.db.st.Postings(unique)
	if err != nil {
		return 0, err
	}
	switch len(posts) {
	case 0:
		return s.db.st.Add(rec, terms)
	case 1:
		id := posts[0].DocID
		if err := s.db.st.Replace(id, rec, terms); err != nil {
			return 0, err
		}
		return id, nil
	}
	return 0, newError("InvalidArgumentError", "Multiple documents have term %q", unique)
}

func (s *wireServer) msgAddSpelling(body []byte) {
	r := &wireReader{b: body}
	inc := uint32(r.uint())
	word := string(r.rest())
	s.requireWrite(func() { s.finish(s.db.AddSpelling(word, inc)) })
}

func (s *wireServer) msgRemoveSpelling(body []byte) {
	r := &wireReader{b: body}
	dec := uint32(r.uint())
	word := string(r.rest())
	if !s.writable {
		s.sendError(newError("InvalidOperationError", "Server is read-only"))
		return
	}
	unused, err := s.db.RemoveSpelling(word, dec)
	if err != nil {
		s.sendError(err)
		return
	}
	s.send(replyRemoveSpelling, appendUintLast(nil, uint64(unused)))
}

func (s *wireServer) synonyms(term string) []string {
	ex, ok := s.db.st.(extraStorage)
	if !ok {
		return nil
	}
	return ex.Synonyms(term)
}

func (s *wireServer) synonymKeys() []string {
	ex, ok := s.db.st.(extraStorage)
	if !ok {
		return nil
	}
	return ex.SynonymKeys()
}

// msgQuery runs the two-phase query protocol: decode the query and Enquire
// settings, send our statistics, then wait for MSG_GETMSET and reply with
// the serialised MSet.
// msgQuery 运行两阶段查询协议：解码查询和 Enquire 设置，
// 发送己方的统计信息，然后等待 MSG_GETMSET 并回复序列化的 MSet。
func (s *wireServer) msgQuery(body []byte) {
	r := &wireReader{b: body}
	serialisedQuery := r.str()
	query, err := unserialiseQuery([]byte(serialisedQuery))
	if err != nil {
		s.sendError(err)
		return
	}
	r.uint() // qlen (informational)（中文：qlen（信息性））
	collapseMax := r.uint()
	var collapseKey uint64
	if collapseMax != 0 {
		collapseKey = r.uint()
	}
	r.byteVal() // docid_order (only the default is supported)（中文：docid_order（仅支持默认值））
	sortBy := r.byteVal()
	var sortKey uint64
	if sortBy != 0 {
		sortKey = r.uint()
	}
	sortValueForward := r.boolean()
	r.double() // time_limit（中文：time_limit）
	percentThreshold := int(r.byteVal())
	weightThreshold := r.double()
	wtname := r.str()
	if wtname != "bm25" && wtname != "Bo1" && wtname != "bo1" && wtname != "trad" {
		s.sendError(newError("InvalidArgumentError", "Weighting scheme %s not registered", wtname))
		return
	}
	serialisedWeight := r.str()
	k1, k2, k3, bParam, minNormlen := 1.0, 0.0, 1.0, 0.5, 0.5
	if wtname == "bm25" {
		wr := &wireReader{b: []byte(serialisedWeight)}
		k1 = wr.double()
		k2 = wr.double()
		k3 = wr.double()
		bParam = wr.double()
		minNormlen = wr.double()
		if wr.err != nil {
			s.sendError(newError("SerialisationError", "Bad BM25Weight serialisation"))
			return
		}
		// k2 scales the within-document frequency term and k3 the query
		// frequency term; the evaluator implements Xapian's defaults only.
		// k2 缩放文档内词频项，k3 缩放查询词频项；
		// 该求值器仅实现 Xapian 的默认值。
		if k2 != 0 || k3 != 1 {
			s.sendError(newError("UnimplementedError", "BM25 k2/k2 parameters other than Xapian's defaults are not supported"))
			return
		}
	}
	rsetDocs := unserialiseRSet([]byte(r.str()))
	// Match spies: acknowledged but not applied (each is type + serialisation).
	// 匹配 spy：会被确认但不应用（每个为类型 + 序列化数据）。
	for r.i < len(r.b) && r.err == nil {
		r.str()
		r.str()
	}
	if r.err != nil {
		s.sendError(r.err)
		return
	}

	// Phase 1: statistics for the query terms.
	// 阶段 1：查询词的统计信息。
	st := s.db.st
	termSet := map[string]struct{}{}
	collectLeafTerms(query, termSet)
	// Wildcards and fuzzy terms contribute every matching term's statistics.
	// 通配符和模糊词会贡献每个匹配词的统计信息。
	expanded := []string{}
	for term := range termSet {
		if strings.ContainsAny(term, "*?") {
			for _, t := range st.AllTerms() {
				if globMatch(term, t) {
					expanded = append(expanded, t)
				}
			}
		}
	}
	for _, t := range expanded {
		termSet[t] = struct{}{}
	}
	terms := make([]string, 0, len(termSet))
	freqs := make(map[string]wireTermFreq, len(termSet))
	for term := range termSet {
		terms = append(terms, term)
		ti, ok := st.TermInfo(term)
		if !ok {
			continue
		}
		freqs[term] = wireTermFreq{termfreq: uint64(ti.DocFreq), collfreq: ti.TotalWdf}
	}
	for _, d := range rsetDocs {
		dterms, err := s.docTerms(d)
		if err != nil {
			continue
		}
		for _, t := range dterms {
			if f, ok := freqs[t.Term]; ok {
				f.reltermfreq++
				freqs[t.Term] = f
			}
		}
	}
	sort.Strings(terms)
	var lb, ub uint64
	if st.DocCount() > 0 {
		lb, ub = s.docLengthBounds()
	}
	if err := s.conn.send(replyStats, serialiseStats(st.TotalDocLen(), uint64(st.DocCount()),
		uint64(len(rsetDocs)), lb, ub, 1, uint64(math.MaxUint32), terms, freqs)); err != nil {
		return
	}

	// Phase 2: wait for MSG_GETMSET.
	// 阶段 2：等待 MSG_GETMSET。
	typ, getBody, err := s.conn.readMessage()
	if err != nil {
		return
	}
	if typ != msgGetMSet {
		s.sendError(newError("NetworkError", "Expected MSG_GETMSET"))
		return
	}
	gr := &wireReader{b: getBody}
	first := uint(gr.uint())
	maxItems := uint(gr.uint())
	gr.uint() // check_at_least: we always compute the exact count（中文：check_at_least：我们总是计算精确计数）
	sorterType := gr.str()
	if sorterType != "" {
		gr.str()
	}
	if _, err := unserialiseStats(gr.rest()); err != nil {
		s.sendError(err)
		return
	}

	enq := &Enquire{db: s.db, query: query, expansionScheme: "prob", expandK: 1.0,
		bm25K1: k1, bm25B: bParam, bm25MinNormlen: minNormlen}
	if sortBy == 1 { // sort by value only（中文：仅按值排序）
		enq.sortByValue = true
		enq.sortSlot = ValueSlot(sortKey)
		enq.sortReverse = !sortValueForward
	}
	if collapseMax != 0 {
		_ = enq.SetCollapseKey(ValueSlot(collapseKey), uint(collapseMax))
	}
	if percentThreshold != 0 || weightThreshold != 0 {
		_ = enq.SetCutoff(percentThreshold, weightThreshold)
	}
	ms, err := enq.GetMSet(first, maxItems)
	if err != nil {
		s.sendError(err)
		return
	}
	defer ms.Close()
	s.send(replyResults, serialiseWireMSet(ms, first, maxItems, percentThreshold, st, terms, freqs, rsetDocs))
}

// serialiseWireMSet encodes an MSet as MSet::Internal::serialise does.
// serialiseWireMSet 按 MSet::Internal::serialise 的方式编码 MSet。
func serialiseWireMSet(ms *MSet, first, maxItems uint, percentThreshold int,
	st storage, terms []string, freqs map[string]wireTermFreq, rsetDocs []uint32) []byte {
	n := ms.Len()
	var maxAttained float64
	for i := 0; i < n; i++ {
		it, _ := ms.Item(i)
		if it.Weight > maxAttained {
			maxAttained = it.Weight
		}
	}
	maxPossible := maxAttained
	percentScale := 0.0
	if maxAttained > 0 {
		percentScale = 1.0 / maxAttained
	}
	if percentThreshold <= 0 {
		percentThreshold = 0
	}
	total := ms.GetMatchesEstimated()
	_ = total
	var b []byte
	b = appendDouble(b, maxPossible)
	b = appendDouble(b, maxAttained)
	b = appendDouble(b, percentScale*100.0)
	b = appendUint(b, uint64(first))
	count := uint64(ms.GetMatchesEstimated())
	unc := uint64(ms.GetUncollapsedMatchesEstimated())
	b = appendUint(b, count) // matches_lower_bound（中文：matches_lower_bound）
	b = appendUint(b, count) // matches_estimated（中文：matches_estimated）
	b = appendUint(b, count) // matches_upper_bound（中文：matches_upper_bound）
	b = appendUint(b, unc)   // uncollapsed_lower_bound（中文：uncollapsed_lower_bound）
	b = appendUint(b, unc)   // uncollapsed_estimated（中文：uncollapsed_estimated）
	b = appendUint(b, unc)   // uncollapsed_upper_bound（中文：uncollapsed_upper_bound）
	b = appendUint(b, uint64(n))
	for i := 0; i < n; i++ {
		it, _ := ms.Item(i)
		b = appendDouble(b, it.Weight)
		b = appendUint(b, uint64(it.DocID))
		b = appendString(b, "") // sort key（中文：排序键）
		b = appendString(b, "") // collapse key（中文：折叠键）
		b = appendUint(b, uint64(it.CollapseCount))
	}
	// The MSet carries the total statistics when an RSet was used (needed for
	// remote ESet); sending them always is harmless and matches Xapian >= 46.
	// 使用 RSet 时 MSet 携带总统计信息（远程 ESet 需要）；
	// 始终发送它们是无害的，并与 Xapian >= 46 一致。
	if len(rsetDocs) > 0 {
		b = append(b, serialiseStats(st.TotalDocLen(), uint64(st.DocCount()),
			uint64(len(rsetDocs)), 0, 0, 1, uint64(math.MaxUint32), terms, freqs)...)
	}
	return b
}
