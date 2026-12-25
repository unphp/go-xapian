# go-xapian

English | [简体中文](README.zh-CN.md)

A Go binding for the [Xapian](https://xapian.org) search engine library,
built with cgo.  Xapian is a proven probabilistic full-text search library
(BM25-style ranking, stemming, spelling suggestions, CJK n-gram support);
this module exposes its everyday core to Go: databases, document indexing,
query parsing and ranked result sets.

- **Status:** v0.1 — tested against Xapian 2.2.1 (Debian trixie) with Go 1.27.
- **License:** GPL-2.0-or-later (see [LICENSE](LICENSE)) — libxapian's own
  license propagates to bindings that link its C++ API; this matches what the
  existing ecosystem bindings do (e.g. python-xapian, and the standalone
  [0kaba0hub/go-xapian](https://github.com/0kaba0hub/go-xapian) module).

## Why a C++ shim?

Xapian ships **no flat C API** — `xapian.h` is a pure C++ umbrella header, and
cgo cannot call C++ directly (name mangling, exceptions, templates).  Every
language binding therefore wraps the C++ classes in a small `extern "C"`
layer.  Here that layer is [`shim.cc`](shim.cc)/[`shim.h`](shim.h): it converts
Xapian C++ exceptions into error codes plus a thread-local message, and hands
opaque handles to the Go side ([`xapian.go`](xapian.go) & friends), which adds
finalizers, idiomatic types and `error` returns.

## Requirements & reproducing the build environment

cgo needs: a C++ compiler matching libxapian's ABI, Xapian headers, and
libxapian itself.  On a Debian/Ubuntu box with root this is just
`apt install g++ libxapian-dev`; on a **rootless** machine everything can be
assembled user-locally (this is exactly what was done here — no system
packages were touched):

1. Go toolchain tarball → `~/toolchains/go` (go.dev/dl).
2. `libxapian-dev` + matching runtime (`libxapian45` for Xapian 2.x,
   `libxapian30` for 1.4.x) debs from the Debian pool → extracted to a prefix
   with `dpkg-deb -x`.
3. GCC 14 family debs (`gcc-14`, `cpp-14`, `gcc-14-base`, `g++-14`,
   `g++-14-x86-64-linux-gnu`, `libgcc-14-dev`, `libstdc++-14-dev`,
   `libstdc++6`, `libgcc-s1`) + binutils family (`binutils`,
   `binutils-common`, `binutils-x86-64-linux-gnu`, `binutils-dev` — the shared
   `libbfd-*`/`libopcodes-*` live here!, `libsframe1`, `libbinutils`,
   `libctf0`) + `libc6-dev`, `linux-libc-dev`, all extracted into one sysroot.
4. Symlink host glibc runtime libs (`libm.so.6`, …) and `/lib64/ld-linux-…`
   into the sysroot so the relocated linker finds them; bundle a newer
   `libstdc++.so.6` than the distro base image may carry (Xapian 2.x needs
   GLIBCXX_3.4.32+).

On this machine everything above already lives under `~/toolchains/` with an
environment helper at `~/toolchains/env.sh`.

## Build & test

```sh
./build.sh test     # unit tests (index, search, ranking, delete/replace, errors)
./build.sh demo     # runnable end-to-end example in examples/basic
./build.sh vet|fmt|all|shimcheck
```

A `Makefile` with equivalent targets is provided for machines that have GNU
make.  Both read the same overridable variables (`SYSROOT`, `XPREFIX`, `GXX`)
so a system-wide toolchain install works by changing three values:

```sh
SYSROOT=/usr XPREFIX=/usr GXX=/usr/bin/g++ ./build.sh test
```

## Usage sketch

```go
db, err := xapian.OpenWritable("/var/lib/myapp/search.db") // creates if missing
doc, _ := xapian.NewDocument()
doc.SetData(`{"id": 42}`)                 // opaque blob (JSON/protobuf/…)
doc.AddTerm("golang", 1)                  // indexed term (+wdf)
doc.AddBooleanTerm("Q42")                // wdf-0 filter / unique key
doc.AddValue(0, "42")                    // value slot — strings in Xapian 2.x!
id, _ := db.AddDocument(doc)
db.Commit()

rdb, _ := xapian.Open("/var/lib/myapp/search.db")   // read-only handle
qp, _ := xapian.NewQueryParser()
qp.SetDatabase(rdb)
q, _ := qp.Parse("golang AND NOT spam")             // FlagDefault incl. BOOLEAN
enq, _ := xapian.NewEnquire(rdb)
enq.SetQuery(q)
ms, _ := enq.GetMSet(0, 10)                         // top 10 by relevance
for i := 0; i < ms.Len(); i++ {
    r, _ := ms.Item(i)                              // DocID + weight
    d, _ := ms.Document(i)                          // full doc copy (data/values)
}
```

Handles (`Database`, `Document`, `QueryParser`, `Query`, `Enquire`, `MSet`)
are released by explicit `Close()` **or** automatically via runtime finalizers;
treat each handle as single-goroutine unless you add locking.  Closures of a
writable database do not implicitly commit — call `Commit()`.

## Xapian 2.x notes (differences from the widely documented 1.4 API)

- **Values are strings now.**  There is no `add_numeric_value`/boolean-value
  API; a single `AddValue(slot, string)` covers everything (`get_value` returns
  a string too).  Encode numbers yourself if you need them for sorting/facets.
- **QueryParser has no database constructor argument** — construct with
  `NewQueryParser()` then call `SetDatabase(db)`.
- `parse_query` returns the Query **by value**; this binding heap-copies it
  into a closable `*Query`.
- Open modes mirror `constants.h`: read-only handles fail on missing DBs,
  writable ones create-or-open by default (`Create()` gives strict-create).

## Not yet wrapped (roadmap)

ESet result sets / facet grouping, spelling suggestions API, positional
postings & true phrase indexing (`add_posting`), value iteration/getters,
term/value iterators on documents, stemming & stopper configuration, remote
(chronicle/sharded) databases, clustering.  The shim pattern makes each of
these a localized addition.
