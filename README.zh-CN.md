# go-xapian 中文说明文档

[English](README.md) | **简体中文**

基于 cgo 的 [Xapian](https://xapian.org) 全文检索库 Go 语言绑定。Xapian 是经过长期验证的概率型全文搜索库（BM25 风格排名、词干提取、拼写建议、CJK n-gram 支持）；本模块面向日常使用场景封装了它的核心能力：数据库管理、文档索引、查询解析与带权重的结果集。

- **状态**：v0.1 —— 在 Xapian 2.2.1（Debian trixie）+ Go 1.27.5（linux/amd64）上测试通过，单元测试与端到端 demo 全绿。
- **许可证**：GPL-2.0-or-later（见 [LICENSE](LICENSE)）。libxapian 自身采用 GPLv2+，调用其 C++ API 的绑定按上游惯例视为衍生作品（python-xapian、[0kaba0hub/go-xapian](https://github.com/0kaba0hub/go-xapian) 等同理）。闭源产品请先评估许可影响。

## 目录

- [为什么需要 C++ shim](#为什么需要-c-shim)
- [架构总览](#架构总览)
- [环境要求与构建](#环境要求与构建)
- [快速开始](#快速开始)
- [API 参考](#api-参考)
- [Xapian 2.x 与原 1.4 API 的差异（重要）](#xapian-2x-与原-14-api-的差异重要)
- [生命周期、并发与错误处理](#生命周期并发与错误处理)
- [已知限制与常见问题](#已知限制与常见问题)
- [未覆盖功能（路线图）](#未覆盖功能路线图)

## 为什么需要 C++ shim

Xapian **没有平面 C API**——`xapian.h` 只是一个纯 C++ 聚合头文件，而 cgo 无法直接调用 C++（名字重整、异常、模板、RAII）。因此所有语言绑定都必须经过一层 `extern "C"` 桥接：Python/PHP 等用 SWIG 生成，独立的 [0kaba0hub/go-xapian](https://github.com/0kaba0hub/go-xapian) 采用手写 shim。

本项目的做法一致但 API 按 Go 习惯重新设计：

- [`shim.cc`](shim.cc) / [`shim.h`](shim.h)：把 Xapian C++ 类的调用包成 C 函数；捕获 `Xapian::Error`/std 异常，转成**错误码（0 为成功）+ 线程本地错误消息**（`gx_last_error_type/msg`），绝不跨 `extern "C"` 边界抛异常。
- Go 侧各文件：不透明句柄 + `runtime.SetFinalizer` 兜底释放、惯用类型（`uint`/`string`/`float64`）、统一的 `error` 返回。

## 架构总览

```
┌────────────────────────────── go-xapian ──────────────────────────────┐
│                                                                        │
│  你的 Go 代码                                                          │
│      │  Database / Document / QueryParser / Enquire / MSet ...        │
│      ▼                                                                │
│  xapian.go · document.go · query.go · search.go · errors.go           │
│      │  cgo（不透明句柄 unsafe.Pointer；finalizer 调 Close）           │
│      ▼                                                                │
│  shim.h / shim.cc   extern "C"：异常→错误码+线程本地消息               │
│      │  C++ 调用                                                      │
├──────▼───────────────────────────────────────────────────────────────┤
│  libxapian.so.45（Xapian 2.2.1，动态链接；另需 libstdc++ ≥ GLIBCXX     │
│  _3.4.32，构建脚本已通过 rpath/LD_LIBRARY_PATH 指到本地工具链目录）      │
└──────────────────────────────────────────────────────────────────────┘
```

仓库文件分工：

| 文件 | 内容 |
|---|---|
| `shim.h` / `shim.cc` | C/C++ 桥接层（全部对 Xapian 的调用都收敛在这里） |
| `xapian.go` | `Database`：打开/创建、增删改文档、Commit、DocCount |
| `document.go` | `Document`：数据块、词项、布尔过滤词、值槽 |
| `query.go` | `QueryParser`/`Query`、`QueryOp` 与 `QueryParserFlag` 常量 |
| `search.go` | `Enquire`/`MSet`/`Result`：执行查询、取排名结果 |
| `errors.go` | `XapianError`、`ErrClosed`、`ErrReadOnly`、类型判断辅助 |
| `xapian_test.go` | 单元/集成测试（索引、检索、排名、删改、只读保护、并发） |
| `examples/basic/main.go` | 可运行的端到端示例（建库→索引→三类查询演示） |
| `build.sh` / `Makefile` | 构建入口（两者等价，任选其一） |

## 环境要求与构建

cgo 编译需要三样东西：与 libxapian ABI 匹配的 C++ 编译器、Xapian 头文件、libxapian 库本身。

### 方式 A：系统已装开发包（有 root，Debian/Ubuntu）

```sh
sudo apt install g++ libxapian-dev
SYSROOT=/usr XPREFIX=/usr GXX=/usr/bin/g++ ./build.sh test
```

注意版本配对：Xapian **2.x** 的运行时包叫 `libxapian45`（SONAME `.so.45`），1.4.x 叫 `libxapian30`，两者 ABI 互不兼容。本 shim 按 **2.2.1** 头文件编写。

### 方式 B：无 root 的用户级环境（本机现状）

本机没有系统编译器/开发包，整套工具链是以 deb/tar 包解包的方式组装在 `~/toolchains/` 下的（未动任何系统目录）：

| 路径 | 内容 |
|---|---|
| `~/toolchains/go` | Go 1.27.5 官方 tarball |
| `~/toolchains/root` | GCC-14 家族 + binutils 家族 + glibc 开发文件组成的 sysroot（`usr/bin/gcc-14`、`g++-14`、`as`、`ld`…） |
| `~/toolchains/xprefix` | Xapian 2.2.1 的 `libxapian-dev` + `libxapian45` 解包结果（头文件与 `.so`） |
| `~/toolchains/env.sh` | 手动编译时 source 的环境脚本（PATH/LD_LIBRARY_PATH/GOROOT 等） |

[build.sh](build.sh) 已把上述路径、`GOROOT` 隔离、`-B` 前端目录、`LD_LIBRARY_PATH`、rpath 全部固化，**正常情况直接 `./build.sh test` 即可**，无需任何手动设置。若要在别的机器复现，涉及的 Debian 包清单（均从 `deb.debian.org/debian/pool` 下载后 `dpkg-deb -x` 解包）：

- Xapian：`libxapian-dev_2.2.1-1`、`libxapian45_2.2.1-1`（amd64）；
- GCC 14：`gcc-14`、`cpp-14`、`gcc-14-base`、**`gcc-14-x86-64-linux-gnu`**、`g++-14`、**`g++-14-x86-64-linux-gnu`**、`libgcc-14-dev`、`libstdc++-14-dev`、`libstdc++6`、`libgcc-s1`（注意：`gcc-14`/`g++-14` 只是符号链接包，真正的驱动二进制在 `-x86-64-linux-gnu` Triplet 包里）；
- binutils：`binutils`、`binutils-common`、`binutils-x86-64-linux-gnu`、**`binutils-dev`（共享库 libbfd/libopcodes 在这里！）**、`libsframe1`、**`libbinutils`**、`libctf0`；
- 基础：`libc6-dev`、`linux-libc-dev`。

本机环境的三个特殊点（build.sh 已处理，排障时参考）：

1. 容器全局环境变量 `GOROOT=/data/opt/go` 指向一套旧的 go1.24 工具树，会与新版 go 命令混用报错——build.sh 强制 `GOROOT=~/toolchains/go` 隔离；
2. gcc 驱动默认在自己旁边找 `cc1`（C 前端），本机只有系统路径 `/usr/libexec/gcc/x86_64-linux-gnu/14/cc1` 一份，所以 CC 参数里加了 `-B/usr/libexec/gcc/x86_64-linux-gnu/14`；
3. Xapian 2.2.1 需要 `GLIBCXX_3.4.32+`，高于系统自带的 libstdc++——通过 CGO_LDFLAGS 的 `-rpath` 指向 sysroot 里解出的新版 `libstdc++.so.6`。

### 构建命令

```sh
./build.sh test     # 单元测试
./build.sh demo     # 运行 examples/basic 端到端示例
./build.sh vet      # go vet
./build.sh fmt      # gofmt
./build.sh all      # go build ./...
./build.sh shimcheck # 只对 shim.cc 做 C++ 语法检查（不动 Go）
```

有 GNU make 的机器上 `Makefile` 提供等价目标；两个入口读取相同的可覆盖变量：`SYSROOT`、`XPREFIX`、`GOBIN`、`GXX`。

## 快速开始

### 建库与索引

```go
package main

import (
    "log"
    "github.com/unphp/go-xapian"
)

func main() {
    // OpenWritable：可写句柄，库不存在时自动创建（Xapian 默认行为）
    db, err := xapian.OpenWritable("/var/lib/myapp/search.db")
    if err != nil {
        log.Fatal(err)
    }
    defer db.Close()

    doc, err := xapian.NewDocument()
    if err != nil {
        log.Fatal(err)
    }
    defer doc.Close()

    // 数据块：Xapian 视为不透明字节串，结构自定（JSON/protobuf/纯文本…）
    if err := doc.SetData(`{"id": 42, "title": "hello"}`); err != nil {
        log.Fatal(err)
    }
    // 词项：参与全文检索；wdfInc 为文档内频次增量，常规传 1
    if err := doc.AddTerm("golang", 1); err != nil {
        log.Fatal(err)
    }
    // 布尔过滤词：wdf=0，用于布尔查询与"按唯一键删文档"（如 "Q12345"）
    if err := doc.AddBooleanTerm("Q42"); err != nil {
        log.Fatal(err)
    }
    // 值槽：Xapian 2.x 中一律是字符串（数字请自行编码，见下文差异说明）
    if err := doc.AddValue(0, "42"); err != nil {
        log.Fatal(err)
    }

    id, err := db.AddDocument(doc)   // 返回分配的文档 ID（从 1 开始，0 无效）
    if err != nil {
        log.Fatal(err)
    }
    _ = id

    if err := db.Commit(); err != nil { // 交给其他进程/搜索前必须 Commit
        log.Fatal(err)
    }
}
```

### 检索

```go
rdb, err := xapian.Open("/var/lib/myapp/search.db")   // 只读句柄；库不存在会报错
if err != nil {
    log.Fatal(err)
}
defer rdb.Close()

qp, err := xapian.NewQueryParser()
if err != nil {
    log.Fatal(err)
}
defer qp.Close()
if err := qp.SetDatabase(rdb); err != nil { // 2.x 必须显式绑定数据库
    log.Fatal(err)
}

q, err := qp.Parse("golang AND NOT spam")   // 默认 FlagDefault=布尔+短语+正负号
if err != nil {
    log.Fatal(err)
}
defer q.Close()

enq, err := xapian.NewEnquire(rdb)
if err != nil {
    log.Fatal(err)
}
defer enq.Close()
if err := enq.SetQuery(q); err != nil {
    log.Fatal(err)
}
ms, err := enq.GetMSet(0, 10)               // 从第 0 条起取前 10，按相关度排序
if err != nil {
    log.Fatal(err)
}
defer ms.Close()

for i := 0; i < ms.Len(); i++ {
    r, err := ms.Item(i)                    // 轻量结果：DocID + Weight
    if err != nil {
        log.Fatal(err)
    }
    d, err := ms.Document(i)                // 完整文档副本（含数据块/值槽）
    if err != nil {
        log.Fatal(err)
    }
    data, _ := d.Data()
    println(r.DocID, r.Weight, data)
    d.Close()
}
```

### 更新与删除

```go
// 按 ID 替换整篇文档
_ = db.ReplaceDocument(docID, newDoc)

// 按 ID 删除（删不存在的 ID 不算错误，Xapian 语义）
_ = db.DeleteDocument(docID)

// 按唯一布尔词删除（要求该词恰好对应一篇文档，否则报错）
_ = db.DeleteDocumentByTerm("Q42")
```

## API 参考

### 包级

| 符号 | 说明 |
|---|---|
| `Version() string` | 返回所链接 Xapian 库版本串，如 `"2.2.1"` |
| `Open(path string) (*Database, error)` | 打开**已存在**的数据库（只读）；不存在则报错 |
| `OpenWritable(path string) (*Database, error)` | 可写句柄；库不存在时自动创建 |
| `Create(path string) (*Database, error)` | 严格新建；已存在则报错 |

### Database

| 方法 | 说明 |
|---|---|
| `Close()` | 释放句柄（可重复调用；也可依赖 finalizer） |
| `Writable() bool` | 句柄是否可写 |
| `DocCount() (uint, error)` | 当前文档数 |
| `GetDocument(docID uint) (*Document, error)` | 按 ID 取回文档（含数据块/值槽）；ID 无效或已删除时报错 |
| `Commit() error` | 将可写句柄的变更落盘 |
| `AddDocument(doc *Document) (uint, error)` | 索引文档，返回新 docID |
| `ReplaceDocument(docID uint, doc *Document) error` | 按 ID 整体替换 |
| `DeleteDocument(docID uint) error` | 按 ID 删除 |
| `DeleteDocumentByTerm(uniqueTerm string) error` | 按唯一布尔词删除 |

### Document

| 方法 | 说明 |
|---|---|
| `NewDocument() (*Document, error)` | 新建空文档 |
| `SetData(data string) error` / `Data() (string, error)` | 不透明数据块的写/读（二进制安全，UTF-8 原样往返） |
| `AddTerm(term string, wdfInc uint32) error` | 添加检索词项；常规 `wdfInc=1` |
| `AddBooleanTerm(term string) error` | 添加 wdf=0 的过滤词（重复添加无副作用） |
| `AddValue(slot ValueSlot, value string) error` | 写值槽；传空串即清除该槽 |
| `DocID() uint` | 文档来源 ID（本地新建未入库时为 0） |

`ValueSlot = uint32`；保留值 `BadValueSlot = 0xffffffff`。

### QueryParser / Query / 常量

| 方法/符号 | 说明 |
|---|---|
| `NewQueryParser() (*QueryParser, error)` | 默认配置的解析器 |
| `SetDatabase(db *Database) error` | 绑定数据库（依赖库特性的功能需要它） |
| `SetDefaultOp(op QueryOp) error` | 无显式操作符时的默认运算（Xapian 缺省为 OR） |
| `Parse(queryString string, flags ...QueryParserFlag) (*Query, error)` | 解析查询串；不传 flags 用 `FlagDefault` |
| `Query.Close()` | 释放查询句柄 |

`QueryOp`（与 `xapian/query.h` 数值一致）：`OpAnd=0`、`OpOr=1`、`OpAndNot=2`、`OpXor=3`、`OpAndMaybe=4`、`OpFilter=5`、`OpNear=6`、`OpPhrase=7`、`OpValueRange=8`、`OpScaleWeight=9`、`OpEliteSet=10`、`OpValueGe=11`、`OpValueLe=12`、`OpSynonym=13`、`OpWildcard=15`、`OpEditDistance=16`。

`QueryParserFlag`（与 `xapian/queryparser.h` 数值一致，可按位或组合）：

| 常量 | 值 | 用途 |
|---|---|---|
| `FlagBoolean` | 1 | AND / OR / AND NOT 语法 |
| `FlagPhrase` | 2 | `"引号短语"` |
| `FlagLovehate` | 4 | `+必含 -排除` 记号 |
| `FlagBooleanAnyCase` | 8 | 操作符大小写不敏感 |
| `FlagWildcard` | 16 | `*`/`?` 通配（另有 multi/single 细分位） |
| `FlagPureNot` | 32 | 允许以 NOT 开头 |
| `FlagPartial` | 64 | 容忍结尾残缺操作符 |
| `FlagSpellingCorrection` | 128 | 拼写纠正建议（需库侧配置） |
| `FlagSynonym` / `FlagAutoSynonyms` | 256 / 512 | 同义词扩展/无结果时自动尝试 |
| `FlagCjkNgram` | 2048 | 中日韩 n-gram（中文检索相关，见已知限制） |
| `FlagWildcardMulti` / `FlagWildcardSingle` | 8192 / 16384 | `*` 任意长 / `?` 单字符 |
| `FlagFuzzy` | 32768 | `~词` 模糊匹配（编辑距离 ≤2） |
| `FlagDefault` | 7 | Xapian 官方缺省 = Phrase\|Boolean\|Lovehate |

### Enquire / MSet / Result

| 方法 | 说明 |
|---|---|
| `NewEnquire(db *Database) (*Enquire, error)` | 创建检索器 |
| `SetQuery(q *Query) error` | 设置本次/后续查询 |
| `GetMSet(first, maxItems uint) (*MSet, error)` | 执行查询，返回从 `first` 起最多 `maxItems` 条的排名结果集 |
| `MSet.Len() int` | 结果条数 |
| `MSet.Item(i int) (Result, error)` | 第 i 条的轻量摘要：`Result{DocID uint; Weight float64}`（权重越大越相关）；越界返回 `ErrIndexOutOfRange` |
| `MSet.Document(i int) (*Document, error)` | 第 i 条的完整文档独立副本（调用方负责 Close/GC） |

### 错误

| 符号 | 说明 |
|---|---|
| `*XapianError{Type, Msg string}` | libxapian C++ 异常的包装；`Type` 为异常类名（如 `"DatabaseNotFoundError"`、`"InvalidArgumentError"`），`Msg` 为消息 |
| `IsTypeError(err error, subtype string) bool` | 判断错误类型是否等于指定子类名 |
| `ErrClosed` / `ErrReadOnly` | Go 侧哨兵错误：句柄已关闭 / 对只读句柄执行写操作 |

cgo 保证 shim 调用与紧随其后的 `lastError()` 读取处于同一 OS 线程，因此失败后**立即**检查返回值即可拿到准确错误。

## Xapian 2.x 与原 1.4 API 的差异（重要）

网上大量教程基于 1.4.x，移植时注意以下已核实差异（均读自 2.2.1 头文件）：

1. **值槽全部字符串化**：`add_numeric_value`/布尔值 API 已移除，统一为 `add_value(slot, string_view)`；读取 likewise 返回字符串。需要数值排序/分面时自行编码（例如定宽十进制）。
2. **QueryParser 无数据库构造参数**：1.4 的 `QueryParser(db, lang, flags)` 变成了默认构造 + `set_database()`。
3. **`parse_query` 按值返回 Query**：本绑定在 shim 内移动堆拷贝为可 Close 的 `*Query`。
4. **打开模式常量沿用 `constants.h`**：`DB_CREATE_OR_OPEN=0`、`DB_CREATE_OR_OVERWRITE=1`、`DB_CREATE=2`、`DB_OPEN=3`；本绑定映射为 `OpenWritable`（0）/`Create`（2）/`Open`（3，只读）。
5. **SONAME 换代**：2.x 运行时是 `libxapian.so.45`（Debian 包名 `libxapian45`），与 1.4 的 `.so.30` 不兼容，部署时务必配对。

本 shim 按 2.2.1 头文件签名编写；若要对接其他 Xapian 版本，shim.cc 可能需要小幅调整（Go 侧 API 不受影响）。

## 生命周期、并发与错误处理

- **释放**：所有句柄类型（`Database`/`Document`/`QueryParser`/`Query`/`Enquire`/`MSet`）都有幂等的 `Close()`；忘记调用时 runtime finalizer 会兜底，但显式 Close 更可控（资源确定性释放、便于排查泄漏）。
- **并发**：默认把每个句柄当作单 goroutine 使用；跨 goroutine 共享请自行加锁。Xapian 数据库对象本身支持多读，但本绑定未做内部同步。测试里的并发用例采用"每 goroutine 独立开只读句柄"的模式。
- **持久化**：可写句柄的变更需 `Commit()` 后才保证落盘并对外进程可见；Close 不承担隐式 Commit 的语义承诺，请显式调用。
- **错误传播**：shim 层所有失败路径都返回非零/NULL 并写入线程本地消息；Go 侧据此构造 `*XapianError` 或哨兵错误（`ErrClosed`/`ErrReadOnly`），可用 `errors.Is` / `IsTypeError` 判别。

## 已知限制与常见问题

- **中文检索**：解析侧有 `FlagCjkNgram`，但索引侧的 n-gram 分词配置（TermGenerator/stemmer 定制）尚未封装；当前对中文原文直接 `AddTerm` 只能整词匹配。需要真正的中文全文检索时请先提需求或自行扩展 shim。
- **短语查询**：`AddTerm` 不记录位置信息，`"quoted phrase"` 类查询结果不可靠；需要 `add_posting(term, pos)` 级支持（见路线图）。demo 中的短语行为未作保证。
- **链接告警**：构建时 ld 可能输出 `relocation in read-only section .go.func` / `creating DT_TEXTREL in a PIE`——这是 cgo 外部链接模式的常见良性告警，不影响功能与测试结果。
- **模块要求**：`go.mod` 声明 `go 1.23`+；构建脚本强制 `GOTOOLCHAIN=local`、`GOPROXY=off`（无第三方依赖，离线可复现）。若在其他机器运行，请保证 `SYSROOT/XPREFIX/GXX` 指向可用工具链。
- **值槽读取**：`Document` 目前只暴露写入与数据块读取；按槽取值/值迭代器尚未封装（路线图项），需要时可通过 `Database.GetDocument` + 后续版本的值 API 获取。

## 未覆盖功能（路线图）

以下 Xapian 能力尚未封装，shim 模式下每项都是局部增量扩展：

- ESet 结果集 / 分面聚合分组；
- 拼写建议 API（`get_spelling_suggestion` 等）与 `FlagSpellingCorrection` 的库侧配置；
- 位置索引（`add_posting`/`remove_posting`）与真正的短语搜索；
- 文档值槽读取与 ValueIterator/TermIterator 迭代；
- stemmer、stopper、weighting scheme 等检索配置的定制入口；
- 远程/分片数据库（chronicle）、聚类（cluster）模块。

欢迎按上述清单提 Issue/PR；扩展时请保持"shim 收敛 C++ 调用、Go 侧只做惯用封装"的分层约定。
