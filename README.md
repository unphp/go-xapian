# go-xapian (pure Go)

**English** | [简体中文](README.zh-CN.md)

A **pure-Go, cgo-free reimplementation** of the [cgo-xapian](https://github.com/unphp/cgo-xapian) Xapian search-engine binding. The original module's exported API is kept intact, and additional Xapian features — spelling suggestions, synonym tables, ESet/query expansion and value facets, multi-database sharding, and a remote backend — are implemented in Go as well. Everything below the API — storage engine, query parser, BM25 evaluator, Porter2 stemmer, sortable value codecs — has **zero third-party dependencies and zero C/C++ toolchain requirements**.

- **Module path:** `github.com/unphp/go-xapian` (the cgo original is now `github.com/unphp/cgo-xapian`). To migrate from the cgo version, change the import path to this module (or point a local `replace` at this directory); the public API is unchanged. A plain `Open` still works for reading (it detects glass); the cgo version's `OpenWritable`/`Create` operate on glass, but here they default to the package's own format, so use `OpenWritableGlass`/`CreateGlass` for glass databases.
- **Usage guide (Chinese):** [USAGE.zh-CN.md](USAGE.zh-CN.md) — method-by-method integration guide with complete examples.
- **Licence:** **GPL-3.0-or-later** (see [LICENSE](LICENSE) and [NOTICE](NOTICE)). This module uses no cgo and links no libxapian. Parts of it are **line-by-line Go ports** of libxapian 2.2.1 (the glass format and B-tree, the glass read cursors, the query parser, the matcher, the wire protocol, BM25 weighting, ESet, spelling, sortable serialisation — the list is in [NOTICE](NOTICE)); the self-contained on-disk format is an original implementation. The ports make the whole a derivative work, so it carries the GPL; see the Licence section below. Each source file's header says which of the two it is.


## Relationship to the cgo original

| | [cgo-xapian](https://github.com/unphp/cgo-xapian) (untouched) | `go-xapian` (this directory) |
|---|---|---|
| Implementation | cgo + C++ shim + libxapian.so + libstdc++ | pure Go |
| Build | g++, Xapian headers/libs, rpath, LD_LIBRARY_PATH | `CGO_ENABLED=0 go build ./...` |
| On-disk format | Xapian glass (`*.glass`) | own format by default; glass read/write via `OpenGlass`/`CreateGlass` |
| Public API | `github.com/unphp/cgo-xapian` | original API kept (import path changes), plus spelling/synonyms/ESet/sharding/remote |
| Portability | toolchain-bound Linux builds | verified: linux/amd64, linux/arm64, windows/amd64, darwin/arm64, freebsd/amd64 |

> Databases created with `OpenWritable`/`Create` use this package's own format (not glass). Glass databases — including existing ones — are opened with `OpenGlass`/`Open` and written with `CreateGlass`/`OpenWritableGlass`; see *Differences from the original Xapian*, item 2.

## Parity evidence

> The 2026-12 full audit found and fixed 35 defects (glass level-3 B-tree lost writes, blocking writer lock, double buffer release, protocol OOMs, …); the numbers below are from after it.

1. **Stemming:** differential-tested against libxapian 2.2.1's own `Stem("english")` on **59,258 words → 0 mismatches**. 167 golden vectors extracted from real Xapian are embedded in `stemmer_test.go`, covering every Porter2 rule family (exceptions, steps 0–5, region prefixes, dying/flying-style y-ing specials, -logy handling, short-syllable edges).
2. **API/semantics:** the original module's full test suite (`xapian_test.go` — indexing, ranked search, BM25 ordering, delete/replace, read-only enforcement, concurrency, TermGenerator, prefixes, value-slot sorting…) passes **verbatim, unmodified**.
3. **sortable_serialise/unserialise:** byte-for-byte identical to Xapian (±Inf/NaN, negative zero, extremes); oracle hex vectors embedded in tests; the consumer's PHP-parity assertions pass too.
4. **Real end-to-end consumer:** a full copy of `ppos-searchd` with only its `replace` repointed here builds and passes **its entire test suite** under `CGO_ENABLED=0` — including Chinese product search (wildcards, prefix filters, value-slot ordering, pagination) and the unique-term upsert write pipeline.
5. **Query syntax:** Xapian QueryParser features implemented and unit-tested at AST level plus randomized fuzzing: boolean operators with precedence, lovehate `+`/`-`, quoted phrases, field prefixes, right truncation (`FLAG_WILDCARD`), glob `*`/`?`, fuzzy `~N`, CJK n-grams, stemming strategies (STEM_SOME prefers Z-stemmed database terms).
6. **Spelling, synonyms, ESet/facets, sharding:** covered by dedicated tests (`extras_test.go`, `eset_test.go`, `multidb_test.go`, `remote_test.go`). ESet uses Xapian's probabilistic expansion formula (default scheme `prob`, `expand_k=1`) and BO1; its weights for the test corpus match libxapian 2.2.1 exactly. Spelling suggestions were also compared with libxapian on a 21-word dictionary (18 queries, identical results). `ValueCountMatchSpy` counts value-slot facets for all matching documents.

### Parity audit against libxapian 2.2.1

The following differences were found and fixed while auditing against a locally
built libxapian 2.2.1 (Snowball/generated source included):

- **Score ordering:** equal-weight results are now ordered by docid **ascending** (Xapian's default `Enquire::ASCENDING`); previously they were descending.
- **Wildcard / fuzzy / `SYN` weighting:** these now use Xapian's `OP_SYNONYM` combined-term weighting (independence-estimated termfreq, summed per-document wdf, one BM25 weight per group) instead of summing per-term weights. Weights match libxapian.
- **Boolean semantics:** `foo NOT bar` is `AND_NOT`; unary `NOT` requires `FLAG_PURE_NOT` (otherwise it is a parse error); `-foo` alone means `foo` (love/hate rule); `+foo bar` builds `AND_MAYBE`; `AND_NOT`/`AND_MAYBE` contribute the right-hand weight (no 0.1 fudge).
- **Positional queries:** `NEAR/ADJ` windows are `N` terms plus slop and default to a 10-term window; positional operators accept multi-term chains; positions are distinct (Xapian's `NEAR`/`PHRASE` semantics); `ADJ` and `NEAR/2` are supported.
- **Query parsing:** implicit phrases from `. - / : \ @` punctuation; acronyms such as `U.S.A.`; digit infixes `3.14`; `AT&T`/`don't`/`C++`; `FLAG_PARTIAL` makes the final word a prefix wildcard (it does **not** tolerate trailing operators); field names are case-sensitive and only registered prefixes are consumed; unknown `field:word` is a phrase; `FLAG_NO_POSITIONS` degrades positional ops to AND; proper-noun stemming heuristic (`Running` vs `running`) implemented; fuzzy distances including fractional `foo~0.2`.
- **Tokenization:** TermGenerator word extraction rewritten to match Xapian (`email@example.com`, dotted acronyms, infixes, `+`/`#` suffixes, CJK n-grams with positioned unigrams and non-positioned bigrams, no stem for digit-initial tokens).
- **Spelling:** candidate filtering now uses Xapian's head/tail/bookend/trigram fragments, and single-character words are ignored. On a 5,000-word dictionary with 1,000 mutated/random queries, suggestions match libxapian on all 1,000.
- **Stemmer:** `Stem` language names are now case-sensitive (like Xapian) and `en-gb`/`en-us`/`english-us` aliases were removed.
- **ESet:** candidate collection now walks the RSet documents' term lists (`docterms` in the base segment) instead of scanning every term; weights match libxapian for `prob` and `bo1`.

**The QueryParser is now a line-by-line port of libxapian 2.2.1's parser** (the lemon-generated LALR tables plus a port of `main_lex_loop`/`parse_term`). It is regression-tested against the **665 official vectors** extracted from libxapian's own `tests/api_queryparser.cc` (query string → expected AST description or error): **665/665 match**, covering boolean operators and precedence, love/hate, NEAR/ADJ with `/N`, phrases, field prefixes, FLAG_PURE_NOT, STEM_ALL/STEM_ALL_Z, fuzzy `~N`, FLAG_BOOLEAN_ANY_CASE, CJK n-grams and the native leniency rules (unclosed brackets/quotes are closed implicitly; a syntax error re-parses without boolean features, so `a NEAR b c` degrades to a word list and a lone `-foo` means `foo`). The previous hand-written recursive-descent parser disagreed with libxapian on a dozen input classes (field prefixes dropped, leading wildcards matching everything, NEAR operands stemmed, …).

Verified numbers: 665/731 official QueryParser vectors, 59,258-word stemmer differential (0 mismatches), 52,529-value
`sortable_serialise` differential (0 mismatches), 5,000-word/1,000-query spelling
differential (0 mismatches), 105 query-parser/search cases against libxapian
(only the count-label text differs; hit sets and weights match), plus the
tokenizer cases in `tokenizer_test.go`.

### Performance audit

Microbenchmark on 10,000 documents × 12 terms (same corpus; libxapian 2.2.1
built with `-O2`, pure Go built with the normal toolchain).  The evaluator was
rewritten for this audit: postings lists are cached per handle, scoring uses
dense docid-indexed accumulators from a `sync.Pool`, the per-term BM25 factor
is computed once, top-K selection replaces the full sort, and positional queries
intersect document sets before looking up positions.  Commits now compact
automatically once the delta exceeds a quarter of the base (at least 1 MB), so a
served database never replays deltas.

| operation | libxapian | pure Go |
||---|---|---|
| index (10k docs, one commit) | 238 ms | 243 ms |
| open read-only | 0.055 ms | 0.6 ms |
| query `poker` (6,525 hits, top 10) | 0.14 ms | 0.10–0.14 ms |
| query `poker AND bloomed` | 0.21 ms | 0.16 ms |
| query `poker OR bloomed` | 0.20 ms | 0.20–0.31 ms |
| phrase `"rinks poker"` | 0.04 ms | 0.07–0.19 ms |
| wildcard `pok*` | 0.23 ms | 0.22 ms |
| ESet (10 relevant docs) | 0.059 ms | 0.03 ms |

Query latency is now in the same range as libxapian (single-term and AND are
faster, OR/phrase vary within a factor of ~2–3 on a noisy desktop; absolute
differences are tens of microseconds).  Before this audit the same queries took
2.7–34 ms.

Glass on-disk format equivalence (verified against libxapian 2.2.1 in this
audit): for randomised operation scripts — adds, replaces, deletes, values in
four slots, wdfs 0–40, positions, spelling, synonyms and metadata over
hundreds of commits — the databases written by `glass` and by libxapian have
**identical decoded content in all six tables** (every key and every
decompressed tag: posting-list chunks, termlists, position lists, value streams
including libxapian's chunk boundaries, spelling fragments, synonyms, metadata)
and identical version statistics, and libxapian's own reader produces the same
digest (documents, terms, positions, values, statistics) from either database.
Raw block bytes are not required to match: tag compression streams and block
packing are implementation details, and both databases pass `xapian-check`.  Twenty random
scripts that commit after every operation had identical decoded keys and tags;
twenty scripts that stage many operations per commit did too, except for
value-statistics bounds that libxapian leaves looser (its staged-replacement
path keeps a stale bound; both databases pass `xapian-check`, the Go bounds
are tighter and valid).  Scripts with multi-chunk posting lists (thousands of
entries, scattered deletes/replacements, whole chunks emptied, all postings
removed) match libxapian's decoded keys and tags after every commit.  The audit fixed
real defects this way: stale posting list continuation chunks (every database
past 2,000 documents was corrupted on its next commit), an endless loop in the
value-stream rebuild, overlapping value-stream chunks, a root-collapse bug in
the B-tree, a leaf-lookup bug with truncated branch separator keys (value
lookups missed entries once a slot's value stream spanned several chunks),
dropped wdf-0 terms, non-monotone statistics and the absence of commit
rollback; and staged documents now copy the caller's term/position slices and
values map (reusing one terms slice across AddDocument calls used to mix
documents' terms).

Glass write-path performance (50,000 documents × 8–28 terms with values, one
process, `-O1` libxapian vs pure Go, same machine; both benchmark programs
precompute their term/value labels and reuse per-document scratch, so the
figures measure the library, not the harness):

| operation | libxapian | pure Go |
|---|---|---|
| index, commit every 1,000 docs | 1.43 s / 25 MB | 1.13 s / 19 MB |
| index, commit every 100 docs | 3.24 s / 25 MB | 4.09 s / 20 MB |
| open 50k-document database | 0.1 ms | 0.1 ms |
| iterate 10 posting lists × 200 | 16 ms | 16 ms |
| read 2,000 documents + values × 200 | 630 ms | 160 ms |
| `OR` query, top 20 × 50 | 18.3 ms | 5.4 ms |

(Re-measured 2026-12 on the same machine and 50k-document database, run serially at low priority.)

The commit path now follows libxapian's incremental merge: only the chunks
containing changed documents are rewritten (chunks before and after keep their
bytes), the first chunk's termfreq/collectionfreq are updated in place, chunks
are flushed at libxapian's 2000-byte entry-data rule, and pure appends use the
`raw_append` shortcut (the old chunk's bytes are copied verbatim without being
decoded).  A posting list is no longer loaded whole: entries are streamed from
the old chunk to the new one, per-document term/position merges reuse scratch
buffers, the writer keeps a small bounded block cache (48 blocks; evicted
blocks are re-read from the file) instead of holding the whole table in
memory, and the deflate encoders live in a free list that survives garbage
collection.

With the same lean harness, batch-1000 indexing is now faster than libxapian
(0.96 s vs 1.27 s) and batch-100 indexing is within ~1.2× (2.18 s vs 1.78 s);
peak RSS is 20–24 MB against libxapian's 5–6 MB (a trivial Go process already
uses ~4 MB).  Measured with the original harness — which allocates a fresh
term slice and concatenates strings per document inside the timed loop — this
round's write-path changes took the Go backend from 1.72 s / 5.8 s and
64–127 MB to 1.16 s / 2.39 s and 20–24 MB.  Reading is at parity or faster;
the OR top-20 query is within ~10% (9.4 ms vs 8.7 ms).

#### Real-service comparison: `ppos-searchd`, cgo vs pure Go (2026-12)

A production consumer (a PHP search service ported to Go; Chinese product
search with wildcards, prefix filters, value-slot ordering, pagination and
one-commit-per-document upserts) was built twice from the same source with
only the dependency switched: once against [cgo-xapian](https://github.com/unphp/cgo-xapian)
(libxapian 2.2.1), once against this module.  Both read the **same glass
database files** (86,602 documents); every query's result ids, error and
`total` agree (596 real queries), and every database the Go build writes
passes libxapian's `xapian-check`.  All numbers are interleaved A/B runs on
one shared machine at low priority, so only the ratios are meaningful (the
cgo baseline itself moved between 2.7 s and 4.2 s during the session).

| workload | cgo (libxapian) | pure Go | ratio |
|---|---:|---:|---:|
| read, cold handle (596 queries × 3, new handle per query) | 0.42 s | 0.87 s | 2.0× |
| read, same with `GOGC=400` | 0.42 s | 0.68 s | 1.6× |
| read, warm handle (match only), p50 / p95 | 0.055 / 0.92 ms | 0.105 / 2.04 ms | 1.9× / 2.2× |
| write, 2,020 documents, open→commit→close each | 2.85 s | 3.96 s | 2.0× |
| HTTP `getSaleList`, serial, median of 10 real requests | 4.3–5.4 ms | 5.1–6.0 ms | 1.0–1.35× (≈1.3×) |
| HTTP, 4 concurrent clients, throughput | 1,153 req/s | 957 req/s | 0.85× |
| HTTP, 64 concurrent clients, throughput | 1,866 req/s | 1,579 req/s | 0.85× |
| resident RSS under load | 28–54 MB | 20–40 MB | 0.7× |

Serial HTTP latency moves within ±40 % from round to round on this machine,
which is wider than the difference between the two builds; the concurrent
figures (throughput of the best of two rounds) and the library-level
benchmarks (best of 5) are stable.  Both builds scale the same way from 1
to 64 concurrent clients (×8.0).  The pure-Go build makes **fewer** read and
write system calls than the cgo build (indexing: 124k reads / 35.5k writes
vs 143k / 34k); the remaining gap is allocation and garbage-collection work.

The measurement method behind these numbers is an operation-count
reconciliation against an instrumented libxapian (counters and timers
compiled into the library, the same 596 queries on both sides).  It found
that matching now performs the **same number of operations as libxapian**
(`AndPostList` helpers 79,446 / 398,145 / 103,333; `OrPostList::next` /
`skip_to` / `check` 59,795 / 137,565 / 18,125; leaf `next` / `skip_to`
108,073 / 623,788 — libxapian 79,446 / 398,145 / 103,333, 59,793 /
137,549 / 18,125, 108,073 / 623,788) and the same set of blocks is read
(533 postlist blocks).  Getting there fixed two porting mistakes that kept
results identical but did far more work: the OR tree was built from a
max-heap instead of libxapian's ascending term-frequency heap (a left-deep
chain 15 levels deep instead of a Huffman-shaped tree 4 levels deep), and the
block searches lacked `find_in_leaf`'s position hint.  It also found two
correctness bugs: a replaced document's old values were not removed when its
docid sorted right after a truncated branch key (the writer's find lacked
`GlassCursor::find_entry`'s step back to the previous leaf; `xapian-check`
reported 7 value-statistics errors), and under concurrent requests a cursor
recycled to the process-wide pool was released again by the match that had
registered it (now guarded by object generations; `TestConcurrentReadsMatches`).

Validation beyond benchmarks: a write soak rewrites the 2,020-document PPOS
corpus three times (one commit per document) while four reader threads keep
issuing the 596 real queries; libxapian's `xapian-check` is clean after every
pass, 26,981 concurrent reads completed with no error, and all 596 query
responses are identical across passes.  The in-repository
`TestWriteRewriteSoakWithConcurrentReads` runs the same pattern on a
deterministic 300-document corpus with `glass.Check` and libxapian's
`xapian-check` after each round (`-race` clean).  It found three concurrent
reader/writer gaps, all fixed: a match-time read error from a newer revision
is returned as `DatabaseModifiedError` (reopen and retry, as with libxapian)
instead of panicking; the stale-block check precedes the freelist check, so a
block freed by a newer revision is stale rather than corrupt; and the object
pool generations used by `EndMatch` are atomic.  Further soak stress found
three more: a branch-block cache was filled before the read succeeded, so a
failed stale read could leave a newer revision's block cached and a later
lookup parsed another block's contents as a branch; several database
statistics getters (`get_freqs`, `get_doclength`, `get_value_*`, ...)
swallowed read errors and returned zeros instead of `DatabaseModifiedError`;
and the free list published a freed block to the allocator within the same
revision (libxapian makes blocks freed in a revision available only after
the next commit).  All are fixed, with block-level validation as in
libxapian's `block_to_cursor`.  A reader that a writer overtakes by two
revisions can see a reclaimed block — libxapian itself throws
`DatabaseCorruptError: Expected block X to be level 1, not 0` when readers
are delayed (verified with `native_soak.cc`), so the soak test commits in
batches.  A full replay of the 596 real queries through the two services
(responses compared except the timing field) gave 0 mismatches — cgo
1.86 s, pure Go 2.25 s (1.21×).

Replication benchmark (50,000-document, ~70 MB master, loopback, median of
4 runs, repeated): full copy is in the same range for both implementations
(about 20–30 ms; run-to-run noise dominates); an incremental sync of two
changesets (2,050 new documents) takes about 7–9 ms with the native
client+server and 8–10 ms with the Go client+server (process startup
included).  The master takes no writer lock while copying, as libxapian, so
writers do not stall behind a copy; a commit during a copy is repaired by the
changeset chain.  Both directions stream: the master opens the changeset file
once, reads only its header and sends the rest from that fd, the replica
applies blocks straight from the network stream, and full-copy files are
streamed to disk as well.

### Remote protocol (Xapian wire compatible)

`ServeXapianWire`, `ServeXapianWireStdio` and `ListenXapianWire` implement the
**server** side of Xapian's remote protocol (version 47.0, the protocol of
`xapian-progsrv` / `xapian-tcpsrv`).  `OpenRemoteXapian`,
`OpenRemoteXapianWritable` and `OpenRemoteXapianProg` implement the **client**
side (`Xapian::RemoteDatabase`).  Queries sent over this protocol are evaluated
on the server and only the requested page is transferred, exactly as with
Xapian's own remote backend.  `xapian-remoteserver -xapian [-writable]` exposes a A writable server behaves like `xapian-tcpsrv`: every connection opens read-only, a write-access request upgrades only that connection's handle, and a second concurrent writer gets `DatabaseLockError` immediately (the writer lock is non-blocking).
database through it.

Verified against a locally built libxapian 2.2.1 in both directions:

- native `Xapian::Remote::open` (TCP and program/stdio) against the Go server:
  database statistics, `allterms`, `termlist`, `postlist`, position lists,
  documents and values, synonyms, paging, `MatchAll`, empty query, scale
  weight, value-range queries and the QueryParser all work; MSet weights and
  percentages are identical to a local search of the same data;
- the Go client against a native `xapian-tcpsrv`: statistics, term lists,
  posting lists, documents, synonyms and MSets (weights, bounds) are identical
  to what the native client receives from the same server.

The earlier `net/rpc` transport (`ServeRemote`, `OpenRemoteTCP`,
`OpenRemoteProg`) is still available for Go-to-Go use.

## Licence

This repository is licensed under the **GNU GPL, version 3 or later** (SPDX: `GPL-3.0-or-later`); see [LICENSE](LICENSE).

It contains Go ports of parts of libxapian 2.2.1 (GPL-2.0-or-later) and is therefore a derivative work, so it carries the GPL. Copyright of each component is listed in [NOTICE](NOTICE): libxapian, the Snowball English stemmer (BSD-3-Clause) and the OpenCC traditional→simplified table (Apache-2.0). Every source file names its origin (or that it is an original implementation) and its SPDX identifier in its header.

A program that compiles this library in and is distributed must be licensed as a whole under GPL-compatible terms; running it server-side without distributing binaries is not subject to this.

## Differences from the original Xapian ([cgo-xapian](https://github.com/unphp/cgo-xapian))

The original wraps libxapian 2.2.1, so it inherits everything that library
does.  This is the complete, current gap list.  "Verified" means checked by
differential tests against libxapian in this repository (see *Parity evidence*).

### Equivalent (verified)

- BM25 weights and result ordering for AND / OR / AND_NOT / XOR / FILTER /
  AND_MAYBE / SYNONYM / wildcard / fuzzy / phrase / NEAR / value sorting,
  including the docid tie-break and synonym-style combined weighting.
- QueryParser syntax and flags: boolean operators and precedence, love/hate
  `+`/`-`, quoted and implicit phrases, prefixes, wildcards, fuzzy distances,
  `FLAG_PARTIAL`, `FLAG_PURE_NOT`, `FLAG_NO_POSITIONS`,
  `FLAG_CJK_NGRAM` (n-gram indexing of Chinese/Japanese/Korean text — Xapian's
  own CJK strategy), stemming strategies and the proper-noun heuristic.
- TermGenerator word breaking, the English (`en`/`english`) Porter2 stemmer
  (59,258 words, 0 mismatches), `sortable_serialise` (52,529 values),
  spelling suggestions (5,000-word dictionary, 1,000 queries) and ESet weights
  (`prob` and `bo1`).
- Query latency is in the same range as libxapian; indexing speed and ESet
  are comparable (see *Performance audit*).
- The Xapian remote wire protocol, both as server and as client (see
  *Remote protocol*).

### Not implemented — the original can do it, this package cannot

1. **Non-English stemmers.**  libxapian ships 31 Snowball stemmers (arabic,
   armenian, basque, catalan, danish, dutch, english/en, estonian, finnish,
   french, german, greek, hindi, hungarian, indonesian, irish, italian,
   lithuanian, nepali, norwegian, porter, portuguese, romanian, russian,
   serbian, spanish, swedish, tamil, turkish, yiddish).  This package has
   **English only**; the other 30 language names return
   `InvalidArgumentError`.  This is the largest functional gap.  Plan: transpile
   the Snowball-generated sources to Go on a small Go runtime and verify each
   language with the same differential method used for English.
2. **On-disk format — glass implemented.**  The `glass` package implements
   libxapian's glass format (version 2016-03-14) in pure Go, both reading and
   writing.  `OpenGlass`/`Open` search a database created by libxapian with
   weights identical to libxapian's own search of it; `CreateGlass` /
   `OpenWritableGlass` create and update databases that libxapian 2.2.1 opens
   (`Xapian::Database`), that `xapian-check` reports as error-free, and whose
   search weights, positions, values, synonyms, spelling, metadata and stemmed
   terms round-trip through native Xapian.  Index maintenance follows
   GlassWritableDatabase (chunked posting lists, the document length list,
   prefix-compressed term lists, interpolative-coded positions, value streams
   and statistics, the spelling fragment table); commits are atomic (new
   blocks are written, the version file is renamed last) and the writer lock
   (`flintlock`) is held so Go and native writers never overlap.  Verified:
   12 revisions of random inserts/replaces/deletes on 2 KB blocks reproduce a
   reference model exactly and libxapian reads every revision.  The default
   `OpenWritable`/`Create` still write this package's own format (drop-in
   compatible with existing pure-Go databases); use the `*Glass` functions for
   glass.  `glass.Compact` and the `xapian-compact` command compact a
   database like libxapian's tool: every table is rebuilt by sequential
   insertion into a fresh revision-1 database with no free blocks and no
   superseded revisions (`-f`/`-ff` fill blocks maximally, `-b` sets the
   block size, `-k` keeps the UUID).  A database with seven revisions
   compacts to exactly the size native `xapian-compact` produces (49,265
   bytes) and `xapian-check` reports no errors; libxapian opens and searches
   it.  Single-file databases (`xapian-compact --single-file`) are supported
   too: `Open`/`OpenGlass` detect and open them read-only, as libxapian does
   (a single-file database cannot be opened writable there either), and
   `glass.Compact` with `CompactOptions{SingleFile: true}` or
   `xapian-compact -s` writes them (block 0 is the version block, then all
   tables with globally numbered blocks).  Verified: Go single-file output is
   the same size as native `xapian-compact -s` output (40,960 bytes for a
   six-document database, 57,344 bytes for the seven-revision one),
   `xapian-check` reports no errors, and libxapian reads identical documents,
   values and search weights from both.  A newly created
   database is immediately a valid empty revision-0 database: the version
   file and the eagerly created `postlist.glass`/`termlist.glass` files are
   written at creation, exactly as libxapian's `DB_CREATE` leaves it, so
   libxapian can open a database that has never been committed (verified with
   `xapian-check`).  Read-only handles check block
   revision numbers on access: a block reclaimed and rewritten by a newer
   revision is reported as `DatabaseModifiedError`, as libxapian's
   `throw_overwritten` does, so a search handle used while a writer commits
   does not silently read a stale mix; call `Reopen` and retry.  The
   replication master also takes no writer lock while sending a copy (as
   libxapian does); a commit that lands during a copy is repaired by the
   changeset chain, and a fresh copy is sent when a needed changeset is
   missing or the database is replaced.  A 50,000-document database built through
   successive commits (multi-level B-trees, value streams, posting-list and
   value chunks, plus an empty commit) passes `xapian-check`; that stress test
   exposed and fixed several write-cursor and B-tree branch-split bugs.
3. **Weighting schemes.**  Only Xapian's default BM25 (k1=1, k2=0, k3=1,
   b=0.5, min_normlen=0.5).  Missing: Bool, Trad, BM25+, BB2, LM, PL2, PL2+,
   DLH, DPH, IfB2, IneB2, InL2, Coord, Dice, TfIdf, and user-defined
   `Weight` subclasses; custom BM25 parameters are honoured only over the wire
   protocol (k1, b, min_normlen).
4. **Matcher.** `Enquire.GetMSet` on a local glass database runs a line-by-line port of libxapian's matcher (`backends/glass/glass_postlist.cc`, `glass_positionlist.cc`, `glass_values.cc`, `glass_valuelist.cc`, `glass_alltermslist.cc`, `glass_termlist.cc`, `backends/leafpostlist.cc`, `weight/weightinternal.cc`, `bm25weight.cc`, `boolweight.cc`, every `matcher/*.cc`, and the query-compilation half of `api/queryinternal.cc`): chunk cursors with `skip_to`, the PostList tree with its decay rules, `QueryOptimiser`, `ProtoMSet` with thresholds and the worst-result heap, and `EstimateOp`. It is checked against libxapian on 1028 differential vectors including the lower/estimated/upper bounds, on a 7-document database with a collapse key and a percentage cutoff, and on the real 86,602-document PPOS index (596 queries: ids, errors and estimates identical to the cgo build, 3.85× its time). Collapsing (`SetCollapseKey`, `Result.CollapseCount`, `GetUncollapsedMatchesEstimated`), match spies, match deciders (`SetMatchDecider`), key-maker sorting (`SetSortByKey`, `SetSortByKeyThenRelevance`, `SetSortByRelevanceThenKey`), time limits (`SetTimeLimit`), multi-database handles and the wire server all run on the port, as does the write side (`Inverter`, the chunk-at-a-time posting-list merge, the value-stream updater); `XAPIAN_LEGACY_EVALUATOR=1` selects the original set-based evaluator, which otherwise only serves this package's own on-disk format (a format libxapian does not have, so there is nothing to port). Implemented on both: percentage/weight cutoffs (`SetCutoff`), `SetCheckAtLeast`; `Result.Percent` follows libxapian's `convert_to_percent`. Not implemented: `set_docid_order` (ascending only), time limits, sorters/`KeyMaker` (only single-slot `SetSortByValue`), `MatchDecider`/`ValueSetMatchDecider`, `PostingSource`; the only match spy is `ValueCountMatchSpy`. `MSet.GetMatchesEstimated()` returns the exact match count rather than Xapian's estimate (2657 vs estimated 3000 for the same AND query); the bounds are exact too.
   no percent/weight thresholds, no `check_at_least`, no `set_docid_order`
   (only the default ascending), no time limit, no sorters/`KeyMaker`
   (only a single value-slot sort via `SetSortByValue`), no `MatchDecider` /
   `ValueSetMatchDecider` document filters, no `PostingSource`, and only
   `ValueCountMatchSpy` (other spies and spy serialisation are missing).
   `MSet.GetMatchesEstimated()` follows the ported matcher: exact when the
   match was not truncated (or `check_at_least` was satisfied), otherwise
   Xapian's estimate with its `round_estimate` — the same value libxapian
   returns for the same query and bounds.
5. **QueryParser / TermGenerator features.** Implemented: stop words via `SetStopper` with the three strategies of `SetStopperStrategy` (`StopNone`/`StopAll`/`StopStemmed`; `StopStemmed` is the default and follows libxapian: stop words vanish from free-text groups but stay in phrases, NEAR/ADJ and boolean operands, and an all-stop-word group is rolled back and kept); `AddValueRangeProcessor` with `NewStringValueRangeProcessor`/`NewNumberValueRangeProcessor`/`NewDateValueRangeProcessor` (`date:2020-01-01..2020-12-31`, `price:100..200`, open ends, `YYYYMMDD`/`DMY`/`MDY`, numbers sortable-serialised), combined with free text as a `FILTER`, with Xapian's normalisations (empty lower bound → `VALUE_LE`, inverted range → MatchNothing); the stop/date/string tables of the official vectors all pass. Implemented: boolean field prefixes `AddBooleanPrefix(field, prefix, exclusive)` (the value becomes `prefix+value` without stemming or lowercasing and acts as a FILTER; exclusive=true ORs filters of the same field and ANDs different fields, false ANDs them all; `-field:v` excludes, `+field:v` filters, quoted values may contain spaces), `FieldProcessor` (`AddPrefixProcessor` for free-text fields, `AddBooleanPrefixProcessor` for boolean fields; returns any `Query`, errors become `QueryParserError`), `RP_SUFFIX`/`RP_REPEATED` for range processors; official vectors now include range2/range4/fieldproc1/fieldproc3 (731 total, all pass). Not implemented: multi-word synonym groups, `Query`/`MSet` (de)serialisation outside the wire protocol, `reconstruct_text`.
   `RangeProcessor` (date/number ranges such as `date:2020-01-01..2020-12-31`),
   no `FieldProcessor`, no multi-word synonym groups
   (`FLAG_AUTO_MULTIWORD_SYNONYMS` expands single terms only), no
   `Query`/`MSet` (de)serialisation API other than the wire protocol, no
   `reconstruct_text`.
6. **Database / Document API surface.**  No `get_doclength_lower/upper_bound`,
   `get_unique_terms`, `get_wdfdocmax`, `has_positions`, `get_uuid`,
   `get/set_metadata`, value statistics (`get_value_freq` /
   `get_value_lower_bound` / `get_value_upper_bound`), document termlist /
   position iterators beyond `PositionList`, or writable transactions
   (`begin_transaction` / `commit_transaction` / `cancel_transaction`).
   `remove_posting` with positions and `Document::remove_term`-level edits are
   missing.
7. **Remote protocol.**  Server ignores `docid_order` other than the default,
   collapsing, thresholds, match spies, `KeyMaker` sorters, metadata,
   `reconstruct_text` and non-default BM25 k2/k3; the `net/rpc` transport is
   read-only and speaks a private protocol.  Wildcard/synonym weights returned
   by the Go server equal a local Xapian search, whereas Xapian's own server
   returns halved weights for wildcard queries.
8. **Replication (master → replica) — implemented.**  libxapian's
   replication protocol (version 1.0) and changeset format (version 4) are
   implemented in pure Go.  A writable glass database keeps changesets when
   `SetMaxChangesets` (Xapian's `XAPIAN_MAX_CHANGESETS`) is set;
   `glass.ServeReplication` / the `xapian-replicate-server` command serve
   them (full copy first, then incremental changesets, falling back to a copy
   when a replica is too far behind or belongs to another database);
   `glass.Replica` is the client, keeping two slots (`replica_0`/`replica_1`)
   and a `XAPIANDB` stub exactly like `Xapian::DatabaseReplica`.  Verified
   against libxapian 2.2.1 tools in both directions: the native
   `xapian-replicate` synchronises from a Go master (full copy and
   incremental changesets) and opens the result; the Go client synchronises
   from a native `xapian-replicate-server` master and applies native
   changesets.  The `xapian-replicate` daemon is implemented with the native tool's
   options and output (`-i` interval loop, `-r` reader-close time, `-t`
   timeout, `-o` one-shot, `-f` force-copy, `-q`/`-v`, `-m` master name):
   verbose output is byte-identical to the native tool and a daemon polled on
   an interval catches up with master revisions without intervention.  The
   client state machine matches libxapian: a new replica directory gets an
   empty live database and a stub; changesets are applied to the live slot in
   place (waiting the reader-close time between repeated applications in one
   conversation); a copy whose footer revision has not been reached takes the
   following changesets on the offline slot until it can go live; a copy
   whose received database has the wrong UUID sets need-copy-next; protocol
   and connection failures are retried by the daemon like
   `Xapian::NetworkError`.  `ReplicationInfo` is complete on both sides
   (changeset_count, fullcopy_count, changed): the client returns it from
   `Replica.Replicate`, the server from `ServeReplicationWithInfo` (the
   `DatabaseMaster` side), and differential runs against a native build give
   identical counts for full copies, incremental changesets, no-ops,
   fallback copies and UUID changes.  `glass.Replicator` is the library form.
   Single-file databases cannot be replication masters or replicas: libxapian
   sends per-table files, and it likewise treats a single-file database as
   read-only.
9. **Other backends.**  No in-memory or honey backend, no `WritableDatabase`
10. **Check tool — implemented.** `glass.Check` / `cmd/xapian-check` is the equivalent of native `xapian-check`: block-by-block B-tree invariants for all six tables plus cross-checks between postlist and termlist, positions and termlists, value streams and their statistics, and the version statistics against the document length table.
   over a remote for the `net/rpc` transport.

### Beyond Xapian (extensions, not in the original)

- Multi-database sharding (`NewDatabase`, `AddDatabase`) implemented in Go,
  read-only.
- Chinese/Japanese/Korean: Xapian has **no CJK stemmer** (Snowball covers no
  CJK language; `Stem("chinese")` is an error in libxapian too), so there is
  nothing to match — the n-gram strategy above is the equivalent behaviour.
- **Planned, not yet implemented: Chinese dictionary segmentation** as an
  optional `TermGenerator`/`QueryParser` mode (word tokens such as
  “怡宝 / 矿泉水 / 555ml” instead of n-grams).  It needs a segmentation
  dictionary, which is not available offline; it will be opt-in so that the
  default stays Xapian-compatible, and its index terms will not be
  interchangeable with n-gram indexes.

## Upgrade notes (2026-12: QueryParser now follows libxapian's grammar exactly)

If your code relied on the previous hand-written parser, these behaviour changes are deliberate (libxapian 2.2.1 is the reference):

- `FILTER`, `AND MAYBE` and `PHRASE` are not keywords (libxapian has none of them) and are treated as ordinary words; the positional operators are `NEAR` and `ADJ`.
- `NOT x` requires `FLAG_BOOLEAN|FLAG_PURE_NOT` and yields `(0 * <alldocuments>) AND_NOT x`; with only `FLAG_PURE_NOT`, `NOT` is a word; a missing operand gives `Syntax: <expression> NOT <expression>`.
- Unclosed brackets/quotes and stray `)`/`"` no longer fail (they are closed implicitly); a missing operand (`a AND`, `AND a`) still fails.
- After a syntax error the string is re-parsed without boolean features (native behaviour): `a NEAR b c` → `a OR near OR b OR c`; a lone `-foo` → `foo`.
- `STEM_SOME` always produces the `Z`-stemmed term (no fallback to the raw word, as in libxapian).
- Wildcard/fuzzy expansions with an empty prefix skip terms starting with an uppercase letter (`Z` stems, `X`-prefixed terms), and `FLAG_PARTIAL` expands to at most the 100 most frequent terms — as native; result sets may shrink accordingly.
- Leading wildcards (`*`, `title:*`) only apply with `FLAG_WILDCARD_MULTI`, and a bare `*` is MatchAll; previously they matched every term with odd weights.
- A field prefix now applies to a following bracket/quoted group: `title:(a OR b)`, `title:"a b"`.
- Equal-weight results are ordered by ascending docid; boolean (wdf 0) terms weigh 0.

## Known limitations

- **Extension:** `NewStem("chinese")` / `"zh"` is not a stemmer but a **Chinese text normaliser** — traditional→simplified (OpenCC 1.1.9 `TSCharacters`, 3,751 pairs), full-width ASCII→ASCII, ideographic space→space. TermGenerator applies it to the whole text before tokenising, QueryParser to the whole query string before lexing; no `Z` terms are generated. libxapian has no `Stem("chinese")`.

- ESet expansion now uses RSet document term lists (`docterms` in the base segment) and falls back to a full scan only for databases created before that file existed. There is no `ExpandDecider` hook yet.
- Spelling suggestions filter candidates with Xapian's fragment scheme but still compute edit distance over every fragment candidate (Xapian does the same per candidate); for very large dictionaries a query may read many candidates.
- `FlagAutoMultiwordSynonyms` is accepted but expands single terms only; true multi-word synonym groups are not implemented.
- Over the Xapian wire protocol the server ignores `docid_order` other than the default, collapsing, percent/weight thresholds, match spies, KeyMaker sorters (only value-slot sorting), metadata, `reconstruct_text` (returns empty) and non-default BM25 `k2`/`k3`.  Match spies on a remote `Enquire` only see the returned page.  Wildcard/synonym weights returned by the Go server equal a local Xapian search; Xapian's own remote server returns different (halved) weights for wildcard queries because its protocol does not carry the expanded terms' statistics.
- Multi-database composites are read-only and take a snapshot of shard docid ranges when built; keep shards open and rebuild the composite if shard layouts change.
- A read-only glass handle used while a writer is committing reports reclaimed blocks as `DatabaseModifiedError` (as libxapian does), but Go getters without an error result (`TermFrequency`, `AllTerms`, `Metadata`, `Spellings`, ...) cannot surface it and return their zero value; call `Reopen` and retry around concurrent writes when using those.
- Positional `remove_posting`, Xapian glass-format interoperability, and non-English stemmers remain unimplemented.  The `net/rpc` transport is read-only; writes over the wire need the Xapian protocol (`-xapian -writable`).
- Stemming covers English Porter2 only; other language codes return `InvalidArgumentError` like Xapian does for unknown languages.
- **Extension:** `NewStem("chinese")` / `"zh"` is not a stemmer but a **Chinese text normaliser** — traditional→simplified (OpenCC 1.1.9 `TSCharacters`, 3,751 pairs), full-width ASCII→ASCII, ideographic space→space. TermGenerator applies it to the whole text before tokenising, QueryParser to the whole query string before lexing; no `Z` terms are generated. libxapian has no `Stem("chinese")`.
- `NEAR`/`PHRASE` rely on positions written by TermGenerator; documents built purely from `AddTerm` carry no positions.
- `MSet.GetMatchesEstimated()` is libxapian's estimate (`EstimateOp` +
  `round_estimate`): exact for untruncated matches, otherwise rounded as
  Xapian does. `XAPIAN_LEGACY_EVALUATOR=1` switches `Enquire` back to the
  original set-based evaluator (the default only for this package's own
  on-disk format), which returns exact counts.
