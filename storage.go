// Copyright (C) 2026 unphp and the go-xapian contributors.
//
// Original implementation of this package's own on-disk format; it is not a
// port of any libxapian backend.
// SPDX-License-Identifier: GPL-3.0-or-later; see LICENSE and NOTICE.
//
// 本包自研磁盘格式的原始实现；它不是任何 libxapian 后端的移植。

package xapian

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/unphp/go-xapian/glass"
)

// Xapian open-mode action codes (mirror of xapian/constants.h).
// Xapian 打开模式的动作码（与 xapian/constants.h 对应）。
const (
	dbCreateOrOpen = 0 // create if missing, else open (writable)（中文：不存在则创建，否则打开（可写））
	dbCreate       = 2 // fail if the database already exists (writable)（中文：数据库已存在则失败（可写））
	dbOpen         = 3 // fail if the database does not exist (read-only)（中文：数据库不存在则失败（只读））
)

const (
	metaMagic     = "GXMETA01"
	termsMagic    = "GXTERM01"
	docIndexMagic = "GXDOCIDX"
	docLensMagic  = "GXDLEN01"
	docTermsMagic = "GXDOCRM1"
	spellingMagic = "GXSPELL1"
	synonymsMagic = "GXSYN1"
	docsPadByte   = 0x00 // ensures every stored doc offset is >= 1 (0 = absent)（中文：确保每个存储的文档偏移都 >= 1（0 表示不存在））

	deltaFrameUpsert byte = 1
	deltaFrameDelete byte = 2
	// Spelling and synonym frames extend the delta log without changing its
	// framing/CRC: the payload after the type byte is described by the spec
	// in encodeDeltaFrames.
	// 拼写和同义词帧扩展了增量日志，但不改变其帧格式/CRC：类型字节之后的负载由 encodeDeltaFrames 中的规范描述。
	deltaFrameAddSpelling    byte = 3
	deltaFrameRemoveSpelling byte = 4
	deltaFrameAddSynonym     byte = 5
	deltaFrameRemoveSynonym  byte = 6
	deltaFrameClearSynonyms  byte = 7

	defaultMaxDeltaFileSize  uint32 = 16 << 20 // start a fresh delta above 16MB（中文：超过 16MB 时新建一个增量文件）
	defaultCompactDeltaCount int    = 32       // compact when >= 32 deltas（中文：增量数 >= 32 时压缩）
	defaultCompactDeltaBytes uint64 = 64 << 20 // compact when delta bytes > 64MB（中文：增量字节数 > 64MB 时压缩）
)

// metaDelta records the name and committed byte length of one delta log.
// metaDelta 记录一个增量日志的名称和已提交的字节长度。
type metaDelta struct {
	Name string `json:"Name"`
	Size uint32 `json:"Size"`
}

// gxMeta is the JSON body of gx.meta.
// gxMeta 是 gx.meta 的 JSON 主体。
type gxMeta struct {
	Generation  int         `json:"generation"`
	NextDocID   uint32      `json:"nextDocID"`
	LiveCount   uint32      `json:"liveCount"`
	TotalDocLen uint64      `json:"totalDocLen"`
	Deltas      []metaDelta `json:"deltas"`
	NextDeltaID uint32      `json:"nextDeltaID"`
	// RetiredGen / RetiredDeltas name the generation directory and delta
	// files superseded by the most recent compaction.  They are kept on
	// disk until the next compaction so that a reader which read gx.meta
	// just before the switch can still open them; the next compaction
	// removes them.  RetiredGen stores generation+1 (0 = nothing retired);
	// both absent in older metadata.
	// RetiredGen / RetiredDeltas 指定最近一次压缩所取代的 generation 目录和增量文件。它们会保留在磁盘上直到下一次压缩，以便在切换前刚读取 gx.meta 的读者仍能打开它们；下一次压缩会删除它们。RetiredGen 存储 generation+1（0 表示没有已退休的文件）；旧元数据中两者都不存在。
	RetiredGen    int         `json:"retiredGen,omitempty"`
	RetiredDeltas []metaDelta `json:"retiredDeltas,omitempty"`
}

// deltaOp is one decoded frame of a delta log.
// deltaOp 是增量日志中一个已解码的帧。
type deltaOp struct {
	typ   byte
	docID uint32
	doc   *docRecord
	terms []termPosting
	// Spelling/synonym payloads (types 3..7).
	// 拼写/同义词负载（类型 3..7）。
	word    string
	freq    uint32
	term    string
	synonym string
}

// synonymOp is one staged synonym mutation.  Kinds are applied in order on
// top of the committed set when computing effective state.
// synonymOp 是一次暂存的同义词变更。在计算生效状态时，各种操作按顺序应用在已提交集合之上。
type synonymOp struct {
	kind    byte
	synonym string
}

const (
	synonymOpAdd byte = iota
	synonymOpRemove
	synonymOpClear
)

// maxSpellingFreq is the saturated spelling frequency.
// maxSpellingFreq 是饱和后的拼写频率。
const maxSpellingFreq = uint32(math.MaxUint32)

// overlay is one layer of uncommitted or committed changes on top of a base gen.
// A nil *docRecord in docs means "deleted".
// overlay 是叠加在基础 generation 之上的一层未提交或已提交的变更。docs 中的 nil *docRecord 表示“已删除”。
type overlay struct {
	docs     map[uint32]*docRecord
	postings map[string]map[uint32]posting
	docTerms map[uint32][]string // terms whose postings map contains this docID（中文：其倒排表映射包含该 docID 的词项）
}

func newOverlay() overlay {
	return overlay{
		docs:     make(map[uint32]*docRecord),
		postings: make(map[string]map[uint32]posting),
		docTerms: make(map[uint32][]string),
	}
}

// diskStorage implements storage using an immutable generation segment plus an
// append-only delta log.  All exported methods are safe for concurrent use.
// diskStorage 使用不可变的 generation 段加上只追加（append-only）的增量日志来实现 storage。所有导出方法都可在并发下安全使用。
type diskStorage struct {
	path     string
	writable bool
	lockFile *os.File // held (LOCK_EX) for the lifetime of a writable handle（中文：可写句柄的整个生命周期内持有（LOCK_EX））

	mu     sync.RWMutex
	closed bool
	meta   gxMeta

	// Base generation files; only postingsFile and docsFile are kept open.
	// 基础 generation 文件；只保持打开 postingsFile 和 docsFile。
	termsFile    *os.File
	postingsFile *os.File
	docsFile     *os.File
	docTermsFile *os.File
	terms        map[string]termInfo
	docIndex     []docLocation // entry i describes docID i+1 (Offset==0 means absent)（中文：第 i 个条目描述 docID i+1（Offset==0 表示不存在））
	docLens      []uint32      // base document lengths indexed by docID-1; nil for old generations（中文：以 docID-1 为下标的基础文档长度；旧 generation 为 nil）
	docTerms     []docLocation // base document term-list locations (absolute offsets)（中文：基础文档词项列表的位置（绝对偏移））
	maxDocID     uint32
	baseDocTerms map[uint32][]string // reverse index of base postings, for exact TermInfo（中文：基础倒排表的反向索引，用于精确的 TermInfo）
	dirtyTerms   map[string]bool     // terms whose effective postings differ from base（中文：其生效倒排表与基础倒排表不同的词项）

	committed  overlay // replayed delta state（中文：重放增量后的状态）
	pending    overlay // staged but not yet committed（中文：已暂存但尚未提交）
	pendingOps []deltaOp

	// Spelling dictionary and synonym tables: committed state (base generation
	// plus replayed deltas) and staged pending deltas.
	// 拼写词典和同义词表：已提交状态（基础 generation 加上重放后的增量）和暂存的待提交增量。
	spelling        map[string]uint32
	synonyms        map[string]map[string]bool
	pendingSpelling map[string]int64
	pendingSynOps   map[string][]synonymOp

	// Current writable delta log handle (nil when read-only or no deltas yet).
	// 当前可写增量日志句柄（只读或尚无增量时为 nil）。
	deltaFile *os.File

	// Postings cache for immutable base segments.  Base postings never change
	// once written, so decoded lists can be reused across queries.  It is only
	// populated when the storage has no overlay (no deltas, nothing pending)
	// because overlays are merged into the result otherwise.
	// 不可变基础段的倒排表缓存。基础倒排表一旦写入就不再改变，因此已解码列表可跨查询复用。仅当存储没有叠加层（没有增量、没有待提交内容）时才会填充该缓存，否则叠加层会被合并进结果。
	postCache   map[string][]posting
	postCacheN  int
	postCacheMu sync.Mutex
	// allTermsCache is the sorted base term list of a clean read-only handle.
	// allTermsCache 是干净的只读句柄的有序基础词项列表。
	allTermsCache []string
	allTermsMu    sync.Mutex
	// baseBytes is the on-disk size of the current base generation.
	// baseBytes 是当前基础 generation 在磁盘上的大小。
	baseBytes uint64
	// metaStamp fingerprints gx.meta as seen by loadExisting, for Reopen.
	// metaStamp 是 loadExisting 所见的 gx.meta 指纹，用于 Reopen。
	metaStamp string

	// Thresholds (unexported so tests can force small values).
	// 阈值（不导出，以便测试强制使用较小的值）。
	maxDeltaFileSize  uint32
	compactDeltaCount int
	compactDeltaBytes uint64
	maxPostCache      int
}

// defaultMaxPostCache bounds the number of decoded postings lists kept in
// memory (each entry is one term's list; typical lists are small).
// defaultMaxPostCache 限制内存中保留的已解码倒排表数量（每个条目是一个词项的列表；典型列表很小）。
const defaultMaxPostCache = 4096

var _ storage = (*diskStorage)(nil)
var _ docLenProvider = (*diskStorage)(nil)
var _ docTermsProvider = (*diskStorage)(nil)
var _ positionLister = (*diskStorage)(nil)
var _ extraStorage = (*diskStorage)(nil)

// openStorage opens (or creates) the pure-Go database at path.
//
// createMode mirrors Xapian's constants:
//
//	0 = DB_CREATE_OR_OPEN (create if missing, else open; writable)
//	2 = DB_CREATE        (fail if database already exists; writable)
//	3 = DB_OPEN          (fail if database does not exist; read-only)
//
// The mode determines writability; writable must be consistent with it.
// openStorage 打开（或创建）path 处的纯 Go 数据库。
//
// createMode 对应 Xapian 的常量：
//
//	0 = DB_CREATE_OR_OPEN（不存在则创建，否则打开；可写）
//	2 = DB_CREATE（数据库已存在则失败；可写）
//	3 = DB_OPEN（数据库不存在则失败；只读）
//
// 模式决定可写性；writable 必须与之保持一致。
func openStorage(path string, writable bool, createMode int) (storage, error) {
	switch createMode {
	case dbCreateOrOpen, dbCreate:
		writable = true
	case dbOpen:
		writable = false
	default:
		return nil, newError("InvalidArgumentError", "unknown database open mode %d", createMode)
	}
	if path == "" {
		return nil, newError("InvalidArgumentError", "database path is empty")
	}
	if glass.IsSingleFile(path) {
		// A single-file glass database (xapian-compact --single-file) is
		// read-only, exactly as in libxapian: its WritableDatabase treats a
		// regular file as a stub database instead.
		// 单文件 glass 数据库（xapian-compact --single-file）是只读的，与 libxapian 完全一致：其 WritableDatabase 会把普通文件当作 stub 数据库处理。
		if writable {
			return nil, newError("DatabaseLockError",
				"database at %q is a single-file libxapian glass database and can only be opened read-only by the pure-Go engine", path)
		}
		return openGlassStorage(path)
	}

	metaPath := filepath.Join(path, "gx.meta")
	glassPath := filepath.Join(path, "iamglass")
	_, metaErr := os.Stat(metaPath)
	metaExists := metaErr == nil
	if !metaExists {
		// A libxapian glass database: open it read-only through the glass
		// engine rather than ever writing this package's own format into it.
		// libxapian glass 数据库：通过 glass 引擎以只读方式打开，绝不把本包自己的格式写入其中。
		if _, err := os.Stat(glassPath); err == nil {
			if writable {
				return nil, newError("DatabaseLockError",
					"database at %q is in libxapian glass format and can only be opened read-only by the pure-Go engine", path)
			}
			return openGlassStorage(path)
		}
	}

	if !writable && !metaExists {
		return nil, newError("DatabaseNotFoundError", "Database at %q not found", path)
	}
	if createMode == dbCreate && metaExists {
		return nil, newError("DatabaseExistsError", "Database at %q already exists", path)
	}

	s := &diskStorage{
		path:              path,
		writable:          writable,
		terms:             make(map[string]termInfo),
		baseDocTerms:      make(map[uint32][]string),
		dirtyTerms:        make(map[string]bool),
		committed:         newOverlay(),
		pending:           newOverlay(),
		spelling:          make(map[string]uint32),
		synonyms:          make(map[string]map[string]bool),
		pendingSpelling:   make(map[string]int64),
		pendingSynOps:     make(map[string][]synonymOp),
		maxDeltaFileSize:  defaultMaxDeltaFileSize,
		compactDeltaCount: defaultCompactDeltaCount,
		compactDeltaBytes: defaultCompactDeltaBytes,
		maxPostCache:      defaultMaxPostCache,
	}
	s.postCache = make(map[string][]posting)

	if !metaExists {
		if err := s.createFresh(); err != nil {
			s.closeHandles()
			s.releaseLock()
			return nil, err
		}
	} else {
		if err := s.loadExisting(); err != nil {
			s.closeHandles()
			s.releaseLock()
			return nil, err
		}
	}
	return s, nil
}

func (s *diskStorage) releaseLock() {
	if s.lockFile != nil {
		flockRelease(s.lockFile)
		s.lockFile = nil
	}
}

// createFresh initialises an empty database directory, gen-0 and gx.meta.
// createFresh 初始化空数据库目录、gen-0 和 gx.meta。
func (s *diskStorage) createFresh() error {
	if err := os.MkdirAll(s.path, 0o755); err != nil {
		return newError("DatabaseError", "cannot create database directory %q: %v", s.path, err)
	}
	lockPath := filepath.Join(s.path, "gx.lock")
	lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return newError("DatabaseError", "cannot open lock file: %v", err)
	}
	if err := flockExclusive(lf); err != nil {
		_ = lf.Close()
		if errors.Is(err, errLockWouldBlock) {
			return newError("DatabaseLockError", "database at %q is locked by another writer", s.path)
		}
		return newError("DatabaseError", "cannot lock database: %v", err)
	}
	s.lockFile = lf

	genDir := filepath.Join(s.path, "gen-0")
	if err := writeGeneration(genDir, nil, nil, 0, nil, nil); err != nil {
		return err
	}
	s.meta = gxMeta{
		Generation:  0,
		NextDocID:   1,
		LiveCount:   0,
		TotalDocLen: 0,
		Deltas:      nil,
		NextDeltaID: 1,
	}
	if err := writeMeta(s.path, &s.meta); err != nil {
		return err
	}
	return s.openBase()
}

// Reopen reloads a read-only handle if gx.meta changed on disk since it was
// opened (Xapian::Database::reopen semantics).  It reports whether anything
// changed.  Writable handles are always current.
// Reopen 在 gx.meta 自打开以来在磁盘上发生变化时重新加载只读句柄（Xapian::Database::reopen 语义）。它报告是否有任何变化。可写句柄始终是最新的。
func (s *diskStorage) Reopen() (bool, error) {
	if s.writable {
		return false, nil
	}
	if stamp, _ := s.readMetaStamp(); stamp == s.metaStamp {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOpen(); err != nil {
		return false, err
	}
	// Re-check under the lock: another goroutine may have reopened already.
	// 在持锁状态下再次检查：可能有另一个 goroutine 已经重新打开过了。
	if stamp, _ := s.readMetaStamp(); stamp == s.metaStamp {
		return false, nil
	}
	s.closeBaseHandles()
	s.baseDocTerms = make(map[uint32][]string)
	s.dirtyTerms = make(map[string]bool)
	if err := s.loadExisting(); err != nil {
		s.closed = true
		return false, err
	}
	return true, nil
}

// readMetaStamp returns a cheap fingerprint of gx.meta (size + mtime).
// readMetaStamp 返回 gx.meta 的廉价指纹（大小 + mtime）。
func (s *diskStorage) readMetaStamp() (string, error) {
	info, err := os.Stat(filepath.Join(s.path, "gx.meta"))
	if err != nil {
		return "", newError("DatabaseError", "cannot stat metadata: %v", err)
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano()), nil
}

// loadExisting reads gx.meta, opens the base generation and replays deltas.
// A read-only handle holds LOCK_SH for the duration of this operation only.
// loadExisting 读取 gx.meta，打开基础 generation 并重放增量。只读句柄仅在该操作期间持有 LOCK_SH。
func (s *diskStorage) loadExisting() error {
	lockPath := filepath.Join(s.path, "gx.lock")
	// A read-only handle only needs read access to the lock file: flock(2)
	// works on a read-only descriptor, so a database directory without write
	// permission can still be searched (as with libxapian).
	// 只读句柄只需对锁文件有读权限：flock(2) 可在只读描述符上工作，因此没有写权限的数据库目录仍然可以搜索（与 libxapian 相同）。
	flag := os.O_RDONLY
	if s.writable {
		flag = os.O_RDWR | os.O_CREATE
	}
	lf, err := os.OpenFile(lockPath, flag, 0o644)
	if err != nil {
		if s.writable || !os.IsNotExist(err) {
			return newError("DatabaseError", "cannot open lock file: %v", err)
		}
		// An old/read-only distribution without gx.lock has no active writer.
		// 没有 gx.lock 的旧版/只读分发没有活动写者。
		lf = nil
	}
	if s.writable {
		if err := flockExclusive(lf); err != nil {
			_ = lf.Close()
			if errors.Is(err, errLockWouldBlock) {
				return newError("DatabaseLockError", "database at %q is locked by another writer", s.path)
			}
			return newError("DatabaseError", "cannot lock database: %v", err)
		}
		s.lockFile = lf
	} else {
		if lf == nil {
			return s.readCommittedSnapshot()
		}
		// Take a shared advisory lock briefly while reading the committed
		// snapshot.  On platforms without shared locks (Windows) or when a
		// writer holds the exclusive lock, continue anyway: gx.meta is published
		// atomically and every generation/delta file it references is immutable,
		// so the snapshot stays consistent without reader-side locking.
		// 在读取已提交快照时短暂获取共享建议锁。在不支持共享锁的平台（Windows）上，或写者持有排他锁时，仍继续执行：gx.meta 是原子发布的，它引用的每个 generation/增量文件都是不可变的，因此即便读者侧不加锁，快照也保持一致。
		held, err := flockSharedTry(lf)
		if err != nil {
			_ = lf.Close()
			return newError("DatabaseError", "cannot lock database for reading: %v", err)
		}
		if held {
			defer func() {
				flockRelease(lf)
			}()
		} else {
			_ = lf.Close()
		}
	}

	return s.readCommittedSnapshot()
}

func (s *diskStorage) readCommittedSnapshot() error {
	// A writer may compact (replacing gx.meta and, one compaction later,
	// deleting superseded files) between our readMeta and the moment the
	// generation files are opened.  When that happens the snapshot just read
	// is stale: re-read gx.meta and start over instead of failing.
	// 在我们读取元数据与打开 generation 文件之间，写者可能执行压缩（替换 gx.meta，并在下一次压缩时删除被取代的文件）。发生这种情况时，刚读取的快照已经过期：重新读取 gx.meta 并重试，而不是失败。
	const attempts = 8
	var err error
	for i := 0; ; i++ {
		err = s.readCommittedSnapshotOnce()
		if err == nil || s.writable || i == attempts-1 {
			break
		}
		s.closeBaseHandles()
		if stamp, serr := s.readMetaStamp(); serr != nil || stamp == s.metaStamp {
			break
		}
		time.Sleep(time.Duration(i+1) * time.Millisecond)
	}
	if err == nil && s.writable {
		s.gcOrphans()
	}
	return err
}

func (s *diskStorage) readCommittedSnapshotOnce() error {
	if err := readMeta(s.path, &s.meta); err != nil {
		return err
	}
	s.metaStamp, _ = s.readMetaStamp()
	if err := s.openBase(); err != nil {
		return err
	}
	if err := s.replayDeltas(); err != nil {
		return err
	}
	return nil
}

// gcOrphans removes files no longer referenced by gx.meta: delta files left
// by a crashed commit, generation directories other than the live and the
// retired one, and abandoned compaction temporaries.  The caller holds the
// exclusive writer lock.
// gcOrphans 删除不再被 gx.meta 引用的文件：崩溃提交遗留的增量文件、除当前和退休之外的其他 generation 目录，以及被放弃的压缩临时文件。调用方持有排他写锁。
func (s *diskStorage) gcOrphans() {
	entries, err := os.ReadDir(s.path)
	if err != nil {
		return
	}
	keep := map[string]bool{}
	for _, d := range s.meta.Deltas {
		keep[d.Name] = true
	}
	for _, d := range s.meta.RetiredDeltas {
		keep[d.Name] = true
	}
	keep[fmt.Sprintf("gen-%d", s.meta.Generation)] = true
	if s.meta.RetiredGen > 0 {
		keep[fmt.Sprintf("gen-%d", s.meta.RetiredGen-1)] = true
	}
	for _, e := range entries {
		name := e.Name()
		switch {
		case strings.HasPrefix(name, ".gx.compact."):
			_ = os.RemoveAll(filepath.Join(s.path, name))
		case isValidDeltaName(name) && !keep[name]:
			_ = os.Remove(filepath.Join(s.path, name))
		case strings.HasPrefix(name, "gen-") && e.IsDir() && !keep[name]:
			_ = os.RemoveAll(filepath.Join(s.path, name))
		}
	}
}

func (s *diskStorage) openBase() error {
	// The base segment is being replaced (first open or compaction): cached
	// decoded lists and the sorted term list no longer describe it.
	// 基础段正在被替换（首次打开或压缩）：已缓存的解码列表和有序词项列表不再描述它。
	s.clearPostCache()
	s.allTermsCache = nil
	genDir := filepath.Join(s.path, fmt.Sprintf("gen-%d", s.meta.Generation))
	s.baseBytes = 0
	for _, name := range []string{"terms", "postings", "docs", "docindex", "doclens", "docterms", "spelling", "synonyms"} {
		if info, err := os.Stat(filepath.Join(genDir, name)); err == nil {
			s.baseBytes += uint64(info.Size())
		}
	}
	termsPath := filepath.Join(genDir, "terms")
	postingsPath := filepath.Join(genDir, "postings")
	docsPath := filepath.Join(genDir, "docs")
	docIndexPath := filepath.Join(genDir, "docindex")

	tf, err := os.Open(termsPath)
	if err != nil {
		return newError("DatabaseError", "cannot open %s: %v", termsPath, err)
	}
	pf, err := os.Open(postingsPath)
	if err != nil {
		_ = tf.Close()
		return newError("DatabaseError", "cannot open %s: %v", postingsPath, err)
	}
	df, err := os.Open(docsPath)
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		return newError("DatabaseError", "cannot open %s: %v", docsPath, err)
	}
	idxData, err := os.ReadFile(docIndexPath)
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return newError("DatabaseError", "cannot open %s: %v", docIndexPath, err)
	}
	termsData, err := os.ReadFile(termsPath)
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return newError("DatabaseError", "cannot read %s: %v", termsPath, err)
	}

	terms, err := decodeTermDict(termsData)
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return err
	}
	docIndex, maxDocID, err := decodeDocIndex(idxData)
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return err
	}
	spellings, err := loadSpellingFile(filepath.Join(genDir, "spelling"))
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return err
	}
	synonyms, err := loadSynonymsFile(filepath.Join(genDir, "synonyms"))
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return err
	}
	var docLens []uint32
	docLensData, dlErr := os.ReadFile(filepath.Join(genDir, "doclens"))
	if dlErr == nil {
		docLens, err = decodeDocLens(docLensData)
		if err != nil {
			_ = tf.Close()
			_ = pf.Close()
			_ = df.Close()
			return err
		}
	} else if !os.IsNotExist(dlErr) {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return newError("DatabaseError", "cannot read doclens: %v", dlErr)
	}
	dtf, dtIndex, err := openDocTermsFile(filepath.Join(genDir, "docterms"))
	if err != nil {
		_ = tf.Close()
		_ = pf.Close()
		_ = df.Close()
		return err
	}

	s.termsFile = tf
	s.postingsFile = pf
	s.docsFile = df
	s.docTermsFile = dtf
	s.terms = terms
	s.docIndex = docIndex
	s.docLens = docLens
	s.docTerms = dtIndex
	s.maxDocID = maxDocID
	s.spelling = spellings
	s.synonyms = synonyms

	// Reverse index from docID to base terms, so TermInfo can compute exact
	// postings counts even when documents carrying a term are deleted.
	// 从 docID 到基础词项的反向索引，使 TermInfo 即使在携带某词项的文档已被删除时也能计算出精确的倒排表计数。
	s.baseDocTerms = make(map[uint32][]string)
	// Read-only handles with no committed deltas never modify or replay a base
	// document, so they do not need this reverse index.  Skipping it avoids an
	// O(index) scan (and the associated memory) on the search path.
	// 没有已提交增量的只读句柄从不修改或重放基础文档，因此不需要这个反向索引。跳过它可以避免在搜索路径上做 O(index) 扫描（以及相应的内存开销）。
	if s.writable || len(s.meta.Deltas) > 0 {
		for term, ti := range terms {
			pl, err := readPostingsListAt(pf, ti.Offset, ti.Length)
			if err != nil {
				return err
			}
			for _, p := range pl {
				s.baseDocTerms[p.DocID] = append(s.baseDocTerms[p.DocID], term)
			}
		}
	}
	return nil
}

// replayDeltas applies all committed delta frames in order.
// replayDeltas 按顺序应用所有已提交的增量帧。
func (s *diskStorage) replayDeltas() error {
	s.committed = newOverlay()
	for i, d := range s.meta.Deltas {
		if !isValidDeltaName(d.Name) {
			return newError("SerialisationError", "invalid delta name %q", d.Name)
		}
		dp := filepath.Join(s.path, d.Name)
		data, err := os.ReadFile(dp)
		if err != nil {
			return newError("DatabaseError", "cannot read delta %q: %v", d.Name, err)
		}
		if uint32(len(data)) < d.Size {
			return newError("SerialisationError", "delta %q is truncated: have %d bytes, want %d", d.Name, len(data), d.Size)
		}
		ops, err := decodeDeltaFrames(data[:d.Size])
		if err != nil {
			return newError("SerialisationError", "delta %q (entry %d): %v", d.Name, i, err)
		}
		for _, op := range ops {
			s.applyOp(&s.committed, op)
		}
	}
	if s.writable && len(s.meta.Deltas) > 0 {
		last := s.meta.Deltas[len(s.meta.Deltas)-1].Name
		f, err := os.OpenFile(filepath.Join(s.path, last), os.O_RDWR, 0o644)
		if err != nil {
			return newError("DatabaseError", "cannot open delta %q for appending: %v", last, err)
		}
		s.deltaFile = f
	}
	return nil
}

func isValidDeltaName(name string) bool {
	if len(name) < len("delta-")+4 || len(name) > 64 {
		return false
	}
	if !bytes.HasPrefix([]byte(name), []byte("delta-")) || !bytes.HasSuffix([]byte(name), []byte(".gx")) {
		return false
	}
	for _, c := range name[len("delta-") : len(name)-len(".gx")] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// applyOp updates an overlay layer with one decoded delta operation.
// applyOp 用一个已解码的增量操作更新叠加层。
func (s *diskStorage) applyOp(l *overlay, op deltaOp) {
	switch op.typ {
	case deltaFrameUpsert:
		s.applyUpsert(l, op.doc, op.terms)
	case deltaFrameDelete:
		s.applyDelete(l, op.docID)
	case deltaFrameAddSpelling:
		s.applySpellingAddCommitted(op.word, op.freq)
	case deltaFrameRemoveSpelling:
		s.applySpellingRemoveCommitted(op.word, op.freq)
	case deltaFrameAddSynonym:
		s.applySynonymAddCommitted(op.term, op.synonym)
	case deltaFrameRemoveSynonym:
		s.applySynonymRemoveCommitted(op.term, op.synonym)
	case deltaFrameClearSynonyms:
		delete(s.synonyms, op.term)
	}
}

// The committed spelling/synonym mutators are shared by delta replay and the
// non-compacting Commit path.  applyOp is only ever called for committed
// state, so each op is applied exactly once.
// 已提交的拼写/同义词修改器由增量重放和非压缩的 Commit 路径共用。applyOp 只对已提交状态调用，因此每个操作只应用一次。
func (s *diskStorage) applySpellingAddCommitted(word string, freq uint32) {
	if word == "" || freq == 0 {
		return
	}
	cur := uint64(s.spelling[word]) + uint64(freq)
	if cur > uint64(maxSpellingFreq) {
		cur = uint64(maxSpellingFreq)
	}
	s.spelling[word] = uint32(cur)
}

func (s *diskStorage) applySpellingRemoveCommitted(word string, freq uint32) {
	if word == "" || freq == 0 {
		return
	}
	cur := s.spelling[word]
	if freq >= cur {
		delete(s.spelling, word)
		return
	}
	s.spelling[word] = cur - freq
}

func (s *diskStorage) applySynonymAddCommitted(term, synonym string) {
	if term == "" || synonym == "" {
		return
	}
	m := s.synonyms[term]
	if m == nil {
		m = make(map[string]bool)
		s.synonyms[term] = m
	}
	m[synonym] = true
}

func (s *diskStorage) applySynonymRemoveCommitted(term, synonym string) {
	if term == "" || synonym == "" {
		return
	}
	m := s.synonyms[term]
	if m == nil {
		return
	}
	delete(m, synonym)
	if len(m) == 0 {
		delete(s.synonyms, term)
	}
}

func (s *diskStorage) markDirty(docID uint32, terms []termPosting, l *overlay) {
	for _, t := range s.baseDocTerms[docID] {
		s.dirtyTerms[t] = true
	}
	for _, t := range l.docTerms[docID] {
		s.dirtyTerms[t] = true
	}
	for _, tp := range terms {
		s.dirtyTerms[tp.Term] = true
	}
}

func (s *diskStorage) removeOverlayPostings(l *overlay, docID uint32) {
	for _, t := range l.docTerms[docID] {
		m := l.postings[t]
		delete(m, docID)
		if len(m) == 0 {
			delete(l.postings, t)
		}
	}
	delete(l.docTerms, docID)
}

func (s *diskStorage) applyUpsert(l *overlay, doc *docRecord, terms []termPosting) {
	s.markDirty(doc.DocID, terms, l)
	s.removeOverlayPostings(l, doc.DocID)
	l.docs[doc.DocID] = cloneDoc(doc)
	if len(terms) > 0 {
		seen := make(map[string]bool, len(terms))
		l.docTerms[doc.DocID] = make([]string, 0, len(terms))
		for _, tp := range terms {
			m := l.postings[tp.Term]
			if m == nil {
				m = make(map[uint32]posting)
				l.postings[tp.Term] = m
			}
			m[doc.DocID] = posting{DocID: doc.DocID, Wdf: tp.Wdf, Pos: append([]uint32(nil), tp.Pos...)}
			if !seen[tp.Term] {
				seen[tp.Term] = true
				l.docTerms[doc.DocID] = append(l.docTerms[doc.DocID], tp.Term)
			}
		}
	}
}

func (s *diskStorage) applyDelete(l *overlay, docID uint32) {
	s.markDirty(docID, nil, l)
	s.removeOverlayPostings(l, docID)
	l.docs[docID] = nil
}

// ---------- read API ----------
// ---------- 读 API ----------

func (s *diskStorage) checkOpen() error {
	if s.closed {
		return ErrClosed
	}
	return nil
}

func (s *diskStorage) DocCount() uint32 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.meta.LiveCount
}

func (s *diskStorage) NextDocID() uint32 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.meta.NextDocID
}

func (s *diskStorage) TotalDocLen() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.meta.TotalDocLen
}

func (s *diskStorage) AvgDocLen() float64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.meta.LiveCount == 0 {
		return 0
	}
	return float64(s.meta.TotalDocLen) / float64(s.meta.LiveCount)
}

func (s *diskStorage) isModifiedDoc(docID uint32) bool {
	if _, ok := s.pending.docs[docID]; ok {
		return true
	}
	_, ok := s.committed.docs[docID]
	return ok
}

func (s *diskStorage) docStateLocked(docID uint32) (*docRecord, bool, error) {
	if docID == 0 {
		return nil, false, nil
	}
	if doc, ok := s.pending.docs[docID]; ok {
		return cloneDoc(doc), doc != nil, nil
	}
	if doc, ok := s.committed.docs[docID]; ok {
		return cloneDoc(doc), doc != nil, nil
	}
	if docID <= s.maxDocID {
		loc := s.docIndex[docID-1]
		if loc.Offset != 0 {
			rec, err := readDocAt(s.docsFile, loc.Offset, loc.Length, docID)
			if err != nil {
				return nil, false, err
			}
			return rec, true, nil
		}
	}
	return nil, false, nil
}

func (s *diskStorage) GetDoc(docID uint32) (*docRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	doc, _, err := s.docStateLocked(docID)
	return doc, err
}

// DocLen returns a document's length without reading its full record.  Base
// generations store a compact length table (doclens) alongside the term and
// document indices; an old generation without that file falls back to GetDoc.
// DocLenTable returns every live document's length indexed by docID-1.
// DocLen 返回文档长度而无需读取完整记录。基础 generation 在词项索引和文档索引之外还存储一个紧凑的长度表（doclens）；没有该文件的旧 generation 会回退到 GetDoc。DocLenTable 返回每个存活文档的长度，以 docID-1 为下标。
func (s *diskStorage) DocLenTable() []uint32 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil
	}
	t := make([]uint32, s.meta.NextDocID+1)
	for id := uint32(1); id < s.meta.NextDocID; id++ {
		if rec, ok := s.pending.docs[id]; ok {
			if rec != nil {
				t[id] = rec.DocLen
			}
			continue
		}
		if rec, ok := s.committed.docs[id]; ok {
			if rec != nil {
				t[id] = rec.DocLen
			}
			continue
		}
		if s.docLens != nil && int(id) <= len(s.docLens) {
			t[id] = s.docLens[id-1]
		}
	}
	return t
}

func (s *diskStorage) DocLen(docID uint32) uint32 {
	if docID == 0 {
		return 0
	}
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return 0
	}
	if rec, ok := s.pending.docs[docID]; ok {
		s.mu.RUnlock()
		if rec == nil {
			return 0
		}
		return rec.DocLen
	}
	if rec, ok := s.committed.docs[docID]; ok {
		s.mu.RUnlock()
		if rec == nil {
			return 0
		}
		return rec.DocLen
	}
	if !s.writable && s.docLens != nil {
		var l uint32
		if int(docID) <= len(s.docLens) {
			l = s.docLens[docID-1]
		}
		s.mu.RUnlock()
		return l
	}
	s.mu.RUnlock()
	rec, err := s.GetDoc(docID)
	if err != nil || rec == nil {
		return 0
	}
	return rec.DocLen
}

// Positions returns a document's positions for term (positionLister).
// Positions 返回文档中 term 的各个位置（positionLister）。
func (s *diskStorage) Positions(docID uint32, term string) ([]uint32, error) {
	posts, err := s.Postings(term)
	if err != nil {
		return nil, err
	}
	return postingPositions(posts, docID), nil
}

// overlayTerms builds a document's term list from an overlay layer.  The
// overlay stores the term names separately from the postings maps.
// overlayTerms 从叠加层构建文档的词项列表。叠加层把词项名称与倒排表映射分开存储。
func overlayTerms(l *overlay, docID uint32) []termPosting {
	names := l.docTerms[docID]
	if len(names) == 0 {
		return nil
	}
	out := make([]termPosting, 0, len(names))
	for _, name := range names {
		var wdf uint32
		if m := l.postings[name]; m != nil {
			if p, ok := m[docID]; ok {
				wdf = p.Wdf
			}
		}
		out = append(out, termPosting{Term: name, Wdf: wdf})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Term < out[j].Term })
	return out
}

// DocTerms returns a document's term list (with wdf) from the base generation
// or an overlay.  It powers ESet candidate collection without scanning the
// whole term dictionary.
// DocTerms 从基础 generation 或叠加层返回文档的词项列表（含 wdf）。它支撑 ESet 候选收集，无需扫描整个词项词典。
func (s *diskStorage) DocTerms(docID uint32) ([]termPosting, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	if rec, ok := s.pending.docs[docID]; ok {
		if rec == nil {
			return nil, nil
		}
		return overlayTerms(&s.pending, docID), nil
	}
	if rec, ok := s.committed.docs[docID]; ok {
		if rec == nil {
			return nil, nil
		}
		return overlayTerms(&s.committed, docID), nil
	}
	if s.docTermsFile == nil {
		return nil, errDocTermsUnavailable
	}
	if docID == 0 || int(docID) > len(s.docTerms) {
		return nil, nil
	}
	loc := s.docTerms[docID-1]
	if loc.Offset == 0 {
		return nil, nil
	}
	return readDocTermsAt(s.docTermsFile, loc)
}

func readDocTermsAt(f *os.File, loc docLocation) ([]termPosting, error) {
	if loc.Offset == 0 || loc.Length == 0 {
		return nil, nil
	}
	buf := make([]byte, loc.Length)
	if _, err := f.ReadAt(buf, int64(loc.Offset)); err != nil {
		return nil, newError("DatabaseError", "cannot read docterms at %d: %v", loc.Offset, err)
	}
	r := &bufReader{b: buf}
	count, err := r.u32()
	if err != nil {
		return nil, err
	}
	if uint64(count) > uint64(r.remaining()/8) {
		return nil, newError("SerialisationError", "invalid docterms entry count")
	}
	out := make([]termPosting, 0, count)
	for i := uint32(0); i < count; i++ {
		term, err := r.str()
		if err != nil {
			return nil, err
		}
		wdf, err := r.u32()
		if err != nil {
			return nil, err
		}
		out = append(out, termPosting{Term: term, Wdf: wdf})
	}
	return out, nil
}

// cachedPostings returns a decoded postings list from the cache.
// cachedPostings 从缓存返回已解码的倒排表。
func (s *diskStorage) cachedPostings(key string) ([]posting, bool) {
	s.postCacheMu.Lock()
	pl, ok := s.postCache[key]
	s.postCacheMu.Unlock()
	return pl, ok
}

// storePostings adds a decoded list to the cache under key, evicting arbitrary
// entries once full (an acceptable approximation of LRU here: the working set
// of hot terms is small and gets re-cached after one read).
// storePostings 把已解码列表以 key 加入缓存，满时淘汰任意条目（在这里可以接受地近似 LRU：热词项的工作集很小，读一次后就会重新缓存）。
func (s *diskStorage) storePostings(key string, pl []posting) {
	if s.maxPostCache <= 0 {
		return
	}
	s.postCacheMu.Lock()
	defer s.postCacheMu.Unlock()
	if _, exists := s.postCache[key]; exists {
		return
	}
	if s.postCacheN >= s.maxPostCache {
		for k := range s.postCache {
			delete(s.postCache, k)
			s.postCacheN--
			if s.postCacheN < s.maxPostCache {
				break
			}
		}
	}
	s.postCache[key] = pl
	s.postCacheN++
}

// basePostings returns the immutable base-segment postings for term, caching
// the decoded list.  The caller holds s.mu (read or write).
// basePostings 返回 term 的不可变基础段倒排表，并缓存已解码列表。调用方持有 s.mu（读锁或写锁）。
func (s *diskStorage) basePostings(term string) ([]posting, error) {
	ti, inBase := s.terms[term]
	if !inBase {
		return nil, nil
	}
	if pl, ok := s.cachedPostings("b:" + term); ok {
		return pl, nil
	}
	if ti.Length == 0 {
		pl := []posting{}
		s.storePostings("b:"+term, pl)
		return pl, nil
	}
	pl, err := readPostingsListAt(s.postingsFile, ti.Offset, ti.Length)
	if err != nil {
		return nil, err
	}
	s.storePostings("b:"+term, pl)
	return pl, nil
}

// clearPostCache drops every cached list (after a compaction changed the base).
// clearPostCache 丢弃所有已缓存列表（在压缩改变基础段之后）。
func (s *diskStorage) clearPostCache() {
	s.postCacheMu.Lock()
	s.postCache = make(map[string][]posting)
	s.postCacheN = 0
	s.postCacheMu.Unlock()
}

func (s *diskStorage) postingsLocked(term string) ([]posting, error) {
	// A read-only handle never mutates, so its effective (base + overlay)
	// lists are stable and can be cached as a whole.
	// 只读句柄从不修改，因此其生效（基础 + 叠加）列表是稳定的，可以整体缓存。
	if !s.writable {
		if pl, ok := s.cachedPostings("e:" + term); ok {
			return pl, nil
		}
	}
	base, err := s.basePostings(term)
	if err != nil {
		return nil, err
	}
	var result []posting
	for _, p := range base {
		if s.isModifiedDoc(p.DocID) {
			continue
		}
		result = append(result, p)
	}
	if len(s.committed.postings[term]) == 0 && len(s.pending.postings[term]) == 0 {
		if result == nil {
			result = []posting{}
		}
		if !s.writable {
			s.storePostings("e:"+term, result)
		}
		return result, nil
	}
	merged := make(map[uint32]posting)
	for id, p := range s.committed.postings[term] {
		if _, replaced := s.pending.docs[id]; replaced {
			continue
		}
		merged[id] = p
	}
	for id, p := range s.pending.postings[term] {
		merged[id] = p
	}
	for _, p := range merged {
		result = append(result, p)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].DocID < result[j].DocID })
	if !s.writable {
		s.storePostings("e:"+term, result)
	}
	return result, nil
}

// filePostingsIter decodes a base-segment postings list one posting at a
// time from a single ReadAt of its byte range (no per-posting I/O).  It is
// only used for handles without any delta, so the base region is the whole
// list.
// filePostingsIter 从其字节范围的一次 ReadAt 中逐个解码基础段倒排表项（没有逐条目的 I/O）。它只用于没有任何增量的句柄，因此基础区域就是整个列表。
type filePostingsIter struct {
	s       *diskStorage
	f       *os.File
	buf     []byte
	pos     int
	count   uint32
	i       uint32
	prev    uint32
	withPos bool
	refs    *int
}

func (it *filePostingsIter) read() (posting, bool, error) {
	if it.i >= it.count || it.pos+12 > len(it.buf) {
		return posting{}, false, nil
	}
	delta := binary.LittleEndian.Uint32(it.buf[it.pos:])
	wdf := binary.LittleEndian.Uint32(it.buf[it.pos+4:])
	npos := binary.LittleEndian.Uint32(it.buf[it.pos+8:])
	it.pos += 12
	it.i++
	p := posting{DocID: it.prev + delta, Wdf: wdf}
	it.prev = p.DocID
	if npos > 0 {
		if it.pos+4*int(npos) > len(it.buf) {
			return posting{}, false, newError("SerialisationError", "postings stream: truncated positions")
		}
		if it.withPos {
			p.Pos = make([]uint32, npos)
			for j := range p.Pos {
				p.Pos[j] = binary.LittleEndian.Uint32(it.buf[it.pos+4*j:])
			}
		}
		it.pos += 4 * int(npos)
	}
	return p, true, nil
}

func (it *filePostingsIter) Next() (posting, bool, error) { return it.read() }

func (it *filePostingsIter) SkipTo(did uint32) (posting, bool, error) {
	// The list is sorted; a galloping search over the decoded prefix is
	// not worth it for the sizes involved, so scan.
	// 列表是有序的；对于涉及的规模，在已解码前缀上做跳跃搜索并不划算，因此直接扫描。
	for {
		p, ok, err := it.read()
		if err != nil || !ok || p.DocID >= did {
			return p, ok, err
		}
	}
}

func (it *filePostingsIter) Len() int { return int(it.count) }

func (it *filePostingsIter) Close() {
	if it.refs == nil {
		return
	}
	*it.refs--
	if *it.refs == 0 {
		_ = it.f.Close()
		it.s.mu.RUnlock()
	}
	it.refs = nil
}

type emptyPostingIter struct{}

func (emptyPostingIter) Next() (posting, bool, error)         { return posting{}, false, nil }
func (emptyPostingIter) SkipTo(uint32) (posting, bool, error) { return posting{}, false, nil }
func (emptyPostingIter) Len() int                             { return 0 }
func (emptyPostingIter) Close()                               {}

// PostingsIterators implements postingsIteratorProvider for handles without
// deltas; the read lock is held until the last iterator is Closed.
// PostingsIterators 为没有增量的句柄实现 postingsIteratorProvider；读锁会一直持有到最后一个迭代器被 Closed。
func (s *diskStorage) PostingsIterators(terms []string, withPos bool) ([]postingIter, error) {
	s.mu.RLock()
	if s.closed || s.writable || len(s.dirtyTerms) > 0 {
		s.mu.RUnlock()
		return nil, nil
	}
	refs := new(int)
	var f *os.File
	out := make([]postingIter, len(terms))
	fail := func(err error) ([]postingIter, error) {
		for _, x := range out {
			if x != nil {
				x.Close()
			}
		}
		if f != nil {
			f.Close()
		}
		s.mu.RUnlock()
		return nil, err
	}
	for i, term := range terms {
		ti, ok := s.terms[term]
		if !ok {
			out[i] = emptyPostingIter{}
			continue
		}
		if f == nil {
			var err error
			f, err = os.Open(filepath.Join(s.path, fmt.Sprintf("gen-%d", s.meta.Generation), "postings"))
			if err != nil {
				return fail(newError("DatabaseError", "cannot open postings: %v", err))
			}
		}
		buf := make([]byte, ti.Length)
		if _, err := f.ReadAt(buf, int64(ti.Offset)); err != nil {
			return fail(newError("DatabaseError", "postings stream: %v", err))
		}
		if len(buf) < 4 {
			return fail(newError("SerialisationError", "postings stream: truncated"))
		}
		it := &filePostingsIter{s: s, f: f, buf: buf, pos: 4, withPos: withPos, refs: refs}
		it.count = binary.LittleEndian.Uint32(buf[:])
		if uint64(it.count)*12 > uint64(len(buf)-4) {
			return fail(newError("SerialisationError", "invalid postings count"))
		}
		*refs++
		out[i] = it
	}
	return out, nil
}

func (s *diskStorage) Postings(term string) ([]posting, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	// A read-only handle's effective lists never change (Reopen replaces
	// them wholesale under the write lock), so a cache hit needs no I/O.
	// 只读句柄的生效列表永不改变（Reopen 会在写锁下整体替换它们），因此缓存命中无需 I/O。
	if !s.writable {
		if pl, ok := s.cachedPostings("e:" + term); ok {
			return pl, nil
		}
	}
	return s.postingsLocked(term)
}

func (s *diskStorage) TermInfo(term string) (termInfo, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return termInfo{}, false
	}
	ti, inBase := s.terms[term]
	if !s.dirtyTerms[term] {
		return ti, inBase
	}
	pl, err := s.postingsLocked(term)
	if err != nil || len(pl) == 0 {
		return termInfo{}, false
	}
	var totalWdf uint64
	for _, p := range pl {
		totalWdf += uint64(p.Wdf)
	}
	return termInfo{
		Offset:   ti.Offset,
		Length:   ti.Length,
		DocFreq:  uint32(len(pl)),
		TotalWdf: totalWdf,
	}, true
}

func (s *diskStorage) AllTerms() []string {
	// A read-only, overlay-free handle has an immutable term dictionary; its
	// sorted term list is computed once and shared.  Callers never mutate it.
	// 只读且无叠加层的句柄拥有不可变的词项词典；其有序词项列表只计算一次并共享。调用方从不修改它。
	if !s.writable && len(s.committed.postings) == 0 && len(s.pending.postings) == 0 &&
		len(s.dirtyTerms) == 0 {
		s.mu.RLock()
		cached, closed := s.allTermsCache, s.closed
		s.mu.RUnlock()
		if closed {
			return nil
		}
		if cached != nil {
			return cached
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil
	}
	all := make(map[string]bool, len(s.terms)+len(s.committed.postings)+len(s.pending.postings))
	for t := range s.terms {
		all[t] = true
	}
	for t := range s.committed.postings {
		all[t] = true
	}
	for t := range s.pending.postings {
		all[t] = true
	}
	terms := make([]string, 0, len(all))
	for t := range all {
		if !s.dirtyTerms[t] {
			terms = append(terms, t)
			continue
		}
		pl, err := s.postingsLocked(t)
		if err == nil && len(pl) > 0 {
			terms = append(terms, t)
		}
	}
	sort.Strings(terms)
	if !s.writable && len(s.committed.postings) == 0 && len(s.pending.postings) == 0 &&
		len(s.dirtyTerms) == 0 {
		// Published for the RLock fast path above; guard the write itself
		// so two first callers do not race on the slice header.
		// 发布给上面的 RLock 快速路径；保护写入本身，避免两个首次调用者在 slice 头上产生竞争。
		s.allTermsMu.Lock()
		s.allTermsCache = terms
		s.allTermsMu.Unlock()
	}
	return terms
}

// ---------- write API ----------
// ---------- 写 API ----------

func (s *diskStorage) checkWritable() error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	if !s.writable {
		return ErrReadOnly
	}
	return nil
}

func (s *diskStorage) Add(doc *docRecord, terms []termPosting) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return 0, err
	}
	if doc == nil {
		return 0, newError("InvalidArgumentError", "nil document")
	}
	return s.addLocked(doc, terms)
}

func (s *diskStorage) Replace(docID uint32, doc *docRecord, terms []termPosting) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	if doc == nil {
		return newError("InvalidArgumentError", "nil document")
	}
	if docID == 0 {
		_, err := s.addLocked(doc, terms)
		return err
	}
	return s.replaceLocked(docID, doc, terms)
}

func (s *diskStorage) addLocked(doc *docRecord, terms []termPosting) (uint32, error) {
	if s.meta.NextDocID == math.MaxUint32 {
		return 0, newError("DatabaseError", "run out of document ids (the maximum docid %d has been reached)", uint32(math.MaxUint32-1))
	}
	docID := s.meta.NextDocID
	rec := cloneDoc(doc)
	rec.DocID = docID
	op := deltaOp{typ: deltaFrameUpsert, doc: rec, terms: cloneTermPostings(terms)}
	s.applyUpsert(&s.pending, rec, op.terms)
	s.pendingOps = append(s.pendingOps, op)
	s.meta.NextDocID++
	s.meta.LiveCount++
	s.meta.TotalDocLen += uint64(rec.DocLen)
	return docID, nil
}

func (s *diskStorage) replaceLocked(docID uint32, doc *docRecord, terms []termPosting) error {
	if docID >= math.MaxUint32 {
		// NextDocID is docID+1; the highest docid must stay representable.
		// NextDocID 是 docID+1；最高的 docid 必须保持可表示。
		return newError("DatabaseError", "document id %d is out of range (maximum %d)", docID, uint32(math.MaxUint32-1))
	}
	old, existed, err := s.docStateLocked(docID)
	if err != nil {
		return err
	}
	rec := cloneDoc(doc)
	rec.DocID = docID
	op := deltaOp{typ: deltaFrameUpsert, doc: rec, terms: cloneTermPostings(terms)}
	s.applyUpsert(&s.pending, rec, op.terms)
	s.pendingOps = append(s.pendingOps, op)
	if existed {
		s.meta.TotalDocLen -= uint64(old.DocLen)
	} else {
		s.meta.LiveCount++
	}
	s.meta.TotalDocLen += uint64(rec.DocLen)
	if docID >= s.meta.NextDocID {
		s.meta.NextDocID = docID + 1
	}
	return nil
}

func (s *diskStorage) Delete(docID uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	return s.deleteLocked(docID)
}

func (s *diskStorage) deleteLocked(docID uint32) error {
	if docID == 0 {
		return nil
	}
	old, existed, err := s.docStateLocked(docID)
	if err != nil {
		return err
	}
	if !existed {
		return nil // Xapian: deleting an absent document is a no-op（中文：Xapian：删除不存在的文档是无操作）
	}
	s.applyDelete(&s.pending, docID)
	s.pendingOps = append(s.pendingOps, deltaOp{typ: deltaFrameDelete, docID: docID})
	s.meta.LiveCount--
	s.meta.TotalDocLen -= uint64(old.DocLen)
	return nil
}

// ---------- spelling and synonym extras ----------
// ---------- 拼写和同义词附加功能 ----------

// spellingFreqLocked returns the effective frequency of word: committed state
// plus the net pending delta, clamped to >= 0 and saturated at uint32 max.
// spellingFreqLocked 返回 word 的生效频率：已提交状态加上净待提交增量，下限截断为 >= 0，并在 uint32 最大值处饱和。
func (s *diskStorage) spellingFreqLocked(word string) uint32 {
	cur := int64(s.spelling[word]) + s.pendingSpelling[word]
	if cur <= 0 {
		return 0
	}
	if cur > int64(maxSpellingFreq) {
		return maxSpellingFreq
	}
	return uint32(cur)
}

// effectiveSpellingsLocked merges committed and pending spelling counts and
// returns the non-zero entries sorted by word.
// effectiveSpellingsLocked 合并已提交和待提交的拼写计数，返回按词排序的非零条目。
func (s *diskStorage) effectiveSpellingsLocked() []spellingEntry {
	merged := make(map[string]uint32, len(s.spelling)+len(s.pendingSpelling))
	for word, freq := range s.spelling {
		if freq > 0 {
			merged[word] = freq
		}
	}
	for word := range s.pendingSpelling {
		merged[word] = s.spellingFreqLocked(word)
	}
	entries := make([]spellingEntry, 0, len(merged))
	for word, freq := range merged {
		if freq > 0 {
			entries = append(entries, spellingEntry{Word: word, Freq: freq})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Word < entries[j].Word })
	return entries
}

// effectiveSynonymsLocked returns the effective synonym set for term.
// effectiveSynonymsLocked 返回 term 的生效同义词集合。
func (s *diskStorage) effectiveSynonymsLocked(term string) map[string]bool {
	set := make(map[string]bool)
	for syn := range s.synonyms[term] {
		set[syn] = true
	}
	for _, op := range s.pendingSynOps[term] {
		switch op.kind {
		case synonymOpAdd:
			set[op.synonym] = true
		case synonymOpRemove:
			delete(set, op.synonym)
		case synonymOpClear:
			set = make(map[string]bool)
		}
	}
	return set
}

// effectiveSynonymMapLocked returns every term with a non-empty effective
// synonym set, copying each set.
// effectiveSynonymMapLocked 返回每个具有非空生效同义词集合的词项，并复制每个集合。
func (s *diskStorage) effectiveSynonymMapLocked() map[string]map[string]bool {
	terms := make(map[string]bool, len(s.synonyms)+len(s.pendingSynOps))
	for term := range s.synonyms {
		terms[term] = true
	}
	for term := range s.pendingSynOps {
		terms[term] = true
	}
	out := make(map[string]map[string]bool, len(terms))
	for term := range terms {
		if set := s.effectiveSynonymsLocked(term); len(set) > 0 {
			out[term] = set
		}
	}
	return out
}

func (s *diskStorage) appendSpellingAddLocked(word string, freqinc uint32) {
	if word == "" || freqinc == 0 {
		return
	}
	s.pendingOps = append(s.pendingOps, deltaOp{typ: deltaFrameAddSpelling, word: word, freq: freqinc})
	s.pendingSpelling[word] += int64(freqinc)
}

func (s *diskStorage) AddSpelling(word string, freqinc uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	s.appendSpellingAddLocked(word, freqinc)
	return nil
}

func (s *diskStorage) RemoveSpelling(word string, freqdec uint32) (uint32, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return 0, err
	}
	current := s.spellingFreqLocked(word)
	var unused, applied uint32
	if freqdec > current {
		unused = freqdec - current
		applied = current
	} else {
		applied = freqdec
	}
	if applied > 0 {
		s.pendingOps = append(s.pendingOps, deltaOp{typ: deltaFrameRemoveSpelling, word: word, freq: applied})
		s.pendingSpelling[word] -= int64(applied)
	}
	return unused, nil
}

func (s *diskStorage) SpellingFreq(word string) uint32 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return 0
	}
	return s.spellingFreqLocked(word)
}

func (s *diskStorage) Spellings() []spellingEntry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil
	}
	return s.effectiveSpellingsLocked()
}

func (s *diskStorage) AddSynonym(term, synonym string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	if term == "" || synonym == "" {
		return nil
	}
	s.pendingOps = append(s.pendingOps, deltaOp{typ: deltaFrameAddSynonym, term: term, synonym: synonym})
	s.pendingSynOps[term] = append(s.pendingSynOps[term], synonymOp{kind: synonymOpAdd, synonym: synonym})
	return nil
}

func (s *diskStorage) RemoveSynonym(term, synonym string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	if term == "" || synonym == "" {
		return nil
	}
	s.pendingOps = append(s.pendingOps, deltaOp{typ: deltaFrameRemoveSynonym, term: term, synonym: synonym})
	s.pendingSynOps[term] = append(s.pendingSynOps[term], synonymOp{kind: synonymOpRemove, synonym: synonym})
	return nil
}

func (s *diskStorage) ClearSynonyms(term string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	if term == "" {
		return nil
	}
	s.pendingOps = append(s.pendingOps, deltaOp{typ: deltaFrameClearSynonyms, term: term})
	s.pendingSynOps[term] = append(s.pendingSynOps[term], synonymOp{kind: synonymOpClear})
	return nil
}

func (s *diskStorage) Synonyms(term string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil
	}
	set := s.effectiveSynonymsLocked(term)
	if len(set) == 0 {
		return nil
	}
	syns := make([]string, 0, len(set))
	for syn := range set {
		syns = append(syns, syn)
	}
	sort.Strings(syns)
	return syns
}

func (s *diskStorage) SynonymKeys() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return nil
	}
	terms := make(map[string]bool, len(s.synonyms)+len(s.pendingSynOps))
	for term := range s.synonyms {
		terms[term] = true
	}
	for term := range s.pendingSynOps {
		terms[term] = true
	}
	keys := make([]string, 0, len(terms))
	for term := range terms {
		if len(s.effectiveSynonymsLocked(term)) > 0 {
			keys = append(keys, term)
		}
	}
	sort.Strings(keys)
	return keys
}

// ---------- commit and compaction ----------
// ---------- 提交与压缩 ----------

func (s *diskStorage) Commit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkWritable(); err != nil {
		return err
	}
	if len(s.pendingOps) == 0 {
		return nil
	}

	// Determine the delta file to append to.
	// 确定要追加的增量文件。
	newDeltaCreated := false
	deltaName := ""
	startSize := uint32(0)
	if len(s.meta.Deltas) == 0 || s.meta.Deltas[len(s.meta.Deltas)-1].Size > s.maxDeltaFileSize {
		deltaName = fmt.Sprintf("delta-%d.gx", s.meta.NextDeltaID)
		s.meta.NextDeltaID++
		deltaPath := filepath.Join(s.path, deltaName)
		df, err := os.OpenFile(deltaPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
		if errors.Is(err, os.ErrExist) {
			// A delta with this id exists but gx.meta (read under the
			// exclusive lock) does not reference it: it was left behind by a
			// commit that crashed before gx.meta was replaced.  Reuse it.
			// 具有该 id 的增量文件已存在，但 gx.meta（在排他锁下读取）并未引用它：它是一次在替换 gx.meta 之前崩溃的提交所遗留的文件。复用它。
			df, err = os.OpenFile(deltaPath, os.O_RDWR|os.O_TRUNC, 0o644)
		}
		if err != nil {
			return newError("DatabaseError", "cannot create delta %q: %v", deltaName, err)
		}
		s.deltaFile = df
		newDeltaCreated = true
	} else {
		last := s.meta.Deltas[len(s.meta.Deltas)-1]
		deltaName = last.Name
		startSize = last.Size
		if s.deltaFile == nil {
			df, err := os.OpenFile(filepath.Join(s.path, deltaName), os.O_RDWR, 0o644)
			if err != nil {
				return newError("DatabaseError", "cannot open delta %q: %v", deltaName, err)
			}
			s.deltaFile = df
		}
	}

	frames := encodeDeltaFrames(s.pendingOps)
	if _, err := s.deltaFile.WriteAt(frames, int64(startSize)); err != nil {
		s.abortDeltaAppend(deltaName, newDeltaCreated, startSize)
		return newError("DatabaseError", "cannot append to delta %q: %v", deltaName, err)
	}
	if err := s.deltaFile.Sync(); err != nil {
		s.abortDeltaAppend(deltaName, newDeltaCreated, startSize)
		return newError("DatabaseError", "cannot sync delta %q: %v", deltaName, err)
	}
	newSize := startSize + uint32(len(frames))
	newDeltas := append([]metaDelta(nil), s.meta.Deltas...)
	if newDeltaCreated {
		newDeltas = append(newDeltas, metaDelta{Name: deltaName, Size: newSize})
	} else {
		newDeltas[len(newDeltas)-1].Size = newSize
	}

	totalDeltaBytes := uint64(0)
	for _, d := range newDeltas {
		totalDeltaBytes += uint64(d.Size)
	}
	// Compaction threshold: the configured limit, or — when the configured
	// limit is the default — adaptively a quarter of the base size (at least
	// 1MB).  Serving from a compact base is far cheaper than replaying deltas,
	// and a rewrite costs about as much as re-encoding the delta, so small
	// databases and small bases compact early while large bases keep cheap
	// incremental commits.
	// 压缩阈值：配置的上限；当配置的上限是默认值时，则自适应地取基础大小的四分之一（至少 1MB）。从紧凑的基础段提供服务远比重放增量便宜，而重写的成本大约相当于重新编码增量，因此小数据库和小基础段会较早压缩，而大基础段仍保持廉价的增量提交。
	compactBytes := s.compactDeltaBytes
	if compactBytes == defaultCompactDeltaBytes {
		adaptive := s.baseBytes / 4
		if adaptive < 1<<20 {
			adaptive = 1 << 20
		}
		if adaptive < compactBytes {
			compactBytes = adaptive
		}
	}
	needCompact := len(newDeltas) >= s.compactDeltaCount || totalDeltaBytes > compactBytes

	newMeta := s.meta
	newMeta.Deltas = newDeltas

	if needCompact {
		if err := s.compactLocked(&newMeta); err != nil {
			return err
		}
		// The new base generation already contains the entire effective state.
		// 新的基础 generation 已经包含全部生效状态。
		s.committed = newOverlay()
		s.dirtyTerms = make(map[string]bool)
	} else if err := writeMeta(s.path, &newMeta); err != nil {
		return err
	}

	s.meta = newMeta
	if !needCompact {
		// Merge pending into committed and clear pending.
		// 把待提交内容合并进已提交内容，并清空待提交内容。
		for _, op := range s.pendingOps {
			s.applyOp(&s.committed, op)
		}
	}
	s.pending = newOverlay()
	s.pendingOps = nil
	s.pendingSpelling = make(map[string]int64)
	s.pendingSynOps = make(map[string][]synonymOp)
	return nil
}

// abortDeltaAppend rolls back a failed append so the previous committed state
// remains intact and a subsequent Commit can retry.
// abortDeltaAppend 回滚失败的追加，使之前的已提交状态保持完整，后续 Commit 可以重试。
func (s *diskStorage) abortDeltaAppend(name string, created bool, startSize uint32) {
	if s.deltaFile != nil {
		_ = s.deltaFile.Close()
		s.deltaFile = nil
	}
	if created {
		_ = os.Remove(filepath.Join(s.path, name))
	} else {
		_ = os.Truncate(filepath.Join(s.path, name), int64(startSize))
	}
}

// compactLocked writes all effective documents and postings into gen-(N+1),
// atomically replaces gx.meta with an empty delta list, and removes the old
// generation and delta files.  Caller must hold s.mu for writing.
// compactLocked 把所有生效的文档和倒排表写入 gen-(N+1)，用空的增量列表原子地替换 gx.meta，并删除旧的 generation 和增量文件。调用方必须持有 s.mu 写锁。
func (s *diskStorage) compactLocked(newMeta *gxMeta) error {
	docs, postings, err := s.effectiveStateLocked()
	if err != nil {
		return err
	}

	oldGeneration := s.meta.Generation
	oldDeltas := append([]metaDelta(nil), newMeta.Deltas...)
	newGeneration := oldGeneration + 1

	tmpDir, err := os.MkdirTemp(s.path, ".gx.compact.")
	if err != nil {
		return newError("DatabaseError", "cannot create compaction directory: %v", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	maxDocID := uint32(0)
	for _, d := range docs {
		if d.DocID > maxDocID {
			maxDocID = d.DocID
		}
	}
	if err := writeGeneration(tmpDir, docs, postings, maxDocID,
		s.effectiveSpellingsLocked(), s.effectiveSynonymMapLocked()); err != nil {
		return err
	}
	fsyncDir(tmpDir)

	newGenDir := filepath.Join(s.path, fmt.Sprintf("gen-%d", newGeneration))
	if _, err := os.Stat(newGenDir); err == nil {
		_ = os.RemoveAll(newGenDir)
	}
	if err := os.Rename(tmpDir, newGenDir); err != nil {
		return newError("DatabaseError", "cannot install generation %d: %v", newGeneration, err)
	}
	cleanupTmp = false
	fsyncDir(s.path)

	// Release the delta handle before removing old delta files.
	// 在删除旧增量文件之前释放增量句柄。
	if s.deltaFile != nil {
		_ = s.deltaFile.Close()
		s.deltaFile = nil
	}

	compactMeta := *newMeta
	compactMeta.Generation = newGeneration
	compactMeta.Deltas = nil
	// The generation and deltas superseded now stay on disk until the next
	// compaction, so readers that loaded the previous gx.meta moments ago
	// can still open them; files retired by the previous compaction go.
	// 现在被取代的 generation 和增量会保留在磁盘上直到下一次压缩，因此不久前加载了上一个 gx.meta 的读者仍能打开它们；上次压缩退休的文件则会被删除。
	prevRetiredGen := s.meta.RetiredGen
	prevRetiredDeltas := s.meta.RetiredDeltas
	compactMeta.RetiredGen = oldGeneration + 1
	compactMeta.RetiredDeltas = oldDeltas
	if err := writeMeta(s.path, &compactMeta); err != nil {
		return err
	}

	// Swap in the new base generation.
	// 换入新的基础 generation。
	s.closeBaseHandles()
	s.meta.Generation = newGeneration
	if err := s.openBase(); err != nil {
		return err
	}
	*newMeta = compactMeta

	// Best-effort cleanup of the files retired by the previous compaction.
	// 尽力清理上次压缩退休的文件。
	if prevRetiredGen > 0 {
		if g := prevRetiredGen - 1; g != newGeneration && g != oldGeneration {
			_ = os.RemoveAll(filepath.Join(s.path, fmt.Sprintf("gen-%d", g)))
		}
	}
	for _, d := range prevRetiredDeltas {
		_ = os.Remove(filepath.Join(s.path, d.Name))
	}
	return nil
}

// effectiveStateLocked returns the merged documents and postings of base +
// committed + pending layers, sorted for deterministic on-disk encoding.
// effectiveStateLocked 返回基础层 + 已提交层 + 待提交层合并后的文档和倒排表，并排序以保证磁盘编码的确定性。
func (s *diskStorage) effectiveStateLocked() ([]*docRecord, map[string][]posting, error) {
	docIDs := make(map[uint32]bool)
	for i := uint32(0); i < s.maxDocID; i++ {
		if s.docIndex[i].Offset != 0 {
			docIDs[i+1] = true
		}
	}
	for id, doc := range s.committed.docs {
		if doc != nil {
			docIDs[id] = true
		}
	}
	for id, doc := range s.pending.docs {
		if doc != nil {
			docIDs[id] = true
		}
	}

	ids := make([]uint32, 0, len(docIDs))
	for id := range docIDs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	docs := make([]*docRecord, 0, len(ids))
	for _, id := range ids {
		doc, exists, err := s.docStateLocked(id)
		if err != nil {
			return nil, nil, err
		}
		if exists {
			docs = append(docs, doc)
		}
	}

	postings := make(map[string]map[uint32]posting)
	addTerm := func(term string, p posting) {
		m := postings[term]
		if m == nil {
			m = make(map[uint32]posting)
			postings[term] = m
		}
		m[p.DocID] = p
	}
	for term, ti := range s.terms {
		pl, err := readPostingsListAt(s.postingsFile, ti.Offset, ti.Length)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range pl {
			if !s.isModifiedDoc(p.DocID) {
				addTerm(term, p)
			}
		}
	}
	for term, m := range s.committed.postings {
		for id, p := range m {
			if _, replaced := s.pending.docs[id]; replaced {
				continue
			}
			if docIDs[id] {
				addTerm(term, p)
			}
		}
	}
	for term, m := range s.pending.postings {
		for id, p := range m {
			if docIDs[id] {
				addTerm(term, p)
			}
		}
	}

	sortedPostings := make(map[string][]posting, len(postings))
	for term, m := range postings {
		pl := make([]posting, 0, len(m))
		for _, p := range m {
			pl = append(pl, p)
		}
		sort.Slice(pl, func(i, j int) bool { return pl[i].DocID < pl[j].DocID })
		sortedPostings[term] = pl
	}
	return docs, sortedPostings, nil
}

// ---------- close ----------
// ---------- 关闭 ----------

func (s *diskStorage) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.releaseLock()
	s.closeBaseHandles()
	if s.deltaFile != nil {
		_ = s.deltaFile.Close()
		s.deltaFile = nil
	}
	return nil
}

func (s *diskStorage) closeBaseHandles() {
	for _, f := range []*os.File{s.termsFile, s.postingsFile, s.docsFile, s.docTermsFile} {
		if f != nil {
			_ = f.Close()
		}
	}
	s.termsFile, s.postingsFile, s.docsFile, s.docTermsFile = nil, nil, nil, nil
	s.docTerms = nil
}

func (s *diskStorage) closeHandles() {
	s.closeBaseHandles()
	if s.deltaFile != nil {
		_ = s.deltaFile.Close()
		s.deltaFile = nil
	}
}

// ---------- file format helpers ----------
// ---------- 文件格式辅助函数 ----------

func writeMeta(path string, m *gxMeta) error {
	body, err := json.Marshal(m)
	if err != nil {
		return newError("SerialisationError", "cannot encode metadata: %v", err)
	}
	buf := make([]byte, 0, len(metaMagic)+4+len(body)+4)
	buf = append(buf, metaMagic...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(body)))
	buf = append(buf, body...)
	buf = binary.LittleEndian.AppendUint32(buf, crc32.ChecksumIEEE(body))

	tmp, err := os.CreateTemp(path, ".gx.meta.")
	if err != nil {
		return newError("DatabaseError", "cannot create temporary metadata file: %v", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(buf); err != nil {
		_ = tmp.Close()
		return newError("DatabaseError", "cannot write metadata: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return newError("DatabaseError", "cannot sync metadata: %v", err)
	}
	if err := tmp.Close(); err != nil {
		return newError("DatabaseError", "cannot close metadata: %v", err)
	}
	if err := os.Rename(tmpName, filepath.Join(path, "gx.meta")); err != nil {
		return newError("DatabaseError", "cannot replace metadata: %v", err)
	}
	fsyncDir(path)
	return nil
}

func readMeta(path string, m *gxMeta) error {
	data, err := os.ReadFile(filepath.Join(path, "gx.meta"))
	if err != nil {
		return newError("DatabaseError", "cannot read metadata: %v", err)
	}
	if len(data) < 16 || string(data[:8]) != metaMagic {
		return newError("SerialisationError", "invalid metadata magic")
	}
	n := binary.LittleEndian.Uint32(data[8:12])
	if uint64(len(data)) != uint64(12)+uint64(n)+4 {
		return newError("SerialisationError", "invalid metadata length")
	}
	body := data[12 : 12+n]
	want := binary.LittleEndian.Uint32(data[12+n:])
	if crc32.ChecksumIEEE(body) != want {
		return newError("SerialisationError", "metadata CRC mismatch")
	}
	if err := json.Unmarshal(body, m); err != nil {
		return newError("SerialisationError", "invalid metadata JSON: %v", err)
	}
	if m.Generation < 0 {
		return newError("SerialisationError", "invalid generation in metadata")
	}
	if m.NextDeltaID == 0 {
		m.NextDeltaID = 1
	}
	return nil
}

// fsyncDir is best-effort: some filesystems do not support syncing directories.
// fsyncDir 是尽力而为的：有些文件系统不支持同步目录。
func fsyncDir(path string) {
	if f, err := os.Open(path); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

type bufWriter struct{ b []byte }

func (w *bufWriter) u16(v uint16) { w.b = binary.LittleEndian.AppendUint16(w.b, v) }
func (w *bufWriter) u32(v uint32) { w.b = binary.LittleEndian.AppendUint32(w.b, v) }
func (w *bufWriter) u64(v uint64) { w.b = binary.LittleEndian.AppendUint64(w.b, v) }
func (w *bufWriter) raw(b []byte) { w.b = append(w.b, b...) }
func (w *bufWriter) str(s string) {
	w.u32(uint32(len(s)))
	w.raw([]byte(s))
}

type bufReader struct {
	b   []byte
	pos int
}

func (r *bufReader) need(n int) error {
	if n < 0 || n > len(r.b)-r.pos {
		return newError("SerialisationError", "unexpected end of data")
	}
	return nil
}
func (r *bufReader) remaining() int { return len(r.b) - r.pos }
func (r *bufReader) u16() (uint16, error) {
	if err := r.need(2); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint16(r.b[r.pos:])
	r.pos += 2
	return v, nil
}
func (r *bufReader) u32() (uint32, error) {
	if err := r.need(4); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint32(r.b[r.pos:])
	r.pos += 4
	return v, nil
}
func (r *bufReader) u64() (uint64, error) {
	if err := r.need(8); err != nil {
		return 0, err
	}
	v := binary.LittleEndian.Uint64(r.b[r.pos:])
	r.pos += 8
	return v, nil
}
func (r *bufReader) str() (string, error) {
	n, err := r.u32()
	if err != nil {
		return "", err
	}
	if err := r.need(int(n)); err != nil {
		return "", err
	}
	s := string(r.b[r.pos : r.pos+int(n)])
	r.pos += int(n)
	return s, nil
}

func encodeDeltaFrames(ops []deltaOp) []byte {
	var out []byte
	for _, op := range ops {
		var w bufWriter
		w.u8(op.typ)
		switch op.typ {
		case deltaFrameUpsert:
			w.u32(op.doc.DocID)
			w.u32(op.doc.DocLen)
			w.str(op.doc.Data)
			slots := make([]ValueSlot, 0, len(op.doc.Values))
			for slot, val := range op.doc.Values {
				if val != "" {
					slots = append(slots, slot)
				}
			}
			sort.Slice(slots, func(i, j int) bool { return slots[i] < slots[j] })
			w.u32(uint32(len(slots)))
			for _, slot := range slots {
				w.u32(uint32(slot))
				w.str(op.doc.Values[slot])
			}
			w.u32(uint32(len(op.terms)))
			for _, tp := range op.terms {
				w.str(tp.Term)
				w.u32(tp.Wdf)
				w.u32(uint32(len(tp.Pos)))
				for _, p := range tp.Pos {
					w.u32(p)
				}
			}
		case deltaFrameDelete:
			w.u32(op.docID)
		case deltaFrameAddSpelling, deltaFrameRemoveSpelling:
			w.u32(op.freq)
			w.str(op.word)
		case deltaFrameAddSynonym, deltaFrameRemoveSynonym:
			w.str(op.term)
			w.str(op.synonym)
		case deltaFrameClearSynonyms:
			w.str(op.term)
		default:
			w.u32(op.docID)
		}
		out = binary.LittleEndian.AppendUint32(out, uint32(len(w.b)))
		out = binary.LittleEndian.AppendUint32(out, crc32.ChecksumIEEE(w.b))
		out = append(out, w.b...)
	}
	return out
}

func (w *bufWriter) u8(v byte) { w.b = append(w.b, v) }

func (r *bufReader) u8() (byte, error) {
	if err := r.need(1); err != nil {
		return 0, err
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

func decodeDeltaFrames(data []byte) ([]deltaOp, error) {
	var ops []deltaOp
	for pos := 0; pos < len(data); {
		if len(data)-pos < 8 {
			return nil, newError("SerialisationError", "truncated delta frame header")
		}
		n := binary.LittleEndian.Uint32(data[pos:])
		wantCRC := binary.LittleEndian.Uint32(data[pos+4:])
		pos += 8
		if uint64(n) > uint64(len(data)-pos) {
			return nil, newError("SerialisationError", "truncated delta frame payload")
		}
		payload := data[pos : pos+int(n)]
		pos += int(n)
		if crc32.ChecksumIEEE(payload) != wantCRC {
			return nil, newError("SerialisationError", "delta frame CRC mismatch")
		}
		op, err := decodeDeltaPayload(payload)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

func decodeDeltaPayload(payload []byte) (deltaOp, error) {
	r := &bufReader{b: payload}
	typ, err := r.u8()
	if err != nil {
		return deltaOp{}, err
	}
	switch typ {
	case deltaFrameUpsert:
		docID, err := r.u32()
		if err != nil {
			return deltaOp{}, err
		}
		docLen, err := r.u32()
		if err != nil {
			return deltaOp{}, err
		}
		data, err := r.str()
		if err != nil {
			return deltaOp{}, err
		}
		valCount, err := r.u32()
		if err != nil {
			return deltaOp{}, err
		}
		if uint64(valCount) > uint64(r.remaining()/8) {
			return deltaOp{}, newError("SerialisationError", "invalid value count")
		}
		doc := &docRecord{DocID: docID, DocLen: docLen, Data: data}
		if valCount > 0 {
			doc.Values = make(map[ValueSlot]string, valCount)
		}
		for i := uint32(0); i < valCount; i++ {
			slot, err := r.u32()
			if err != nil {
				return deltaOp{}, err
			}
			val, err := r.str()
			if err != nil {
				return deltaOp{}, err
			}
			if val != "" {
				doc.Values[ValueSlot(slot)] = val
			}
		}
		termCount, err := r.u32()
		if err != nil {
			return deltaOp{}, err
		}
		if uint64(termCount) > uint64(r.remaining()/12) {
			return deltaOp{}, newError("SerialisationError", "invalid term count")
		}
		terms := make([]termPosting, 0, termCount)
		for i := uint32(0); i < termCount; i++ {
			term, err := r.str()
			if err != nil {
				return deltaOp{}, err
			}
			wdf, err := r.u32()
			if err != nil {
				return deltaOp{}, err
			}
			posCount, err := r.u32()
			if err != nil {
				return deltaOp{}, err
			}
			if uint64(posCount) > uint64(r.remaining()/4) {
				return deltaOp{}, newError("SerialisationError", "invalid position count")
			}
			pos := make([]uint32, posCount)
			for j := uint32(0); j < posCount; j++ {
				p, err := r.u32()
				if err != nil {
					return deltaOp{}, err
				}
				pos[j] = p
			}
			terms = append(terms, termPosting{Term: term, Wdf: wdf, Pos: pos})
		}
		return deltaOp{typ: typ, doc: doc, terms: terms}, nil
	case deltaFrameDelete:
		docID, err := r.u32()
		if err != nil {
			return deltaOp{}, err
		}
		return deltaOp{typ: typ, docID: docID}, nil
	case deltaFrameAddSpelling, deltaFrameRemoveSpelling:
		freq, err := r.u32()
		if err != nil {
			return deltaOp{}, err
		}
		word, err := r.str()
		if err != nil {
			return deltaOp{}, err
		}
		return deltaOp{typ: typ, word: word, freq: freq}, nil
	case deltaFrameAddSynonym, deltaFrameRemoveSynonym:
		term, err := r.str()
		if err != nil {
			return deltaOp{}, err
		}
		synonym, err := r.str()
		if err != nil {
			return deltaOp{}, err
		}
		return deltaOp{typ: typ, term: term, synonym: synonym}, nil
	case deltaFrameClearSynonyms:
		term, err := r.str()
		if err != nil {
			return deltaOp{}, err
		}
		return deltaOp{typ: typ, term: term}, nil
	default:
		return deltaOp{}, newError("SerialisationError", "unknown delta frame type %d", typ)
	}
}

// writeGeneration writes an immutable generation segment into dir.
// docs must be sorted by DocID and contain no gaps beyond maxDocID.
// spellings and synonyms are the effective extras snapshot; they may be nil
// for an empty database or when loading an old generation without extras.
// writeGeneration 把一个不可变的 generation 段写入 dir。docs 必须按 DocID 排序，并且除 maxDocID 之外不能有空隙。spellings 和 synonyms 是生效附加功能快照；对于空数据库，或在加载没有附加功能的旧 generation 时，它们可以为 nil。
func writeGeneration(dir string, docs []*docRecord, postings map[string][]posting, maxDocID uint32,
	spellings []spellingEntry, synonyms map[string]map[string]bool) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return newError("DatabaseError", "cannot create generation directory: %v", err)
	}
	terms := make([]string, 0, len(postings))
	for t := range postings {
		terms = append(terms, t)
	}
	sort.Strings(terms)

	// Build postings data and term dictionary.
	// 构建倒排表数据和词项词典。
	var pw bufWriter
	var tw bufWriter
	tw.raw([]byte(termsMagic))
	tw.u32(uint32(len(terms)))
	for _, term := range terms {
		if len(term) > 0xffff {
			return newError("SerialisationError", "term too long (%d bytes)", len(term))
		}
		pl := postings[term]
		offset := uint64(len(pw.b))
		encodePostingsList(&pw, pl)
		length := uint32(len(pw.b)) - uint32(offset)
		var totalWdf uint64
		for _, p := range pl {
			totalWdf += uint64(p.Wdf)
		}
		tw.u16(uint16(len(term)))
		tw.raw([]byte(term))
		tw.u64(offset)
		tw.u32(length)
		tw.u32(uint32(len(pl)))
		tw.u64(totalWdf)
	}

	// Build docs data and docindex.
	// 构建文档数据和 docindex。
	var dw bufWriter
	dw.raw([]byte{docsPadByte}) // offset 0 is reserved to mean "absent"（中文：偏移 0 保留用于表示“不存在”）
	locations := make([]docLocation, maxDocID)
	for _, doc := range docs {
		if doc.DocID == 0 || doc.DocID > maxDocID {
			return newError("SerialisationError", "document ID %d out of range", doc.DocID)
		}
		offset := uint32(len(dw.b))
		encodeDocRecord(&dw, doc)
		locations[doc.DocID-1] = docLocation{Offset: offset, Length: uint32(len(dw.b)) - offset}
	}
	var iw bufWriter
	iw.raw([]byte(docIndexMagic))
	iw.u32(maxDocID)
	for _, loc := range locations {
		iw.u32(loc.Offset)
		iw.u32(loc.Length)
	}
	var dl bufWriter
	dl.raw([]byte(docLensMagic))
	dl.u32(maxDocID)
	lens := make([]uint32, maxDocID)
	for _, doc := range docs {
		if doc.DocID >= 1 && doc.DocID <= maxDocID {
			lens[doc.DocID-1] = doc.DocLen
		}
	}
	for _, l := range lens {
		dl.u32(l)
	}
	// Per-document term lists (term names + wdf) for ESet/facet expansion.
	// The location table is stored before the term-list blob; a leading pad
	// byte reserves offset 0 for "no term list".
	// 供 ESet/分面扩展使用的逐文档词项列表（词项名称 + wdf）。位置表存储在词项列表数据块之前；开头的填充字节保留偏移 0 用于表示“没有词项列表”。
	termsByDoc := make([][]termPosting, int(maxDocID)+1)
	for _, term := range terms {
		for _, p := range postings[term] {
			if p.DocID >= 1 && int(p.DocID) <= int(maxDocID) {
				termsByDoc[p.DocID] = append(termsByDoc[p.DocID], termPosting{Term: term, Wdf: p.Wdf})
			}
		}
	}
	var dtb bufWriter
	dtb.raw([]byte{0}) // offset 0 is the absent sentinel（中文：偏移 0 是不存在哨兵值）
	dtLocs := make([]docLocation, maxDocID)
	for id := uint32(1); id <= maxDocID; id++ {
		list := termsByDoc[id]
		if len(list) == 0 {
			continue
		}
		off := uint32(len(dtb.b))
		dtb.u32(uint32(len(list)))
		for _, tp := range list {
			dtb.str(tp.Term)
			dtb.u32(tp.Wdf)
		}
		dtLocs[id-1] = docLocation{Offset: off, Length: uint32(len(dtb.b)) - off}
	}
	dtBase := uint64(12) + uint64(maxDocID)*8
	if dtBase+uint64(len(dtb.b)) > uint64(math.MaxUint32) {
		return newError("SerialisationError", "docterms file too large")
	}
	var dtw bufWriter
	dtw.raw([]byte(docTermsMagic))
	dtw.u32(maxDocID)
	for _, loc := range dtLocs {
		if loc.Offset == 0 {
			dtw.u32(0)
			dtw.u32(0)
			continue
		}
		dtw.u32(uint32(dtBase) + loc.Offset)
		dtw.u32(loc.Length)
	}
	dtw.raw(dtb.b)
	spellingData := encodeSpellingFile(spellings)
	synonymData := encodeSynonymsFile(synonyms)

	files := map[string][]byte{
		"terms":    tw.b,
		"postings": pw.b,
		"docs":     dw.b,
		"docindex": iw.b,
		"doclens":  dl.b,
		"docterms": dtw.b,
		"spelling": spellingData,
		"synonyms": synonymData,
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			return newError("DatabaseError", "cannot write %s: %v", name, err)
		}
	}
	// Sync the files.
	// 同步这些文件。
	for name := range files {
		if f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDONLY, 0); err == nil {
			_ = f.Sync()
			_ = f.Close()
		}
	}
	return nil
}

// encodeSpellingFile serialises the spelling dictionary: magic, count, then
// word-length/word/frequency triples sorted ascending by word.
// encodeSpellingFile 序列化拼写词典：magic、计数，以及按词升序排列的词长度/词/频率三元组。
func encodeSpellingFile(spellings []spellingEntry) []byte {
	entries := make([]spellingEntry, 0, len(spellings))
	for _, e := range spellings {
		if e.Word != "" && e.Freq > 0 {
			entries = append(entries, e)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Word < entries[j].Word })
	var w bufWriter
	w.raw([]byte(spellingMagic))
	w.u32(uint32(len(entries)))
	for _, e := range entries {
		w.str(e.Word)
		w.u32(e.Freq)
	}
	return w.b
}

// encodeSynonymsFile serialises the synonym table: magic, term count, then
// per term its length/bytes, synonym count, and sorted synonyms.  Terms with
// an empty synonym set are omitted.
// encodeSynonymsFile 序列化同义词表：magic、词项数量，然后对每个词项依次写入其长度/字节、同义词数量以及排序后的同义词。同义词集合为空的词项会被省略。
func encodeSynonymsFile(synonyms map[string]map[string]bool) []byte {
	type termSynonyms struct {
		term string
		syns []string
	}
	terms := make([]termSynonyms, 0, len(synonyms))
	for term, set := range synonyms {
		if term == "" {
			continue
		}
		syns := make([]string, 0, len(set))
		for syn := range set {
			if syn != "" {
				syns = append(syns, syn)
			}
		}
		if len(syns) > 0 {
			sort.Strings(syns)
			terms = append(terms, termSynonyms{term: term, syns: syns})
		}
	}
	sort.Slice(terms, func(i, j int) bool { return terms[i].term < terms[j].term })
	var w bufWriter
	w.raw([]byte(synonymsMagic))
	w.u32(uint32(len(terms)))
	for _, ts := range terms {
		w.str(ts.term)
		w.u32(uint32(len(ts.syns)))
		for _, syn := range ts.syns {
			w.str(syn)
		}
	}
	return w.b
}

func loadSpellingFile(path string) (map[string]uint32, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Generations written by older versions have no spelling file.
			// 旧版本写出的 generation 没有拼写文件。
			return make(map[string]uint32), nil
		}
		return nil, newError("DatabaseError", "cannot read %s: %v", path, err)
	}
	return decodeSpellingFile(data)
}

func decodeSpellingFile(data []byte) (map[string]uint32, error) {
	if len(data) < len(spellingMagic)+4 || string(data[:len(spellingMagic)]) != spellingMagic {
		return nil, newError("SerialisationError", "invalid spelling file magic")
	}
	r := &bufReader{b: data[len(spellingMagic):]}
	count, err := r.u32()
	if err != nil {
		return nil, err
	}
	if uint64(count) > uint64(r.remaining()/8) {
		return nil, newError("SerialisationError", "invalid spelling count")
	}
	out := make(map[string]uint32, min(int(count), r.remaining()/8))
	for i := uint32(0); i < count; i++ {
		word, err := r.str()
		if err != nil {
			return nil, err
		}
		freq, err := r.u32()
		if err != nil {
			return nil, err
		}
		if freq > 0 {
			out[word] = freq
		}
	}
	if r.remaining() != 0 {
		return nil, newError("SerialisationError", "trailing bytes in spelling file")
	}
	return out, nil
}

func loadSynonymsFile(path string) (map[string]map[string]bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// Generations written by older versions have no synonym file.
			// 旧版本写出的 generation 没有同义词文件。
			return make(map[string]map[string]bool), nil
		}
		return nil, newError("DatabaseError", "cannot read %s: %v", path, err)
	}
	return decodeSynonymsFile(data)
}

func decodeSynonymsFile(data []byte) (map[string]map[string]bool, error) {
	if len(data) < len(synonymsMagic)+4 || string(data[:len(synonymsMagic)]) != synonymsMagic {
		return nil, newError("SerialisationError", "invalid synonyms file magic")
	}
	r := &bufReader{b: data[len(synonymsMagic):]}
	termCount, err := r.u32()
	if err != nil {
		return nil, err
	}
	if uint64(termCount) > uint64(r.remaining()/8) {
		return nil, newError("SerialisationError", "invalid synonym term count")
	}
	out := make(map[string]map[string]bool, min(int(termCount), r.remaining()/8))
	for i := uint32(0); i < termCount; i++ {
		term, err := r.str()
		if err != nil {
			return nil, err
		}
		synCount, err := r.u32()
		if err != nil {
			return nil, err
		}
		if uint64(synCount) > uint64(r.remaining()/4) {
			return nil, newError("SerialisationError", "invalid synonym count")
		}
		set := make(map[string]bool, synCount)
		for j := uint32(0); j < synCount; j++ {
			syn, err := r.str()
			if err != nil {
				return nil, err
			}
			if syn != "" {
				set[syn] = true
			}
		}
		if len(set) > 0 {
			if term == "" {
				return nil, newError("SerialisationError", "empty synonym term")
			}
			if m := out[term]; m != nil {
				for syn := range set {
					m[syn] = true
				}
			} else {
				out[term] = set
			}
		}
	}
	if r.remaining() != 0 {
		return nil, newError("SerialisationError", "trailing bytes in synonyms file")
	}
	return out, nil
}

func encodePostingsList(w *bufWriter, pl []posting) {
	w.u32(uint32(len(pl)))
	var prev uint32
	for _, p := range pl {
		w.u32(p.DocID - prev)
		prev = p.DocID
		w.u32(p.Wdf)
		w.u32(uint32(len(p.Pos)))
		for _, pos := range p.Pos {
			w.u32(pos)
		}
	}
}

func encodeDocRecord(w *bufWriter, doc *docRecord) {
	w.u32(doc.DocLen)
	w.str(doc.Data)
	slots := make([]ValueSlot, 0, len(doc.Values))
	for slot, val := range doc.Values {
		if val != "" {
			slots = append(slots, slot)
		}
	}
	sort.Slice(slots, func(i, j int) bool { return slots[i] < slots[j] })
	w.u32(uint32(len(slots)))
	for _, slot := range slots {
		w.u32(uint32(slot))
		w.str(doc.Values[slot])
	}
}

func decodeTermDict(data []byte) (map[string]termInfo, error) {
	if len(data) < 12 || string(data[:8]) != termsMagic {
		return nil, newError("SerialisationError", "invalid term dictionary magic")
	}
	r := &bufReader{b: data[8:]}
	count, err := r.u32()
	if err != nil {
		return nil, err
	}
	terms := make(map[string]termInfo, min(int(count), r.remaining()/30))
	for i := uint32(0); i < count; i++ {
		n, err := r.u16()
		if err != nil {
			return nil, err
		}
		if err := r.need(int(n)); err != nil {
			return nil, err
		}
		term := string(r.b[r.pos : r.pos+int(n)])
		r.pos += int(n)
		offset, err := r.u64()
		if err != nil {
			return nil, err
		}
		length, err := r.u32()
		if err != nil {
			return nil, err
		}
		docFreq, err := r.u32()
		if err != nil {
			return nil, err
		}
		totalWdf, err := r.u64()
		if err != nil {
			return nil, err
		}
		terms[term] = termInfo{Offset: offset, Length: length, DocFreq: docFreq, TotalWdf: totalWdf}
	}
	return terms, nil
}

func decodeDocIndex(data []byte) ([]docLocation, uint32, error) {
	if len(data) < 12 || string(data[:8]) != docIndexMagic {
		return nil, 0, newError("SerialisationError", "invalid docindex magic")
	}
	maxDocID := binary.LittleEndian.Uint32(data[8:12])
	if uint64(len(data)-12) != uint64(maxDocID)*8 {
		return nil, 0, newError("SerialisationError", "invalid docindex length")
	}
	locs := make([]docLocation, maxDocID)
	for i := uint32(0); i < maxDocID; i++ {
		off := int(12 + i*8)
		locs[i] = docLocation{
			Offset: binary.LittleEndian.Uint32(data[off:]),
			Length: binary.LittleEndian.Uint32(data[off+4:]),
		}
	}
	return locs, maxDocID, nil
}

func decodeDocLens(data []byte) ([]uint32, error) {
	if len(data) < 12 || string(data[:8]) != docLensMagic {
		return nil, newError("SerialisationError", "invalid doclens magic")
	}
	maxDocID := binary.LittleEndian.Uint32(data[8:12])
	if uint64(len(data)-12) != uint64(maxDocID)*4 {
		return nil, newError("SerialisationError", "invalid doclens length")
	}
	lens := make([]uint32, maxDocID)
	for i := uint32(0); i < maxDocID; i++ {
		lens[i] = binary.LittleEndian.Uint32(data[12+int(i)*4:])
	}
	return lens, nil
}

// openDocTermsFile opens a generation's docterms file and reads its
// per-document location index.  A missing file (an older generation) returns
// (nil, nil, nil) so callers can fall back to scanning all terms.
// openDocTermsFile 打开某个 generation 的 docterms 文件并读取其逐文档位置索引。文件缺失（较旧的 generation）时返回 (nil, nil, nil)，以便调用方回退到扫描全部词项。
func openDocTermsFile(path string) (*os.File, []docLocation, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, newError("DatabaseError", "cannot open %s: %v", path, err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, newError("DatabaseError", "cannot stat %s: %v", path, err)
	}
	head := make([]byte, 12)
	if _, err := f.ReadAt(head, 0); err != nil {
		_ = f.Close()
		return nil, nil, newError("SerialisationError", "cannot read docterms header: %v", err)
	}
	if string(head[:8]) != docTermsMagic {
		_ = f.Close()
		return nil, nil, newError("SerialisationError", "invalid docterms magic")
	}
	maxDocID := binary.LittleEndian.Uint32(head[8:12])
	indexBytes := uint64(maxDocID) * 8
	if uint64(info.Size()) < 12+indexBytes {
		_ = f.Close()
		return nil, nil, newError("SerialisationError", "docterms file is truncated")
	}
	if maxDocID == 0 {
		return f, nil, nil
	}
	idx := make([]byte, indexBytes)
	if _, err := f.ReadAt(idx, 12); err != nil {
		_ = f.Close()
		return nil, nil, newError("DatabaseError", "cannot read docterms index: %v", err)
	}
	locs := make([]docLocation, maxDocID)
	for i := uint32(0); i < maxDocID; i++ {
		locs[i] = docLocation{
			Offset: binary.LittleEndian.Uint32(idx[int(i)*8:]),
			Length: binary.LittleEndian.Uint32(idx[int(i)*8+4:]),
		}
	}
	return f, locs, nil
}

func readPostingsListAt(f *os.File, offset uint64, length uint32) ([]posting, error) {
	if length == 0 {
		return nil, newError("SerialisationError", "empty postings list")
	}
	buf := make([]byte, length)
	if _, err := f.ReadAt(buf, int64(offset)); err != nil {
		return nil, newError("DatabaseError", "cannot read postings at %d: %v", offset, err)
	}
	r := &bufReader{b: buf}
	count, err := r.u32()
	if err != nil {
		return nil, err
	}
	if uint64(count) > uint64(r.remaining()/12) {
		return nil, newError("SerialisationError", "invalid postings count")
	}
	pl := make([]posting, 0, count)
	var prev uint32
	for i := uint32(0); i < count; i++ {
		delta, err := r.u32()
		if err != nil {
			return nil, err
		}
		docID := prev + delta
		prev = docID
		wdf, err := r.u32()
		if err != nil {
			return nil, err
		}
		posCount, err := r.u32()
		if err != nil {
			return nil, err
		}
		pos := make([]uint32, posCount)
		for j := uint32(0); j < posCount; j++ {
			p, err := r.u32()
			if err != nil {
				return nil, err
			}
			pos[j] = p
		}
		pl = append(pl, posting{DocID: docID, Wdf: wdf, Pos: pos})
	}
	if r.pos != len(buf) {
		return nil, newError("SerialisationError", "trailing bytes in postings list")
	}
	return pl, nil
}

func readDocAt(f *os.File, offset, length uint32, docID uint32) (*docRecord, error) {
	buf := make([]byte, length)
	if _, err := f.ReadAt(buf, int64(offset)); err != nil && !errors.Is(err, io.EOF) {
		return nil, newError("DatabaseError", "cannot read document %d: %v", docID, err)
	}
	r := &bufReader{b: buf}
	docLen, err := r.u32()
	if err != nil {
		return nil, err
	}
	data, err := r.str()
	if err != nil {
		return nil, err
	}
	valCount, err := r.u32()
	if err != nil {
		return nil, err
	}
	if uint64(valCount) > uint64(r.remaining()/8) {
		return nil, newError("SerialisationError", "invalid value count in document %d", docID)
	}
	doc := &docRecord{DocID: docID, DocLen: docLen, Data: data}
	if valCount > 0 {
		doc.Values = make(map[ValueSlot]string, valCount)
	}
	for i := uint32(0); i < valCount; i++ {
		slot, err := r.u32()
		if err != nil {
			return nil, err
		}
		val, err := r.str()
		if err != nil {
			return nil, err
		}
		if val != "" {
			doc.Values[ValueSlot(slot)] = val
		}
	}
	if r.pos != len(buf) {
		return nil, newError("SerialisationError", "trailing bytes in document %d", docID)
	}
	return doc, nil
}

func cloneDoc(doc *docRecord) *docRecord {
	if doc == nil {
		return nil
	}
	out := &docRecord{DocID: doc.DocID, DocLen: doc.DocLen, Data: doc.Data}
	if len(doc.Values) > 0 {
		out.Values = make(map[ValueSlot]string, len(doc.Values))
		for slot, val := range doc.Values {
			if val != "" {
				out.Values[slot] = val
			}
		}
	}
	return out
}

func cloneTermPostings(terms []termPosting) []termPosting {
	if len(terms) == 0 {
		return nil
	}
	out := make([]termPosting, len(terms))
	for i, tp := range terms {
		out[i] = termPosting{Term: tp.Term, Wdf: tp.Wdf, Pos: append([]uint32(nil), tp.Pos...)}
	}
	return out
}
