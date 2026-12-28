# go-xapian 使用说明（业务项目集成指南）

本文面向准备在业务项目中使用 go-xapian 的开发者，按“建库 → 写入 → 查询 → 结果处理 → 运维”的顺序介绍全部公开 API 的用法，并为每一类能力配上可直接运行的示例。示例基于当前仓库的 Xapian API 2.2.1 兼容版本（Go ≥ 1.23，纯 Go、零 cgo、零第三方依赖）。

> 其他文档：[README.zh-CN.md](README.zh-CN.md)（项目概览、与 libxapian 的等价性验证、性能）、`go doc github.com/unphp/go-xapian`（API 注释原文，中英双语）、`go doc github.com/unphp/go-xapian/glass`（底层 glass 包）。本文中的“原生 Xapian”指 libxapian 2.2.1。

## 目录

1. [五分钟上手](#1-五分钟上手)
2. [格式选择与打开数据库](#2-格式选择与打开数据库)
3. [写入：文档、词项、值与 TermGenerator](#3-写入文档词项值与-termgenerator)
4. [查询字符串：QueryParser](#4-查询字符串queryparser)
5. [检索：Enquire 与 MSet](#5-检索enquire-与-mset)
6. [分面统计：ValueCountMatchSpy](#6-分面统计valuecountmatchspy)
7. [拼写纠正与同义词](#7-拼写纠正与同义词)
8. [查询扩展：RSet 与 ESet](#8-查询扩展rset-与-eset)
9. [多库（分片）检索](#9-多库分片检索)
10. [远程数据库](#10-远程数据库)
11. [复制（主从同步）](#11-复制主从同步)
12. [运维工具：check / compact / 元数据](#12-运维工具check--compact--元数据)
13. [错误处理](#13-错误处理)
14. [并发、生命周期与性能建议](#14-并发生命周期与性能建议)
15. [完整业务案例：商品搜索](#15-完整业务案例商品搜索)
16. [API 速查表](#16-api-速查表)
17. [已知限制与注意事项](#17-已知限制与注意事项)

---

## 1. 五分钟上手

### 1.1 引入模块

```bash
go get github.com/unphp/go-xapian@latest
# 或在业务项目的 go.mod 里用本地目录替换：
#   require github.com/unphp/go-xapian v0.0.0
#   replace github.com/unphp/go-xapian => /path/to/go-xapian
```

`go-xapian` 以 **GPL-3.0-or-later** 发布；将它链接进对外分发的二进制时请遵守 GPL 兼容要求（仅服务端使用不触发分发），详见仓库根目录 `LICENSE`、`NOTICE`。

### 1.2 第一个完整程序

下面程序用 glass 格式建库、索引 3 篇文档，再用只读句柄打开并执行一次查询。

```go
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/unphp/go-xapian"
)

func main() {
	dir, err := os.MkdirTemp("", "go-xapian-quickstart-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dbPath := filepath.Join(dir, "demo.glass")

	// ---------- 写库：创建或打开 glass 库（同一时间只能有一个写者） ----------
	wdb, err := xapian.OpenWritableGlass(dbPath)
	if err != nil {
		log.Fatal(err)
	}
	stem, err := xapian.NewStem("english")
	if err != nil {
		log.Fatal(err)
	}
	defer stem.Close()

	for _, p := range []struct{ title, body string }{
		{"Go 语言 Xapian 入门", "用纯 Go 实现全文检索，支持 BM25 加权"},
		{"Xapian 架构概览", "BM25 加权、词干提取与拼写建议"},
		{"嵌入式搜索引擎的取舍", "单二进制、零 cgo 的部署方式"},
	} {
		doc, err := xapian.NewDocument()
		if err != nil {
			log.Fatal(err)
		}
		tg, err := xapian.NewTermGenerator()
		if err != nil {
			log.Fatal(err)
		}
		if err := tg.SetStemmer(stem); err != nil {
			log.Fatal(err)
		}
		if err := tg.SetDocument(doc); err != nil {
			log.Fatal(err)
		}
		if err := tg.IndexText(p.title+" "+p.body, 1); err != nil {
			log.Fatal(err)
		}
		if err := doc.SetData(p.title); err != nil {
			log.Fatal(err)
		}
		if err := doc.AddValue(0, p.title); err != nil { // slot 0：标题（业务自定义）
			log.Fatal(err)
		}
		id, err := wdb.AddDocument(doc)
		if err != nil {
			log.Fatal(err)
		}
		tg.Close()
		doc.Close()
		fmt.Printf("indexed docid=%d: %s\n", id, p.title)
	}
	if err := wdb.Commit(); err != nil { // 不 Commit 的数据不会落盘
		log.Fatal(err)
	}
	wdb.Close() // 释放写者锁

	// ---------- 读库：独立只读句柄（与写句柄可以分属不同进程） ----------
	rdb, err := xapian.OpenGlass(dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer rdb.Close()

	qp, err := xapian.NewQueryParser()
	if err != nil {
		log.Fatal(err)
	}
	defer qp.Close()
	if err := qp.SetDatabase(rdb); err != nil {
		log.Fatal(err)
	}
	if err := qp.SetStemmer(stem); err != nil {
		log.Fatal(err)
	}
	q, err := qp.Parse("xapian BM25")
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
	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		log.Fatal(err)
	}
	defer ms.Close()

	fmt.Printf("matches ~ %d, returned %d\n", ms.GetMatchesEstimated(), ms.Len())
	for i := 0; i < ms.Len(); i++ {
		r, err := ms.Item(i)
		if err != nil {
			log.Fatal(err)
		}
		d, err := ms.Document(i)
		if err != nil {
			log.Fatal(err)
		}
		data, _ := d.Data()
		title, _ := d.Value(0)
		d.Close()
		fmt.Printf("#%d docid=%d weight=%.4f title=%q data=%q\n", i+1, r.DocID, r.Weight, title, data)
	}
}
```

运行结果示例（权重取决于语料）：

```text
indexed docid=1: Go 语言 Xapian 入门
indexed docid=2: Xapian 架构概览
indexed docid=3: 嵌入式搜索引擎的取舍
matches ~ 2, returned 2
#1 docid=2 weight=0.5597 title="Xapian 架构概览" data="Xapian 架构概览"
#2 docid=1 weight=0.4664 title="Go 语言 Xapian 入门" data="Go 语言 Xapian 入门"
```

要点：

- **写句柄**：`OpenWritableGlass` 打开（不存在则创建）glass 库；写操作集中在同一个句柄/同一个 goroutine，批量写完调用 `Commit()`，最后 `Close()` 释放写锁。`Close()` **不会**隐式提交未提交的数据。
- **读句柄**：`OpenGlass` 以只读方式打开同一个库；读句柄之间、以及读句柄与写进程之间可以并发。其他进程提交后，读句柄需要 `Reopen()` 才能看到新修订（见 §14）。
- **查询**：`NewQueryParser` 解析查询串得到 `*Query`；`NewEnquire(db)` 绑定数据库；`SetQuery` 后 `GetMSet(first, maxItems)` 取结果页；`MSet.Item(i)` 返回 `Result`（docid、权重、百分比、折叠计数），`MSet.Document(i)` 按需取文档（`Data()`、`Value(slot)`）。
- 对象生命周期：`Document`、`QueryParser`、`Enquire`、`MSet`、`Query`、`ESet`、`Stem`、`TermGenerator` 都有 `Close()`，关闭后调用会得到 `ErrClosed`（或读取接口返回空值）；建议 `defer` 关闭。`Database.Close()` 释放写锁等资源；只读句柄不关闭也能被 GC 回收，但显式关闭更稳妥。

---

## 2. 格式选择与打开数据库

### 2.1 两种磁盘格式

| 格式 | 创建/写入 | 只读打开 | 兼容 libxapian | 说明 |
|---|---|---|---|---|
| **glass**（推荐） | `CreateGlass` / `OpenWritableGlass` | `OpenGlass`，`Open` 也可自动识别 | ✅ 原生 `Xapian::Database` / `xapian-check` 可读写 | 与 libxapian 2.2.1 的 glass 格式互操作；支持完整匹配器能力（KeyMaker、MatchDecider 等）、复制、单文件、xapian-compact |
| 本包自有格式 | `Create` / `OpenWritable` | `Open` | ❌ | 旧版 go-xapian 的磁盘格式；仅用于兼容旧部署，不建议新项目使用 |

> **建议**：新业务项目统一使用 glass。下面除特别说明外，示例均使用 glass。

同一个目录不要混用两种格式；不要在已经是自有格式的目录上调用 `*Glass`（反之亦然）。单文件 glass 库（`xapian-compact -s` 生成）**只能只读打开**，写入函数会返回 `DatabaseLockError`。

### 2.2 打开、创建与关闭方法明细

| 方法 | 行为 | 错误/注意 |
|---|---|---|
| `Create(path)` | 创建**自有格式**库并返回可写句柄；数据库已存在则失败 | 已存在返回 `DatabaseExistsError` |
| `OpenWritable(path)` | 打开或创建**自有格式**库并返回可写句柄 | 目标是 glass 库时返回 `DatabaseLockError`（glass 必须用 `OpenWritableGlass`/`CreateGlass`） |
| `Open(path)` | 以只读方式打开已有库；自动识别自有格式与 glass（含单文件） | 不存在返回 `DatabaseNotFoundError` |
| `CreateGlass(path)` | 打开或创建 glass 库并返回可写句柄 | 不存在则创建；**已存在则打开它，不会清空**。与 `OpenWritableGlass` 的实现等价 |
| `OpenWritableGlass(path)` | 打开或创建 glass 库并返回可写句柄 | 同上；单文件 glass 库返回 `DatabaseLockError` |
| `OpenGlass(path)` | 以只读方式打开 glass 库（强调必须是 glass） | 非 glass 返回 `DatabaseNotFoundError`/`DatabaseFormatError` |
| `NewDatabase()` | 返回空的多库只读句柄，配合 `AddDatabase` 使用（见 §9） | 没有分片时 `NumShards()==0` |
| `Close()` | 释放句柄；对可写句柄释放写者锁；重复调用无操作 | 不提交未 `Commit` 的数据 |
| `Commit()` | 把当前写句柄暂存的变更原子提交为一个新修订并落盘 | 只对可写句柄；只读句柄返回 `ErrReadOnly` |
| `Writable()` | 当前句柄是否可写（已关闭返回 false） | — |
| `Glass()` | 是否为 glass 库句柄 | `Open`/`OpenGlass`（只读 glass）、`CreateGlass`/`OpenWritableGlass`（可写 glass）为 true；自有格式（`Create`/`OpenWritable`）为 false |
| `UUID()` | glass 库的 UUID（`xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx`） | 自有格式/多库返回 `""` |
| `Reopen()` | 只读句柄重新读取数据库，看到其他进程的新提交；返回数据库是否发生变化 | 可写句柄本身始终是最新视图；网络/多库句柄可能不支持 |
| `SetAutoCompactThreshold(deltaBytes)` | 设置自有格式库提交时触发基础段重写的数据量阈值（字节） | 只支持自有格式单库；glass/远程返回 `InvalidOperationError`。默认自适应（基础段/4，至少 1MB，上限 64MB）；一般无需调整 |
| `SetMaxChangesets(n)` | 设置写句柄后续提交保留最近 n 个变更集文件，供复制增量同步 | 仅可写 glass 库；只读/自有格式返回错误。默认 0（不保留） |

示例：创建、提交、关闭，再用只读句柄打开：

```go
// 写：创建/打开 glass 库
wdb, err := xapian.OpenWritableGlass("/data/xapian/shop")
if err != nil {
	return err
}
defer wdb.Close()

// ... AddDocument / ReplaceDocument / DeleteDocument ...

if err := wdb.Commit(); err != nil {
	return err
}
wdb.Close() // 及时释放写者锁，便于其它进程打开写句柄

// 读：只读句柄可以在写进程存在时同时打开
rdb, err := xapian.OpenGlass("/data/xapian/shop")
if err != nil {
	return err
}
defer rdb.Close()
fmt.Println(rdb.Glass(), rdb.UUID(), rdb.Writable()) // true <uuid> false
```

**写锁**：一个 glass 库在同一时刻只允许一个写者（跨进程也生效）。第二个写者打开可写句柄会立即返回 `DatabaseLockError`（不阻塞等待）。读句柄不受写者影响。设计写入服务时，请用一个专门的写入者（进程/goroutine）负责写，其他服务只读。

**打开后数据库变化**：只读句柄打开期间若有其他进程提交，它可能继续看到旧修订；需要最新结果时调用 `Reopen()`。读取期间若遇到 `DatabaseModifiedError`，也请 `Reopen()` 后重试（见 §13）。

---

## 3. 写入：文档、词项、值与 TermGenerator

### 3.1 一次写入流程

索引一篇文档通常分四步：

1. `NewDocument()` 创建空文档；
2. 写入 **原始数据**（`SetData`）、**值槽**（`AddValue`）、**过滤词项**（`AddBooleanTerm`）；
3. 用 `TermGenerator` 从文本生成可检索词项（也可以手动 `AddTerm`）；
4. `db.AddDocument(doc)` 或 `db.ReplaceDocument*/ByTerm` 提交到数据库，最后 `Commit()`。

```go
doc, err := xapian.NewDocument()
if err != nil {
	return err
}
defer doc.Close()

// 1) 数据块：Xapian 不解释内容，业务通常存 JSON
if err := doc.SetData(`{"id":"SKU-1001","title":"机械键盘","price":299.0}`); err != nil {
	return err
}

// 2) 值槽：slot 0 分类、slot 1 品牌、slot 2 价格（SortableSerialise 编码）、slot 3 上架日期
if err := doc.AddValue(0, "外设"); err != nil {
	return err
}
if err := doc.AddValue(1, "Keychron"); err != nil {
	return err
}
price, err := xapian.SortableSerialise(299.0)
if err != nil {
	return err
}
if err := doc.AddValue(2, string(price)); err != nil {
	return err
}
if err := doc.AddValue(3, "20261120"); err != nil { // 日期统一 YYYYMMDD
	return err
}

// 3) 过滤词项：wdf=0，不参与权重，只作为布尔过滤/唯一键
if err := doc.AddBooleanTerm("QSKU-1001"); err != nil { // 唯一键，用于 upsert
	return err
}
if err := doc.AddBooleanTerm("XCAT外设"); err != nil {
	return err
}
if err := doc.AddBooleanTerm("XBRANDKeychron"); err != nil {
	return err
}

// 4) 全文词项：由 TermGenerator 生成（见 §3.3）
stem, err := xapian.NewStem("chinese")
if err != nil {
	return err
}
defer stem.Close()
tg, err := xapian.NewTermGenerator()
if err != nil {
	return err
}
defer tg.Close()
if err := tg.SetStemmer(stem); err != nil {
	return err
}
if err := tg.SetFlags(xapian.TermGeneratorCjkNgram); err != nil {
	return err
}
if err := tg.SetDocument(doc); err != nil {
	return err
}
if err := tg.IndexTextWithPrefix("机械键盘 青轴 87 键", 1, "T"); err != nil { // 标题字段
	return err
}
if err := tg.IndexText("机械键盘 青轴 87 键 适合办公与游戏", 1); err != nil { // 正文（默认字段）
	return err
}

// 5) 写入数据库（ReplaceDocumentByTerm 实现按 QSKU-1001 upsert）
id, err := db.ReplaceDocumentByTerm("QSKU-1001", doc)
if err != nil {
	return err
}
_ = id
```

### 3.2 Document 的全部方法

| 方法 | 说明 |
|---|---|
| `NewDocument() (*Document, error)` | 创建空文档。`Document` 持有词项、值槽、数据；未写入数据库前 `DocID()==0` |
| `SetData(data string) error` | 设置不透明数据块（JSON、序列化二进制等）；UTF-8 文本可原样往返。写入数据库后，`MSet.Document(i).Data()` 按需读取 |
| `Data() (string, error)` | 读取数据块；未设置返回 `""`。对来自数据库的文档，首次调用时才从库中读取 |
| `AddTerm(term string, wdfInc uint32) error` | 手动添加全文词项（会累加 wdf）。**不做小写化/词干化**：由调用方负责约定；空词项返回 `InvalidArgumentError`。glass 中词项通常不超过 245 字节 |
| `AddBooleanTerm(term string) error` | 添加 wdf=0 的过滤词项（不贡献权重）。重复添加同一词项是 no-op；可作为布尔过滤条件或唯一键。`PostList(term)` 中可见（wdf 为 0） |
| `AddValue(slot ValueSlot, value string) error` | 保存值槽；值为 `""` 表示清除该槽位；`BadValueSlot`（0xffffffff）非法。值槽在 Xapian 2.x 中是任意字符串 |
| `Value(slot ValueSlot) (string, error)` | 读取值槽原始字符串；未设置返回 `""` 且不报错。对来自数据库的文档按需读取 |
| `ValuesCount() uint32` | 实际已设置的值槽数量（只设置 slot 3 时为 1） |
| `DocID() uint` | 文档在数据库中的 id；本地新建尚未入库时为 0；从结果集取出的文档带实际 id |
| `Close()` | 关闭文档句柄；之后调用其它方法返回 `ErrClosed`（`DocID` 返回 0）。`AddDocument`/`ReplaceDocument` 在入库时复制快照，入库后可以关闭文档 |

**词项约定**：

- 全文检索的全文词项默认由 `TermGenerator` 生成，**小写**；手动 `AddTerm` 时请保持同样的约定，并且查询侧也要生成同样的形式（通常通过 QueryParser + 同一个词干器）。
- 字段词项通过 `TermGenerator.IndexTextWithPrefix` 加前缀（如 `T`），查询侧用 `QueryParser.AddPrefix("title", "T")` 对应。
- 布尔过滤词项**保留大小写、不做词干化**；索引时直接写入 `XBOOLEAN` 前缀+原始值，查询值必须同样大小写。
- 唯一键：`AddBooleanTerm("Q"+id)` 配合 `ReplaceDocumentByTerm`/`DeleteDocumentByTerm` 使用。唯一键词项引入的额外时间/空间开销很小，但要求**一个键只对应一个文档**。

### 3.3 TermGenerator 的全部方法

`TermGenerator` 负责把自然语言文本分词成词项（小写化、位置、词干、拼写词典），是 QueryParser 的索引侧对应物。

| 方法 | 说明 |
|---|---|
| `NewTermGenerator() (*TermGenerator, error)` | 创建生成器；使用前必须调用 `SetDocument` |
| `SetDocument(d *Document) error` | 绑定目标文档；后续 `IndexText*` 向该文档添加词项 |
| `SetStemmer(s *Stem) error` | 绑定词干器（仅 `english`/`en`、`chinese`/`zh`、`none` 可用，见 §3.4）。普通文本会同时生成原词项与 `Z` 开头的词干词项（中文词干器除外） |
| `SetFlags(flags TermGeneratorFlag) error` | 设置标志（**覆盖**而非累加，需要组合时用按位或）：`TermGeneratorSpelling`（把未加前缀的词加入拼写词典，需同时 `SetDatabase`）、`TermGeneratorCjkNgram`（CJK 拆成单字+二元组）。默认 0 |
| `SetDatabase(db *Database) error` | 绑定可写数据库，供 `TermGeneratorSpelling` 使用；未绑定时启用拼写标志会在 `IndexText` 返回 `InvalidOperationError` |
| `IndexText(text string, wdfInc uint32) error` | 分词并把词项加入文档；`wdfInc` 通常传 1。会按 `SetStemmer` 生成词干词项、按标志处理 CJK/拼写。空文本是合法的（不添加词项） |
| `IndexTextWithPrefix(text string, wdfInc uint32, prefix string) error` | 同 `IndexText`，但给每个词项加 `prefix`，用于标题/作者等字段；查询侧用 `QueryParser.AddPrefix` 配同一前缀 |
| `Close()` | 关闭生成器；之后调用返回 `ErrClosed` |

**基本用法（带字段与拼写）**：

```go
db, err := xapian.OpenWritableGlass(path) // 必须是可写句柄
if err != nil {
	return err
}
defer db.Close()

stem, _ := xapian.NewStem("english")
defer stem.Close()
tg, _ := xapian.NewTermGenerator()
defer tg.Close()
if err := tg.SetStemmer(stem); err != nil {
	return err
}
if err := tg.SetDatabase(db); err != nil { // 拼写词典需要数据库
	return err
}
if err := tg.SetFlags(xapian.TermGeneratorSpelling); err != nil {
	return err
}

doc, _ := xapian.NewDocument()
defer doc.Close()
if err := tg.SetDocument(doc); err != nil {
	return err
}
if err := tg.IndexTextWithPrefix("Go programming language", 1, "T"); err != nil {
	return err
}
if err := tg.IndexText("Go is a statically typed language designed at Google", 1); err != nil {
	return err
}
if err := doc.AddValue(0, "Go programming language"); err != nil {
	return err
}
if _, err := db.AddDocument(doc); err != nil {
	return err
}
if err := db.Commit(); err != nil {
	return err
}
// 现在拼写词典里会有 go, programming, language, statically, ...（小写）
```

**CJK / 中文检索**：

```go
stem, _ := xapian.NewStem("chinese") // 中文归一化：繁→简、全角→半角（Xapian 没有此词干器，为本包扩展）
defer stem.Close()

tg, _ := xapian.NewTermGenerator()
defer tg.Close()
tg.SetStemmer(stem)
tg.SetFlags(xapian.TermGeneratorCjkNgram) // 对无词边界的文字拆成单字+二元组
tg.SetDocument(doc)
tg.IndexText("繁體中文電腦詞典", 1)

// 查询侧必须用同一词干器，并打开 FlagCjkNgram
qp, _ := xapian.NewQueryParser()
defer qp.Close()
qp.SetDatabase(db)
qp.SetStemmer(stem)
q, err := qp.Parse("繁体中文电脑", xapian.FlagDefault|xapian.FlagCjkNgram)
```

- CJK n-gram 会为单字和二元组建词项（单字带位置），因此 `怡宝` 会被拆成 `怡`、`怡宝`、`宝` 的 AND 组合；`TermGeneratorCjkNgram` 与 `FlagCjkNgram` 必须**索引/查询成对使用**。
- 中文词干器不生成 `Z` 词项，而是做字符归一化；它适用于繁体/简体/全角/半角混用的中文数据。
- 如果业务需要英文与中文混合检索，可为英文数据使用 `english` 词干器，为中文数据使用 `chinese` 词干器；同一文档字段可分别用不同 `TermGenerator` 配置生成（但查询侧前缀/字段需与之对应）。

**关于 `SetFlags` 的覆盖面**：每次调用 `SetFlags` 是替换，不是追加；例如同时要拼写和 CJK 时写 `tg.SetFlags(xapian.TermGeneratorSpelling | xapian.TermGeneratorCjkNgram)`。`SetDatabase` 只用于拼写词典，不要求数据库已经提交；拼写词随所在文档的 `Commit` 一起落盘。

### 3.4 Stem 与词干策略

| 方法 | 说明 |
|---|---|
| `NewStem(language string) (*Stem, error)` | 创建词干器。支持 `"english"`/`"en"`（Porter2/Snowball 词干）、`"chinese"`/`"zh"`（本包扩展的中文归一化）、`"none"`/`""`（不处理）。其它语言返回 `*XapianError{Type:"InvalidArgumentError"}` |
| `Close()` | 关闭句柄；之后`SetStemmer` 收到已关闭的词干器会返回 `ErrClosed` |

- 索引侧 `TermGenerator.SetStemmer(stem)` 与查询侧 `QueryParser.SetStemmer(stem)` 应使用**同一种语言**。
- `QueryParser.SetStemmingStrategy(StemmingStrategy)` 控制查询侧的词干方式：
  - `StemNone`：不词干化。
  - `StemSome`（默认）：对自由文本的词做词干化（生成 `Z` 前缀词项），但遇到需要位置信息的算子（短语/NEAR）或特殊字符时保留原词；大写开头的词默认不词干（可用 `FlagNoProperNounHeuristic` 关闭该启发式）。
  - `StemAll`：所有词都词干化，**不加** `Z` 前缀。
  - `StemAllZ`：所有词都词干化，并加 `Z` 前缀。
  - `StemSomeFullPos`：类似 `StemSome`，但短语/NEAR 中的词也词干化。
- 索引侧 `TermGenerator` 的默认行为是同时添加原词项与 `Z` 词干词项（中文词干器不添加 `Z`）；这也是 `StemSome` 能在短语与布尔上下文里保留原词的原因。

### 3.5 SortableSerialise：数值排序与数值范围

Xapian 的值槽是字符串。需要按**数值**排序或做数值范围查询时，用 `SortableSerialise` 把数字转成“字典序与数值序一致”的字节串：

```go
price, err := xapian.SortableSerialise(199.0) // err 始终为 nil，保留以兼容 API
if err != nil {
	return err
}
doc.AddValue(2, string(price))

// 读取：如果业务需要把值还原为 float64
raw, _ := doc.Value(2)
priceVal := xapian.SortableUnserialise([]byte(raw))
_ = priceVal
```

- 排序：`enq.SetSortByValue(2, false)` 按字节序升序（数值升序）；`reverse=true` 为降序。
- 数值范围：`xapian.NewNumberValueRangeProcessor(2, "price:")` 注册给 QueryParser 后，查询中的 `price:100..500` 会被转换成对槽位 2 的两个 SortableSerialise 编码值之间的范围查询。**值槽必须存编码后的值**，否则范围比较结果没有意义。
- 日期范围：把日期按 `YYYYMMDD`（如 `2026-12-28` 存 `20261228`）存入槽位，用 `NewDateValueRangeProcessor(slot, "date:")` 注册；查询 `date:2026-01-01..2026-12-31` 会转换成同样的 `YYYYMMDD` 边界。
- `SortableUnserialise` 是 `SortableSerialise` 的逆运算（与 `Xapian::sortable_unserialise` 一致）。

### 3.6 文档写入、替换、删除（Database 写方法）

| 方法 | 说明 |
|---|---|
| `AddDocument(doc *Document) (uint, error)` | 追加新文档，返回新分配的 docid。要求可写句柄；文档/句柄已关闭返回 `ErrClosed` |
| `ReplaceDocument(docID uint, doc *Document) error` | 替换指定 docid 的文档；docid 0 非法。传入当前未使用的 docid（>0）在 glass 上会新增该 docid 的文档 |
| `ReplaceDocumentByTerm(uniqueTerm string, doc *Document) (uint, error)` | 按词项 upsert：恰好 1 篇文档带该词项则替换它（保留 docid），0 篇则新增并返回新 docid，多篇则返回 `InvalidArgumentError`。**不会自动添加 `uniqueTerm`**，请先在文档里 `AddBooleanTerm(uniqueTerm)` |
| `DeleteDocument(docID uint) error` | 按 docid 删除。自有格式删除不存在的 id 是空操作；**glass 后端对不存在的 docid 返回 `DocNotFoundError`**（与 libxapian 的 glass 实现一致） |
| `DeleteDocumentByTerm(uniqueTerm string) error` | 删除恰好一篇带该词项的文档；不存在（`InvalidArgumentError: Document with term ... not found`）或多篇（`Multiple documents have term ...`）都报错 |
| `Commit() error` | 提交当前句柄的全部暂存变更。`AddDocument` 等写操作在当前句柄立即可读；其它句柄需等 `Commit` |
| `DocCount() (uint, error)` | 当前文档数（已提交视图；当前写句柄的未提交变更是否计入以实现为准，业务请以 `Commit` 后为准） |
| `GetDocument(docID uint) (*Document, error)` | 按 docid 取文档；返回可读文档（数据与值按需读取）。docid 0 返回 `InvalidArgumentError` |

**追加与替换**：

```go
id, err := db.AddDocument(doc) // 追加，返回新 docid
...
if err := db.ReplaceDocument(id, newDoc); err != nil { // 保留 docid
	return err
}
if err := db.DeleteDocument(id); err != nil {
	return err
}
```

**用法示例：商品数据的 upsert 管线**

```go
// 同一 SKU 重复写入不会产生重复文档
func upsertProduct(db *xapian.Database, sku string, build func(doc *xapian.Document) error) (uint, error) {
	doc, err := xapian.NewDocument()
	if err != nil {
		return 0, err
	}
	defer doc.Close()
	if err := doc.AddBooleanTerm("Q" + sku); err != nil { // 唯一键必须在文档里
		return 0, err
	}
	if err := build(doc); err != nil {
		return 0, err
	}
	return db.ReplaceDocumentByTerm("Q"+sku, doc)
}

// 删除同样按 SKU
func deleteBySKU(db *xapian.Database, sku string) error {
	return db.DeleteDocumentByTerm("Q" + sku)
}
```

> 若数据来自上游的添加/更新/删除事件队列，可以对每个事件调用 `upsertProduct`/`deleteBySKU`，每 N 条或每 T 秒调用一次 `Commit()`。不要每篇文档都 `Commit`（小批量提交明显慢，见 §14），但也要注意进程崩溃时未提交的批次会丢失。

### 3.7 词项与统计查询

| 方法 | 说明 |
|---|---|
| `TermExists(term string) bool` | 词项是否存在于索引（包含布尔词项与 `Z` 词干词项） |
| `TermFrequency(term string) uint` | 含该词项的文档数 |
| `CollectionFrequency(term string) uint64` | 该词项在所有文档中的 wdf 总和 |
| `AllTerms() []string` | 返回全部词项（升序） |
| `PostList(term string) []PostingEntry` | 返回含该词项的文档及 wdf（按 docid 升序）。出错时返回 `nil`（本方法不返回 error，属于简单查询辅助） |
| `PositionList(docID uint, term string) ([]uint32, error)` | 返回某文档中某词项的位置列表（升序）；文档未带位置时为空。需要位置索引（`TermGenerator` 生成的位置） |
| `PostingEntry` | 结构体：`DocID uint`、`Wdf uint32` |

```go
fmt.Println(db.TermExists("Zrunning"), db.TermFrequency("go"), db.CollectionFrequency("go"))
for _, t := range db.AllTerms() {
	_ = t // 注意：AllTerms 含 X/XT/XCAT 等前缀/布尔词项与 Z 词干词项
}
for _, p := range db.PostList("go") {
	fmt.Println(p.DocID, p.Wdf)
}
pos, err := db.PositionList(1, "go")
if err == nil {
	fmt.Println("positions:", pos)
}
```

### 3.8 拼写词典、同义词的写入方法

这两个能力也通过 `Database` 写入，但内容在拼写/同义词专节（§7）里讲解，方法包括 `AddSpelling`、`RemoveSpelling`、`GetSpellingSuggestion`、`Spellings`、`AddSynonym`、`RemoveSynonym`、`ClearSynonyms`、`Synonyms`、`SynonymKeys`。

---
## 4. 查询字符串：QueryParser

### 4.1 基本流程

`QueryParser` 把用户输入的查询串转成不可变的 `*Query`。依赖数据库的功能（同义词、拼写纠正、字段前缀、词干决策等）需要先 `SetDatabase`：

```go
qp, err := xapian.NewQueryParser()
if err != nil {
	return err
}
defer qp.Close()

if err := qp.SetDatabase(rdb); err != nil { // 可选，但依赖数据库的功能必须设置
	return err
}
stem, err := xapian.NewStem("english")
if err != nil {
	return err
}
defer stem.Close()
if err := qp.SetStemmer(stem); err != nil { // 与索引侧一致
	return err
}

q, err := qp.Parse("xapian AND search") // 不带 flags 时等价于 FlagDefault
if err != nil {
	return err // 语法错误时返回 *XapianError{Type:"QueryParserError"}
}
defer q.Close()
```

`Parse` 的第二个参数是可变参数，但**只使用第一个值**；需要多个特性时用按位或组合成一个值，例如 `xapian.FlagDefault | xapian.FlagSpellingCorrection | xapian.FlagWildcard`。

### 4.2 查询语法速查（默认 `FlagDefault` 已包含 Phrase/Boolean/Lovehate）

| 写法 | 含义 | 示例 |
|---|---|---|
| `word` | 普通词；默认多个词之间 OR（可用 `SetDefaultOp` 改为 AND） | `xapian search` |
| `a AND b`、`a OR b`、`a XOR b` | 布尔运算；`AND` 优先级高于 `OR`（与原生一致） | `xapian AND search` |
| `a NOT b`、`a AND NOT b` | 排除（AND_NOT） | `xapian NOT elasticsearch` |
| `NOT a` | 前导否定需要 `FlagPureNot`；不加该标志时会成为普通词或按语境处理 | `NOT foo`（需 `FlagPureNot`） |
| `+a`、`-b` | love/hate：`+a` 必须包含，`-b` 排除 | `+xapian -search` |
| `"a b"` | 短语（按位置匹配） | `"full text search"` |
| `a NEAR b`、`a NEAR/3 b` | 邻近；默认 10 词窗口（slop 9）；`NEAR/N` 指定窗口 | `xapian NEAR/5 search` |
| `a ADJ b`、`a ADJ/2 b` | 邻接/有序短语（`ADJ` 即 PHRASE；`PHRASE` 不是 libxapian 关键字） | `"static analysis"` 或 `static ADJ analysis` |
| `field:word` | 字段查询，需要先 `AddPrefix` 或 `AddBooleanPrefix` | `title:golang`、`cat:外设` |
| `field:"a b"` | 字段加引号；布尔字段的值可含空格 | `brand:"visual studio"` |
| `field:(a OR b)` | 字段作用于括号/引号内的全部词 | `title:(go OR rust)` |
| `foo*`、`f?o` | 通配符（需 `FlagWildcard`/`FlagWildcardMulti`/`FlagWildcardSingle`；`FlagWildcard` 等价于后两者之和） | `searc*`、`s?arch` |
| `foo~`、`foo~2`、`~foo` | 模糊匹配（需 `FlagFuzzy`；默认编辑距离 2，`~N` 指定） | `golang~1` |
| 最后一个词（无通配符） | 打开 `FlagPartial` 时视为前缀通配，前缀至少 2 字符，只展开最频繁的 100 个词项 | `xap`（`FlagPartial`） |
| `~term` | 显式同义词扩展（需 `FlagSynonym` + `SetDatabase`，且数据库中有同义词） | `~car` |
| 拼写纠正 | 打开 `FlagSpellingCorrection`，通过 `GetCorrectedQueryString` 取纠正后的查询串 | 见 §7.2 |
| CJK 文本 | 打开 `FlagCjkNgram`，与索引的 `TermGeneratorCjkNgram` 成对使用 | 见 §3.3 |

补充说明：

- 括号分组：`(a OR b) AND c`；不配对的括号/引号会按 libxapian 的方式自动补齐。
- 默认多个词为 OR。若业务希望“所有词都要出现”，调用 `qp.SetDefaultOp(xapian.OpAnd)`（或在查询串里显式写 AND）。
- 运算符关键字默认大小写敏感；`FlagBooleanAnyCase` 允许 `and`/`or`/`not`。
- 语法错误（如 `a AND`、`AND a`）在严格模式下返回 `QueryParserError`；某些上下文会按原生行为回退重试（例如禁用布尔特性重新解析）。业务侧应把解析错误作为用户输入错误处理，而不是 500。
- `FlagNoPositions`：不生成位置信息，位置算子降级为 AND（适合不需要短语/邻近的索引以节省空间）。
- `FlagNoProperNounHeuristic`：关闭“首字母大写的词不词干化”的启发式；默认该启发式有助于保护专有名词。
- `FlagWordBreaks`、`FlagAccumulate` 被接受但本包没有额外行为（前者依赖 ICU 词边界，后者用于未提供的 `reconstruct_text`）。

### 4.3 全部解析标志（QueryParserFlag）

| 常量 | 值 | 作用 |
|---|---|---|
| `FlagBoolean` | 1 | 启用 `AND`/`OR`/`NOT`/`XOR` 语法 |
| `FlagPhrase` | 2 | 启用引号短语 |
| `FlagLovehate` | 4 | 启用 `+`/`-` 前缀 |
| `FlagBooleanAnyCase` | 8 | 运算符大小写不敏感 |
| `FlagWildcard` | 16 | 通配符；当前等价于 `FlagWildcardMulti \| FlagWildcardSingle` |
| `FlagPureNot` | 32 | 允许前导 `NOT`（单独 `NOT a`） |
| `FlagPartial` | 64 | 查询末尾的词作为前缀通配（`≥2` 字符；最多展开 100 个高频词） |
| `FlagSpellingCorrection` | 128 | 对未知词给出拼写纠正（需 `SetDatabase` 且有拼写词典） |
| `FlagSynonym` | 256 | 启用 `~term` 显式同义词扩展（需 `SetDatabase`） |
| `FlagAutoSynonyms` | 512 | 自动对单词展开同义词（需 `SetDatabase`） |
| `FlagAutoMultiwordSynonyms` | 1024 | 自动对单词及词组展开同义词（需 `SetDatabase`；多词组的支持范围见 §17.2） |
| `FlagCjkNgram` | 2048 | CJK 单字+二元组查询（与索引 `TermGeneratorCjkNgram` 成对） |
| `FlagWordBreaks` | 4096 | 接受但无额外行为（ICU 词边界，未启用） |
| `FlagWildcardMulti` | 8192 | `*` 匹配任意长度（含空） |
| `FlagWildcardSingle` | 16384 | `?` 匹配恰好一个字符 |
| `FlagNoPositions` | 0x20000 | 不生成位置信息；位置算子退化为 AND |
| `FlagFuzzy` | 32768 | 启用 `word~`/`~word` 模糊匹配 |
| `FlagAccumulate` | 65536 | 接受但本包无 `reconstruct_text` 使用者，不产生可见效果 |
| `FlagNoProperNounHeuristic` | 0x40000 | 关闭首字母大写词不词干化的启发式 |
| `FlagDefault` | `FlagPhrase \| FlagBoolean \| FlagLovehate` | Xapian 文档中的默认值（=7） |

常见组合：`FlagDefault|FlagFuzzy|FlagWildcard|FlagSpellingCorrection`、`FlagDefault|FlagCjkNgram`、`FlagDefault|FlagSynonym`、`FlagDefault|FlagAutoSynonyms|FlagPureNot`。

### 4.4 QueryParser 的全部方法

| 方法 | 说明 |
|---|---|
| `NewQueryParser() (*QueryParser, error)` | 创建解析器，默认运算符 `OpOr`、词干策略 `StemSome`、停用词策略 `StopStemmed` |
| `SetDatabase(db *Database) error` | 绑定数据库；用于词干决策、同义词、拼写纠正、字段扩展等。传 nil/已关闭库返回 `ErrClosed` |
| `Parse(queryString string, flags ...QueryParserFlag) (*Query, error)` | 解析查询串；flags 缺省为 `FlagDefault`。返回的 `Query` 不可变、可复用；语法错误返回 `QueryParserError` |
| `GetCorrectedQueryString() string` | 上一次 `Parse` 中拼写纠正后的查询串；没有纠正时返回 `""`。`Parse` 返回的 `Query` 基于**未纠正**串，需要重新解析纠正后的串 |
| `SetDefaultOp(op QueryOp) error` | 设置无显式运算符时的默认操作（默认 `OpOr`；常用 `OpAnd`） |
| `SetStemmer(s *Stem) error` | 绑定查询侧词干器；必须与索引侧一致 |
| `SetStemmingStrategy(s StemmingStrategy) error` | `StemNone`/`StemSome`/`StemAll`/`StemAllZ`/`StemSomeFullPos`，见 §3.4 |
| `SetStopper(words []string) error` | 设置停用词表（小写匹配）；传 `nil` 清除。默认无停用词表 |
| `SetStopperStrategy(strategy StopStrategy) error` | 停用词应用方式：`StopNone` 不用；`StopAll` 在任何位置移除；`StopStemmed`（默认）只从自由文本组移除，短语/NEAR/布尔操作数保留，且全停用词组会回滚保留 |
| `AddPrefix(field, prefix string) error` | 注册自由文本字段前缀，`field:word` 匹配 `IndexTextWithPrefix(..., prefix)` 的 `prefix+word` 词项。字段名末尾的 `:` 可省略；与同名字段的布尔前缀冲突时返回错误 |
| `AddBooleanPrefix(field, prefix string, exclusive bool) error` | 注册布尔过滤字段：`field:value` 成为 `prefix+value` 的普通词项过滤（不词干、不转小写）。`exclusive=true` 时同字段多个值 OR、不同字段 AND；`false` 时所有过滤条件 AND。字段名为空返回 `UnimplementedError`；与 `AddPrefix` 冲突返回 `InvalidOperationError` |
| `AddPrefixProcessor(field string, proc FieldProcessor) error` | 为自由文本字段注册处理器：字段中的每个词交给 `proc.ProcessField(word)`，返回的查询替代原词 |
| `AddBooleanPrefixProcessor(field string, proc FieldProcessor, exclusive bool) error` | 同上，但作为布尔过滤字段；与 `AddBooleanPrefix` 的 exclusive 语义相同 |
| `AddValueRangeProcessor(proc ValueRangeProcessor) error` | 注册 `lo..hi` 范围处理器；按注册顺序尝试，第一个接受者生效；`proc==nil` 返回 `InvalidArgumentError` |
| `Close()` | 关闭解析器；之后调用返回 `ErrClosed` |

#### 4.4.1 字段前缀示例

```go
// 索引侧（见 §3.3）：标题词项前缀 T；布尔过滤前缀 XCAT/XBRAND
tg.IndexTextWithPrefix("机械键盘 青轴", 1, "T")
doc.AddBooleanTerm("XCAT外设")
doc.AddBooleanTerm("XBRANDKeychron")

// 查询侧
qp.AddPrefix("title", "T")                         // title:键盘 -> T键盘（并做分词/词干）
qp.AddBooleanPrefix("cat", "XCAT", true)           // cat:外设 -> XCAT外设（过滤，不参与打分）
qp.AddBooleanPrefix("brand", "XBRAND", false)      // 同字段多个值 AND

q, err := qp.Parse(`title:键盘 cat:外设 brand:Keychron`, xapian.FlagDefault)
```

布尔字段要点：

- 值**区分大小写**，不转小写、不做词干：索引写入 `XSITEexample.com`，查询必须写 `site:example.com`（不能写 `SITE:...` 或大小写不同的值）。
- `-cat:外设` 表示排除，`+cat:外设` 表示必须满足；与自由文本一起使用时作为 `FILTER`，权重仍来自自由文本。
- 同一 exclusive 字段的多个值之间是 OR（`cat:手机 cat:平板`），不同字段之间是 AND；`exclusive=false` 字段的多个值全部 AND（如 `in:yes in:promo`）。
- 含空格的值用引号：`brand:"visual studio"`。
- 字段注册冲突：同一个字段不能同时是自由文本前缀和布尔前缀；`AddPrefix`/`AddBooleanPrefix` 返回 `InvalidOperationError`。

#### 4.4.2 FieldProcessor 示例

`FieldProcessor` 接口的 `ProcessField(word string) (*Query, error)` 返回任意查询；返回 error 会让整个 `Parse` 以 `QueryParserError` 失败。因为本包没有“直接构造单个词项 Query”的公开构造函数，业务侧实现处理器时通常用一个**辅助 QueryParser** 构造查询：

```go
// 把别名映射成布尔词项 P:target，并校验非法值。
type aliasFieldProcessor struct{}

func (aliasFieldProcessor) ProcessField(word string) (*xapian.Query, error) {
	target := map[string]string{"tv": "television", "laptop": "notebook"}[strings.ToLower(word)]
	if target == "" {
		return nil, fmt.Errorf("unknown category alias %q", word)
	}
	helper, err := xapian.NewQueryParser()
	if err != nil {
		return nil, err
	}
	defer helper.Close()
	// 用布尔字段 "t" 构造精确词项 P:<target>；flags=0 不启用布尔语法。
	if err := helper.AddBooleanPrefix("t", "P:", true); err != nil {
		return nil, err
	}
	return helper.Parse("t:"+target, 0)
}

// 使用
qp.AddBooleanPrefixProcessor("category", aliasFieldProcessor{}, true)
q, err := qp.Parse("category:tv", xapian.FlagDefault) // -> 词项 P:television
```

对应索引侧要写 `doc.AddBooleanTerm("P:" + target)`。处理器适合“一个字段值映射到多个查询/动态逻辑”的场景；简单的“字段→前缀”优先用 `AddPrefix`/`AddBooleanPrefix`，性能更好。处理器返回的 `Query` 必须是已关闭解析器之外仍可用的不可变对象（辅助解析器关闭后仍可安全使用）。

### 4.5 值范围查询（Range Processor）

值范围把 `field:lo..hi` 转换成针对某个值槽的范围查询（`OpValueRange`/`OpValueGe`/`OpValueLe`），通常作为 `FILTER` 与自由文本组合，不贡献权重。

```go
qp.AddValueRangeProcessor(xapian.NewNumberValueRangeProcessor(2, "price:"))
qp.AddValueRangeProcessor(xapian.NewDateValueRangeProcessor(3, "date:"))
qp.AddValueRangeProcessor(xapian.NewStringValueRangeProcessor(4, "tag:"))

q, err := qp.Parse(`phone price:1000..5000 date:2026-01-01..2026-12-31`, xapian.FlagDefault)
// 开区间：price:1000..  （OpValueGe）；反向区间（下界 > 上界）变成 MatchNothing
// 字段值存储要求见下：
//   price 槽位 2：SortableSerialise(价格)
//   date  槽位 3：YYYYMMDD（如 20261231）
//   tag   槽位 4：原始字符串（字典序比较）
```

| 类型 | 构造/字段 | 期望的值槽内容 | 说明 |
|---|---|---|---|
| `*RangeProcessor` | `NewStringValueRangeProcessor(slot, str)`；字段 `Slot`、`Str`、`Suffix`、`Repeated` | 原始字符串；按字节序比较 | `Str` 默认为前缀；`Suffix=true` 时匹配边界末尾；`Repeated=true` 时上下界都可带前缀/后缀 |
| `*NumberRangeProcessor` | `NewNumberValueRangeProcessor(slot, str)`；字段同上 | `SortableSerialise(数值)` | 用 `strconv` 等解析边界后序列化；`100..500` 数值比较 |
| `*DateRangeProcessor` | `NewDateValueRangeProcessor(slot, str)`；额外字段 `PreferMDY`、`EpochYear` | `YYYYMMDD` 文本 | 接受 `YYYYMMDD`、`YYYY-MM-DD`（也支持 `.`、`/` 分隔）及 DMY/MDY 形式；`EpochYear` 默认 1970 |
| 自定义 | 实现 `ValueRangeProcessor.CheckRange(b, e string) (op QueryOp, slot ValueSlot, loVal, hiVal string, ok bool)` | 自定 | 收到的是查询中 `..` 两侧**原始文本**（下界含字段前缀，如 `score:1`、`5`）；不认识时返回 `ok=false`。返回 `true` 时查询按返回的 op/slot/bounds 构造 |

```go
// 自定义处理器例子：把 "rating:4.." 解释为至少 4 分（槽位 5 存整数字符串）。
type ratingRange struct{}

func (ratingRange) CheckRange(b, e string) (xapian.QueryOp, xapian.ValueSlot, string, string, bool) {
	if !strings.HasPrefix(b, "rating:") {
		return 0, 0, "", "", false
	}
	lo := strings.TrimPrefix(b, "rating:")
	if e == "" {
		return xapian.OpValueGe, 5, lo, "", true
	}
	return xapian.OpValueRange, 5, lo, e, true
}

qp.AddValueRangeProcessor(ratingRange{})
```

注意事项：

- 处理器按**注册顺序**匹配，先注册更具体的处理器；第一个返回 `ok=true` 的生效。
- 内置处理器只处理带 `..` 的区间 token。`price:100..`（开上界）生成 `OpValueGe`；`..100`（空下界）按原生行为归一为 `OpValueLe`。
- 边界是否包含端点与原生一致：范围是 `[lo, hi]` 的字节/数值语义（`VALUE_RANGE` 包含端点）。
- 索引侧必须使用匹配的编码：数值槽位存 `SortableSerialise`；日期槽位存 `YYYYMMDD`；否则比较结果不符合预期。

### 4.6 默认运算符、词干、停用词示例

```go
qp, _ := xapian.NewQueryParser()
defer qp.Close()
qp.SetDatabase(rdb)
stem, _ := xapian.NewStem("english")
defer stem.Close()
qp.SetStemmer(stem)
qp.SetStemmingStrategy(xapian.StemSome)
qp.SetDefaultOp(xapian.OpAnd) // 所有词都要命中（除非用户写 OR）
qp.SetStopper([]string{"the", "a", "an", "of", "to"})
qp.SetStopperStrategy(xapian.StopStemmed)
```

停用词策略的差异：

- `StopNone`：停用词表完全不生效。
- `StopAll`：停用词在任何位置都被移除，包括短语和 NEAR/ADJ。
- `StopStemmed`（默认）：自由文本组去掉停用词；短语、NEAR/ADJ、布尔操作数中保留停用词；全由停用词组成的组会保留，避免查不到任何词。

### 4.7 语法错误与容错

```go
q, err := qp.Parse("foo AND", xapian.FlagDefault)
if err != nil {
	if xapian.IsTypeError(err, "QueryParserError") {
		// 用户输入错误：返回 400，而不是内部错误
		return fmt.Errorf("invalid query: %w", err)
	}
	return err
}
defer q.Close()
```

- 语法错误类型为 `QueryParserError`；`IsTypeError` 还会匹配包装后的 `*XapianError`。
- 未闭合括号/引号会自动补齐；某些场景下解析器会关闭布尔特性重试（因此 `a NEAR b c` 会退化为普通词列表）。
- 单独 `-foo`（lovehate 且无正向词）等价于 `foo`；单独前导 `NOT` 需要 `FlagPureNot`，否则可能被当作普通词或报错（与原生标志组合有关）。

### 4.8 构造与组合 Query：`CombineQuery`

`Query` 是不可变对象，`Query.Close()` 只是标记句柄；已解析的 AST 在句柄之间共享。除了 `QueryParser.Parse`，公开途径只有 `CombineQuery`：

```go
qText, _ := qp.Parse("手机")
qFilter, _ := qp.Parse("cat:手机") // 布尔过滤也可作为独立查询
q, err := xapian.CombineQuery(xapian.OpFilter, qText, qFilter)
if err != nil {
	return err
}
defer q.Close()
```

- `CombineQuery(op, a, b)`：对应 `Xapian::Query(op, a, b)`；常用 `OpAnd`、`OpOr`、`OpAndNot`、`OpFilter`、`OpAndMaybe`。操作数已关闭或为 nil 返回 `ErrClosed`。
- `QueryOp` 常量（与 `xapian/query.h` 一致）：`OpAnd(0)`、`OpOr(1)`、`OpAndNot(2)`、`OpXor(3)`、`OpAndMaybe(4)`、`OpFilter(5)`、`OpNear(6)`、`OpPhrase(7)`、`OpValueRange(8)`、`OpScaleWeight(9)`、`OpEliteSet(10)`、`OpValueGe(11)`、`OpValueLe(12)`、`OpSynonym(13)`、`OpWildcard(15)`、`OpEditDistance(16)`。
- 需要“无基础查询”的 MatchAll/MatchNothing 时，通常通过 `qp.Parse("*", FlagWildcard)`（纯通配匹配全部）或空查询（MatchNothing）表达；具体以原生语义为准。

---

## 5. 检索：Enquire 与 MSet

### 5.1 基本搜索与分页

```go
enq, err := xapian.NewEnquire(rdb)
if err != nil {
	return err
}
defer enq.Close()

if err := enq.SetQuery(q); err != nil { // 每次查询前替换查询；Enquire 可复用
	return err
}

const pageSize = 10
first := 20 // 从第 21 条开始（0 起）
ms, err := enq.GetMSet(first, pageSize)
if err != nil {
	return err
}
defer ms.Close()

fmt.Println("匹配总数估计:", ms.GetMatchesEstimated(), "不算折叠/截断:", ms.GetUncollapsedMatchesEstimated())
for i := 0; i < ms.Len(); i++ {
	r, err := ms.Item(i)
	if err != nil {
		return err
	}
	doc, err := ms.Document(i)
	if err != nil {
		return err
	}
	title, _ := doc.Value(0)
	data, _ := doc.Data()
	doc.Close()
	fmt.Printf("docid=%d weight=%.4f percent=%d collapse=%d title=%q data=%q\n",
		r.DocID, r.Weight, r.Percent, r.CollapseCount, title, data)
}
```

- `GetMSet(first, maxItems)`：`first` 从 0 开始；`maxItems` 是本页最多返回条数（不是全局上限）。分页请在应用侧按 `first + pageSize` 翻页；若把 `maxItems` 传 0，则只返回匹配统计而不返回结果。
- `MSet.Len()` 是**本页**条数；`GetMatchesEstimated()` 是匹配总数估计（可能大于 Len）；`GetMatchesLowerBound()`/`GetMatchesUpperBound()` 是匹配数上下界；`GetUncollapsedMatchesEstimated()` 是折叠/截断前的匹配数。本引擎在本地 glass 上总是检查全部匹配，因此这些估计在有界场景下通常就是精确值。
- `MSet.Item(i)` 返回轻量 `Result`（`DocID`、`Weight`、`Percent`、`CollapseCount`）；`MSet.Document(i)` 按需从数据库读取文档（`Data()`、`Value(slot)`、词项等），用完后 `Close()`。
- 对空查询或没有命中，`GetMSet` 返回 `Len()==0` 的 `MSet`，不是错误。超过范围的下标返回 `ErrIndexOutOfRange`；`MSet` 关闭后返回 `ErrClosed`。

### 5.2 排序

#### 按相关度（默认）

不调用任何排序设置时按 BM25 相关度降序；同权重按 docid 升序（与原生默认一致）。`Result.Weight` 为权重，`Result.Percent` 为相对最高命中的百分比。

#### 按值槽排序：`SetSortByValue`

```go
if err := enq.SetSortByValue(2, false); err != nil { // false：升序；true：降序
	return err
}
ms, err := enq.GetMSet(0, 10) // 按 slot 2（价格）排序，忽略相关度
```

- 值槽应存 `SortableSerialise` 编码的数值（或已有字典序语义的字符串），否则按字节序比较。
- 这是**取代**相关度排序，不是附加排序。
- 与百分比截断（`SetCutoff` 的百分比阈值）组合在部分路径上会返回 `UnimplementedError`（与原生一致的限制）；需要截断时可用权重阈值或改在应用层处理。

#### 按 KeyMaker 排序（仅 glass）

```go
// 例如按“销量（槽 6，SortableSerialise）升序，同销量按 docid 升序”
enq.SetSortByKey(xapian.KeyMakerFunc(func(doc *xapian.Document) string {
	s, _ := doc.Value(6)
	return s
}), false)

// 或：主键排序、相关度作为次要键
enq.SetSortByKeyThenRelevance(sorter, false)
// 或：相关度为主、key 作为次要键
enq.SetSortByRelevanceThenKey(sorter, false)
```

- `KeyMakerFunc` 是 `KeyMaker` 接口的函数适配器；也可以实现 `Key(doc) string`。
- 排序按 key 的**字节序**；`reverse=true` 反转 key 顺序。
- `SetSortByKey`/`SetSortByKeyThenRelevance`/`SetSortByRelevanceThenKey` 只在 glass（及由 glass 分片组成的多库）上生效；在**自有格式**库上，当前实现会忽略这些排序设置（不报错），所以有自定义排序需求请用 glass。
- 使用官方 `XAPIAN_LEGACY_EVALUATOR=1` 走旧求值器时，设置 KeyMaker 或 MatchDecider 会得到 `ErrKeyMakerNeedsPortedMatcher`；生产环境不要设置该环境变量。
- KeyMaker 会对每个候选文档调用，避免在 `Key` 中做数据库/网络访问；`doc.Value(slot)` 是便宜的。

### 5.3 折叠（每组保留若干条）

```go
// 按值槽 0（分类）折叠：每个非空分类最多保留 1 条“最优”命中
if err := enq.SetCollapseKey(0, 1); err != nil {
	return err
}
ms, _ := enq.GetMSet(0, 20)
// 折叠发生在排序之后、分页之前；Result.CollapseCount 是该命中折叠掉的其它匹配数
if err := enq.SetCollapseKey(0, 0); err != nil { // 0 关闭折叠
	return err
}
```

- `SetCollapseKey(slot, collapseMax)`：同一值槽的每个非空值最多保留 `collapseMax` 个文档（“最优”按当前排序）。值为空的文档永不折叠。
- `collapseMax == 0` 关闭折叠；折叠后再应用 `first`/`maxItems` 分页。
- `MSet.GetMatchesEstimated()` 是折叠后的匹配数，`GetUncollapsedMatchesEstimated()` 是折叠前的匹配数；`Result.CollapseCount` 可用来显示“共 N 条同组结果”。

### 5.4 截断、检查与剪枝

| 方法 | 说明 |
|---|---|
| `SetCutoff(percentCutoff int, weightCutoff float64) error` | 丢弃百分比低于 `percentCutoff`（相对最高命中=100）和/或权重低于 `weightCutoff` 的命中；0 表示关闭该阈值。百分比范围 0..100，权重不能为负，否则返回 `InvalidArgumentError` |
| `SetCheckAtLeast(n uint) error` | 相容接口：要求至少检查 n 个文档；本引擎始终检查全部匹配，边界/折叠计数保持精确。一般无需设置 |
| `SetTopKPruning(on bool) error` | 对宽 OR 启用精确上界剪枝（结果与不剪枝完全相同）；默认关闭。在本引擎的内存倒排表上默认更慢，除非有基准数据支持，否则不要打开。设置后 key maker/decider 的旧求值器路径可能返回 `ErrKeyMakerNeedsPortedMatcher` |
| `SetTimeLimit(seconds float64) error` | 匹配时间上限（秒），0 表示不限。超时后只要结果集已满就停止匹配，返回部分结果（命中统计可能不完整）；适合 Web 请求的兜底超时，但请配合较小的 `maxItems` |

```go
enq.SetCutoff(50, 0)             // 只保留权重 >= 最高权重 50% 的命中
enq.SetCheckAtLeast(0)           // 无需设置；保留为原生兼容
enq.SetTimeLimit(0.2)            // 200ms 兜底，避免复杂查询拖慢请求
```

> `SetCutoff` 的百分比阈值与 `SetSortByValue` 在某些路径上组合会返回 `UnimplementedError`；需要“按价格截断”时请在应用层过滤。

### 5.5 过滤：MatchDecider

```go
// 只保留有库存（值槽 7 为 "1"）的文档；注意：Document 在 decider 中按需读取
enq.SetMatchDecider(xapian.MatchDeciderFunc(func(doc *xapian.Document) bool {
	v, _ := doc.Value(7)
	return v == "1"
}))
ms, err := enq.GetMSet(0, 10)
```

- `MatchDecider` 接口方法 `Match(doc *Document) bool`；`MatchDeciderFunc` 是函数适配器。
- 在匹配过程中对候选文档调用（本地 glass 文档按需读取值、数据和词项）；返回 false 表示从结果中排除。
- 只支持 glass（以及 glass 分片的多库）。**自有格式**库上当前实现会忽略 MatchDecider（不报错）；需要该功能请使用 glass。
- 对性能敏感的场景，优先把固定条件做成布尔词项过滤（如 `XINyes`），只在需要读取数据/值做动态判断时使用 decider；decider 在匹配阶段执行，会访问每个候选文档。

### 5.6 匹配统计：MatchSpy

```go
type hitLogger struct{ n int }

func (h *hitLogger) Match(doc *xapian.Document, weight float64) {
	h.n++
	id := doc.DocID() // 命中文档的 docid；doc 的 Data/Value 也可读取
	_ = id
	_ = weight
}

spy := &hitLogger{}
if err := enq.AddMatchSpy(spy); err != nil {
	return err
}
defer enq.ClearMatchSpies()

ms, err := enq.GetMSet(0, 10)
// spy 会看到本地数据库上所有匹配文档（不只是返回的这一页）
```

- `AddMatchSpy(spy MatchSpy) error`：注册 spy；`ClearMatchSpies()` 移除全部。spy 在多次 `GetMSet` 之间**累积**，需要每次查询重置计数时请清空/重建 spy（`ValueCountMatchSpy` 同理，可新建一个）。
- `MatchSpy` 接口：`Match(doc *Document, weight float64)`；匹配文档传入的是一份新副本，spy 不应修改它（修改不会影响数据库）。
- 本地 glass 上 spy 看到每个匹配文档；远程（Xapian 线协议）上服务端不执行 spy，客户端只能看到返回页的文档。需要完整分面统计请使用本地库。
- 分面的标准实现见 §6。

### 5.7 查询扩展：ESet（相关搜索 / 推荐词）

`Enquire` 还能根据一组“相关文档”计算扩展词项（ESet），用于“相关搜索”：

```go
// 先用当前查询取第一页，把前几条结果的 docid 标为相关
ms, _ := enq.GetMSet(0, 5)
rset := xapian.NewRSet()
for i := 0; i < ms.Len(); i++ {
	r, _ := ms.Item(i)
	rset.AddDocument(r.DocID)
}

eset, err := enq.GetESet(10, rset) // 最多 10 个扩展词
if err != nil {
	return err
}
defer eset.Close()
for _, it := range eset.Terms() {
	fmt.Printf("扩展词 %q weight=%.4f\n", it.Term, it.Weight)
}
```

- `Enquire.GetESet(maxItems uint, rset *RSet, opts ...ESetOption) (*ESet, error)`：用 RSet 中标记为相关的文档计算扩展词；默认排除查询词项，可按权重排序取前 `maxItems` 个。`rset` 为 nil 或空集时返回空的 ESet。
- `Enquire.SetExpansionScheme(name string, expandK ...float64) error`：`"prob"`（默认）/`"trad"`（`prob` 的别名）/`"bo1"`；`expandK` 默认 1.0。参数非法返回 `InvalidArgumentError`。
- `ESetOption`：`WithESetFlags(ExpandIncludeQueryTerms)` 允许查询词出现在 ESet；`WithESetMinWeight(v)` 过滤权重 ≤ v 的词项（默认 0）。
- `RSet`（文档 id 集合）：
  - `NewRSet() *RSet`；`AddDocument(docID)`（0 被忽略）、`RemoveDocument(docID)`、`Contains(docID)`、`Size()`、`Documents()`（升序切片）。`RSet` 可跨 goroutine 并发使用。
- `ESet`：
  - `Len()`、`Item(i) (ESetItem, error)`（权重降序、权重相同按词项字典序升序）、`Terms()`（按排名返回副本）、`EBound()`（截断前处理过的词项数）、`Close()`。
  - `ESetItem` 字段：`Term string`、`Weight float64`。扩展词是词项原文（可能带 `Z`/字段前缀，业务展示前可按索引约定还原或过滤）。
- 默认使用 `prob` 方案；与 libxapian 的 `get_eset` 语义一致。ESet 不含 `ExpandDecider` 回调（见 §17）。

### 5.8 Enquire 全部方法一览

| 方法 | 说明 |
|---|---|
| `NewEnquire(db *Database) (*Enquire, error)` | 绑定数据库；`db` 为 nil/已关闭返回 `ErrClosed` |
| `SetQuery(q *Query) error` | 设置/替换当前查询；`q` 为 nil/已关闭返回 `ErrClosed` |
| `GetMSet(first, maxItems uint) (*MSet, error)` | 执行查询，返回从 `first` 起的至多 `maxItems` 条结果 |
| `GetESet(maxItems uint, rset *RSet, opts ...ESetOption) (*ESet, error)` | 计算扩展词（§5.7） |
| `SetSortByValue(slot ValueSlot, reverse bool) error` | 按值槽排序（§5.2） |
| `SetSortByKey(sorter KeyMaker, reverse bool) error` | 按 KeyMaker 排序（仅 glass） |
| `SetSortByKeyThenRelevance(sorter KeyMaker, reverse bool) error` | 先 key 后相关度（仅 glass） |
| `SetSortByRelevanceThenKey(sorter KeyMaker, reverse bool) error` | 先相关度后 key（仅 glass） |
| `SetCollapseKey(slot ValueSlot, collapseMax uint) error` | 按值槽折叠（§5.3） |
| `SetCutoff(percentCutoff int, weightCutoff float64) error` | 截断（§5.4） |
| `SetCheckAtLeast(n uint) error` | 相容接口（§5.4） |
| `SetTimeLimit(seconds float64) error` | 匹配时间上限（§5.4） |
| `SetTopKPruning(on bool) error` | 精确上界剪枝开关（默认关闭） |
| `SetMatchDecider(decider MatchDecider) error` | 文档过滤（仅 glass，§5.5） |
| `AddMatchSpy(spy MatchSpy) error` | 注册匹配统计回调（§5.6） |
| `ClearMatchSpies()` | 清空全部 spy |
| `SetExpansionScheme(name string, expandK ...float64) error` | 设置 ESet 权重方案（§5.7） |
| `Close()` | 关闭 Enquire；之后调用返回 `ErrClosed` |

MSet 全部方法：`Len()`、`Item(i)`、`Document(i)`、`GetMatchesEstimated()`、`GetMatchesLowerBound()`、`GetMatchesUpperBound()`、`GetUncollapsedMatchesEstimated()`、`Close()`。

---
## 6. 分面统计：ValueCountMatchSpy

`ValueCountMatchSpy` 是 `MatchSpy` 的标准实现，统计匹配文档某个值槽中各值的出现次数，是分类/品牌/标签分面的基础。

```go
func facetCounts(enq *xapian.Enquire, slot xapian.ValueSlot, topN uint) (uint, []xapian.FacetValue) {
	spy := xapian.NewValueCountMatchSpy(slot)
	if err := enq.AddMatchSpy(spy); err != nil {
		return 0, nil
	}
	defer enq.ClearMatchSpies() // 避免影响下一次查询

	if _, err := enq.GetMSet(0, 10); err != nil { // 分面覆盖全部匹配文档，不只这一页
		return 0, nil
	}
	return spy.Total(), spy.TopValues(topN)
}

// 用法：按品牌（值槽 1）分面
total, top := facetCounts(enq, 1, 5)
fmt.Println("参与统计的匹配数:", total) // 包括没有品牌值的文档
for _, fv := range top {
	fmt.Printf("品牌 %q: %d\n", fv.Value, fv.Count)
}
```

全部方法：

| 方法 | 说明 |
|---|---|
| `NewValueCountMatchSpy(slot ValueSlot) *ValueCountMatchSpy` | 统计指定值槽；可注册到多个 `Enquire`（每个查询请用新的 spy 或手动重置） |
| `ValueCountMatchSpy.Match(doc *Document, weight float64)` | 实现 `MatchSpy`；为空值时忽略计数，但 `Total` 仍加一。一般不直接调用，由 `Enquire.GetMSet` 驱动 |
| `ValueCountMatchSpy.Slot() ValueSlot` | 返回统计的值槽 |
| `ValueCountMatchSpy.Total() uint` | 已统计的匹配文档总数（含无值文档） |
| `ValueCountMatchSpy.Values() []FacetValue` | 返回全部不同值，按值字符串升序；每项为 `FacetValue{Value string, Count uint}` |
| `ValueCountMatchSpy.TopValues(maxValues uint) []FacetValue` | 返回至多 `maxValues` 个值，按出现次数降序、同次数按值升序 |

要点：

- spy 是**累积**的：同一 Enquire 多次 `GetMSet` 会继续计数。每次查询前请用新的 spy，或先 `ClearMatchSpies()` 再添加。多个分面可以给同一个 Enquire 添加多个不同槽位的 spy。
- 空值不进入统计，但 `Total()` 包含无值文档（可用来算“未分类”数量：`Total - 有值总数`）。
- 在本引擎的本地 glass 上，spy 看到**全部匹配文档**，不受分页限制；使用 Xapian 线协议远程访问时，服务端不执行 spy，客户端只能统计返回页中的文档。完整分面请在本地库或自建服务端 API 上做。
- 如果同一 spy 被多个 goroutine 共享（例如跨并发查询），外部需要自己加锁；`ValueCountMatchSpy` 内部已对计数加锁。
- 自定义分面（例如按值槽中的逗号分隔多标签统计）时实现自己的 `MatchSpy`，在 `Match` 里调用 `doc.Value(slot)`；返回的文档是独立副本，不要在回调里修改它。

---

## 7. 拼写纠正与同义词

### 7.1 拼写词典的读写

拼写词典随数据库持久化，可手动维护，也可由 `TermGeneratorSpelling` 自动在索引时累积（见 §3.3）。以下方法都在 `Database` 上：

| 方法 | 说明 |
|---|---|
| `AddSpelling(word string, freqInc ...uint32) error` | 把单词加入拼写词典并增加词频（默认 +1）。长度 ≤1 的单词被忽略。需可写句柄；变更在当前句柄立即可见，由 `Commit` 持久化 |
| `RemoveSpelling(word string, freqDec ...uint32) (uint, error)` | 减少词频（默认 -1）；降到 0 以下则删除单词。返回值是未用完的减量（词频小于 `freqDec` 时非零，与原生 `remove_spelling` 一致）。需可写句柄 |
| `Spellings() ([]Spelling, error)` | 返回所有词典条目（`Spelling{Word string, Freq uint32}`），按 Word 升序；长度 ≤1 的词不返回 |
| `GetSpellingSuggestion(word string, maxEditDistance ...uint) (string, error)` | 返回拼写建议，找不到返回 `""` 且不报错。`maxEditDistance` 默认 2，上限为 `len(word)-1`；候选按编辑距离最小、词频最高选择；若原词本身已在词典且词频不低于最佳候选，则不给出建议。只读，无需可写句柄 |

```go
// 手动维护词典（也可由 TermGeneratorSpelling 自动建立）
if err := wdb.AddSpelling("xapian", 100); err != nil {
	return err
}
if err := wdb.AddSpelling("xapian", 50); err != nil { // 累加：freq=150
	return err
}
if err := wdb.Commit(); err != nil {
	return err
}

// 只读查询
suggestion, err := rdb.GetSpellingSuggestion("xapain") // 一次编辑（插入/删除/替换/相邻换位）
if err != nil {
	return err
}
if suggestion != "" {
	fmt.Println("您是不是要找:", suggestion)
}

// 精确控制编辑距离
suggestion2, _ := rdb.GetSpellingSuggestion("xapain", 1)

// 导出词典用于审计/离线处理
all, err := rdb.Spellings()
if err == nil {
	for _, entry := range all {
		fmt.Println(entry.Word, entry.Freq)
	}
}
```

- `GetSpellingSuggestion` 使用 Xapian 的 head/tail/bookend/trigram 候选过滤与编辑距离规则；词典很大时仍可能扫描较多候选，但行为与 libxapian 一致。
- 增删拼写词需要可写句柄；只读句柄返回 `ErrReadOnly`。若存储不支持拼写表（例如某些远程/自定义存储），返回 `UnsupportedOperationError`。
- 词典与索引数据在同一个数据库里一起 `Commit`。

### 7.2 QueryParser 中的拼写纠正

```go
// 索引时已通过 TermGeneratorSpelling 或 AddSpelling 建立词典
qp, _ := xapian.NewQueryParser()
defer qp.Close()
qp.SetDatabase(rdb) // 必须绑定数据库

q, err := qp.Parse("xapain serch", xapian.FlagDefault|xapian.FlagSpellingCorrection)
if err != nil {
	return err
}
if corrected := qp.GetCorrectedQueryString(); corrected != "" {
	fmt.Println("已自动纠正为:", corrected) // 例如 "xapian search"
	// 注意：上面的 q 是用未纠正的查询串构造的。
	// 如果想用纠正后的查询检索，需要再次 Parse：
	q.Close()
	q, err = qp.Parse(corrected, xapian.FlagDefault)
	if err != nil {
		return err
	}
}
defer q.Close()
var _ = q
```

- `FlagSpellingCorrection` 需要 `SetDatabase` 且数据库有拼写词典，否则不产生纠正。
- `GetCorrectedQueryString()` 返回上一次 `Parse` 的纠正结果，没有纠正时返回 `""`。`Parse` 返回的 `Query` 始终基于**未纠正**的字符串。
- 是否用纠正后的查询自动重试搜索属于业务决策：可以先搜索原查询，若结果为空且 `corrected != ""` 再按纠正串搜索一次，并把“您是不是要找”返回给用户。

### 7.3 同义词表的维护

同义词是“词项 → 同义词列表”的映射，存放在数据库里（与拼写词典类似，随 `Commit` 持久化）。方法也在 `Database` 上：

| 方法 | 说明 |
|---|---|
| `AddSynonym(term, synonym string) error` | 为 `term` 添加同义词 `synonym`；重复添加是 no-op。需可写句柄 |
| `RemoveSynonym(term, synonym string) error` | 移除一个同义词；不存在是 no-op |
| `ClearSynonyms(term string) error` | 清空 `term` 的全部同义词 |
| `Synonyms(term string) ([]string, error)` | 返回 `term` 的同义词，升序排列；无则空切片/nil |
| `SynonymKeys(prefix ...string) ([]string, error)` | 返回所有拥有同义词的键（可选只保留以 prefix 开头的键），升序排列 |

```go
if err := wdb.AddSynonym("car", "automobile"); err != nil {
	return err
}
if err := wdb.AddSynonym("car", "auto"); err != nil {
	return err
}
if err := wdb.AddSynonym("car", "automobile"); err != nil {
	return err // 重复添加：no-op
}
if err := wdb.Commit(); err != nil {
	return err
}

syns, err := rdb.Synonyms("car")        // ["auto", "automobile"]
keys, err := rdb.SynonymKeys("ca")      // 以 "ca" 开头的同义词键
if err != nil {
	return err
}
fmt.Println(syns, keys)
```

- 同义词键按查询侧实际词项登记（含 `Z`/字段前缀时的形式）；多词同义词组的支持现状见 §17.2。
- 同义词表存储的是**词项原文**；不会自动加字段前缀、不会自动做词干化。启用词干或字段前缀时，请按查询侧实际生成的词项登记（可用 `SynonymKeys()` 查看当前键；例如带 `Z` 前缀或 `T` 前缀的键需要显式添加）。
- 读取同义词不需要可写句柄；写方法需要可写句柄，只读时返回 `ErrReadOnly`。

### 7.4 QueryParser 中的同义词

```go
qp.SetDatabase(rdb) // 同义词必须在数据库中，且解析器绑定数据库

// 显式扩展：~car 展开成 car 与它的同义词的 SYNONYM 查询
q, err := qp.Parse("~car", xapian.FlagDefault|xapian.FlagSynonym)

// 自动扩展：不加 ~ 也让单词（或词组）自动带上同义词
q2, err := qp.Parse("car", xapian.FlagDefault|xapian.FlagAutoSynonyms)
q3, err := qp.Parse("car", xapian.FlagDefault|xapian.FlagAutoSynonyms|xapian.FlagAutoMultiwordSynonyms)
```

- `FlagSynonym`：只有带 `~` 前缀的词才做同义词扩展；未加 `~` 的词按普通词处理。
- `FlagAutoSynonyms`：单词解析时自动与原词组成 `OP_SYNONYM` 查询（原词始终保留，因此不会因为同义词而丢失原词命中）。`FlagAutoMultiwordSynonyms` 用于单词和词组级同义词；本包对多词组的支持见 §17.2。
- 必须 `SetDatabase` 才生效；不设置数据库时这些标志不会产生同义词。
- 同义词查询采用 Xapian 的 `OP_SYNONYM` 权重合并方式（同义词共享同一权重，按文档合并 wdf），因此与把同义词当普通 OR 查询的权重不同。
- 同义词查询与原词查询在解析阶段就合并；若业务希望“原查询无结果时才用同义词”，应分两次查询：第一次不加自动同义词标志，结果为空时再用 `FlagAutoSynonyms` 解析并查询。

---

## 8. 查询扩展实践：RSet 与 ESet

§5.7 已给出最短用法；本节展开 RSet/ESet 的完整 API 和“相关搜索”实践。

```go
// 1) 用用户原查询取前 N 条，把它们作为相关文档
ms, err := enq.GetMSet(0, 10)
if err != nil {
	return err
}
defer ms.Close()
rset := xapian.NewRSet()
for i := 0; i < ms.Len(); i++ {
	r, err := ms.Item(i)
	if err != nil {
		return err
	}
	rset.AddDocument(r.DocID)
}

// 2) 可选：换成 BO1 方案，放大参数 k
if err := enq.SetExpansionScheme("bo1", 1.5); err != nil {
	return err
}

// 3) 计算扩展词；默认排除查询词项
eset, err := enq.GetESet(10, rset,
	xapian.WithESetMinWeight(0.05), // 过滤低权重词
)
if err != nil {
	return err
}
defer eset.Close()

// 4) 展示“相关搜索”
for i := 0; i < eset.Len(); i++ {
	item, err := eset.Item(i)
	if err != nil {
		return err
	}
	fmt.Printf("%2d. %s (weight=%.4f)\n", i+1, item.Term, item.Weight)
}
fmt.Println("考虑过的词项数:", eset.EBound())
```

`RSet` 全部方法：

| 方法 | 说明 |
|---|---|
| `NewRSet() *RSet` | 创建空的相关文档集合 |
| `AddDocument(docID uint)` | 标记为相关；docid 0 被忽略；重复添加无副作用 |
| `RemoveDocument(docID uint)` | 取消标记；不存在无副作用 |
| `Contains(docID uint) bool` | 是否在集合中 |
| `Size() uint` | 文档数 |
| `Documents() []uint` | 升序返回全部 docid |

`ESet` 全部方法：

| 方法 | 说明 |
|---|---|
| `Len() int` | 词项数 |
| `Item(i int) (ESetItem, error)` | 第 i 个词项（0 起），按权重降序、权重相同按词项名升序；越界返回 `ErrIndexOutOfRange` |
| `Terms() []ESetItem` | 按排名顺序返回全部条目的副本 |
| `EBound() uint` | 截断前考虑过的词项数（过滤查询词项后、按 maxItems 截断前） |
| `Close()` | 关闭句柄 |

选项与方案：

- `WithESetFlags(flags int)`：目前可用 `ExpandIncludeQueryTerms`（允许查询词出现在 ESet 中）。`ExpandUseExactTermFreq` 被接受但本绑定始终用精确词频，仅为兼容。
- `WithESetMinWeight(min float64)`：权重 ≤ min 的词项不返回，默认 0。
- `Enquire.SetExpansionScheme("prob")`（默认，支持 `expandK`）、`"trad"`（`prob` 别名）、`"bo1"`。`expandK` 默认 1.0。
- 扩展词来自 RSet 中文档的词项；不包含 `ExpandDecider` 回调（见 §17）。如果你需要过滤扩展词（例如去掉 `X`/`Z` 前缀词、停用词），请在应用层对 `ESet.Terms()` 过滤。
- 在多个分片（§9）上使用 ESet 时，词频统计按 RSet 触及的分片做估计（与原生 `ExpandWeight::collect_stats` 一致）；`ExpandUseExactTermFreq` 仍不影响本绑定的精确计算。
- ESet 的词项是索引中的原始词项（可能带 `Z` 词干前缀、字段前缀）。展示给用户前通常要按索引约定去掉前缀，或只展示业务可读的词项。

---
## 9. 多库（分片）检索

多库把多个**只读**数据库合并成一个逻辑数据库，查询时按分片并行/交错求值，docid 按 libxapian 的方式交错编排。适合把历史分片和当前分片放在一起检索，或按业务分区。

```go
// 打开各分片（只读）
a, err := xapian.OpenGlass("/data/xapian/shop-2025")
if err != nil {
	return err
}
defer a.Close()
b, err := xapian.OpenGlass("/data/xapian/shop-2026")
if err != nil {
	return err
}
defer b.Close()

// 组合成多库
multi, err := xapian.NewDatabase()
if err != nil {
	return err
}
defer multi.Close()
if err := multi.AddDatabase(a); err != nil { // 借用分片，不复制
	return err
}
if err := multi.AddDatabase(b); err != nil {
	return err
}
fmt.Println("shards:", multi.NumShards()) // 2

// 用组合库检索（QueryParser、Enquire 用法同单库）
qp, _ := xapian.NewQueryParser()
defer qp.Close()
qp.SetDatabase(multi)
q, err := qp.Parse("机械键盘")
if err != nil {
	return err
}
defer q.Close()
enq, _ := xapian.NewEnquire(multi)
defer enq.Close()
enq.SetQuery(q)
ms, err := enq.GetMSet(0, 10)
if err != nil {
	return err
}
defer ms.Close()
for i := 0; i < ms.Len(); i++ {
	r, _ := ms.Item(i)
	doc, err := multi.GetDocument(r.DocID) // 全局 docid 可直接交给组合库
	if err != nil {
		return err
	}
	doc.Close()
}
```

方法和行为：

| 方法 | 说明 |
|---|---|
| `NewDatabase() (*Database, error)` | 创建空的多库只读句柄 |
| `AddDatabase(other *Database) error` | 把 `other` 的分片追加进当前只读句柄（若 `other` 本身是多库会先展平）。`other` 的分片是**借用**的：组合句柄关闭时不会关闭它们，调用方必须保持 `other` 句柄（或其分片）打开。把库添加到自身返回 `InvalidArgumentError`；目标句柄可写时返回 `InvalidArgumentError`；`other` 已关闭返回 `ErrClosed` |
| `NumShards() int` | 分片数（空多库为 0，普通单库句柄为 1） |
| `DocCount()`、`TermFrequency()`、`CollectionFrequency()`、`TermExists()`、`AllTerms()`、`PostList()`、`GetDocument()`、`DocLen` 等 | 在多库上按全局 docid 聚合/查询 |
| `Spellings()`、`Synonyms()`、`SynonymKeys()`、`GetSpellingSuggestion()` | 在分片上聚合（拼写词典按词频求和、同义词取并集） |

**docid 映射**（与原生 `backends/multi.h` 一致）：设分片数为 N，分片 i（0 起）的本地 docid s 对应全局 docid：

```text
global = (s - 1) * N + i + 1
shard  = (global - 1) % N
local  = (global - 1) / N + 1
```

例如两个分片，A 的本地 docid 1 是全局 1，B 的本地 docid 1 是全局 2，A 的本地 docid 2 是全局 3，以此类推。查询结果中的 `Result.DocID` 是**全局 docid**；`multi.GetDocument(globalDocID)` 会路由到对应分片。

注意：

- 组合库是只读视图；不能对 `AddDatabase` 之后的多库做写入（分片本身分别写入）。
- 必须保持被借用的分片句柄打开；不要提前 `Close()` 分片。
- 分片建议都用 glass（高级匹配能力在 glass 分片上生效）；多库的位置列表接口没有跨分片聚合，如果需要 `PositionList`，请直接对相应分片调用。多库同样没有 `Metadata`/`UUID` 的聚合语义。
- 分片数越多，每次查询的分片级初始化和结果合并成本越高；分片数量少而均衡时效果最好。ESet 在多库上的词频按 RSet 触及的分片估计（见 §8）。

---

## 10. 远程数据库

go-xapian 提供两套远程协议：

| 协议 | 服务端 | 客户端 | 兼容性 | 适用 |
|---|---|---|---|---|
| **Xapian 远程协议**（版本 47） | `ServeXapianWire`、`ServeXapianWireStdio`、`ListenXapianWire`；命令 `xapian-remoteserver -xapian` | `OpenRemoteXapian`、`OpenRemoteXapianWritable`、`OpenRemoteXapianProg` | 与 libxapian 的 `xapian-progsrv`/`xapian-tcpsrv`、`Xapian::Remote::open` 互通 | 跨语言、原生客户端，或推荐给新业务 |
| 本包 net/rpc（gob） | `ServeRemote`、`ServeRemoteStdio`；命令 `xapian-remoteserver`（默认） | `OpenRemoteTCP`、`OpenRemoteProg`、`OpenRemoteConn` | 仅 Go 与 Go 之间，**不兼容** Xapian 协议 | 纯 Go 服务间调用 |

两种协议都支持用 `WithRemoteTimeout(d)` 设置连接/单次操作超时（默认 10 秒；0 表示不超时）。远程数据库句柄的读操作可跨 goroutine 使用；关闭 `Database` 会关闭底层连接。

### 10.1 Xapian 线协议：服务端

```go
// 只读服务：用只读句柄作为模板，每个连接会获得独立的只读句柄
db, err := xapian.OpenGlass("/data/xapian/shop")
if err != nil {
	return err
}
// 注意：ListenXapianWire 会一直阻塞；不要在该调用返回前关闭 db。
// 下面在 goroutine 中启动，实际服务中请用独立 goroutine 并处理返回的错误。
err = xapian.ListenXapianWire(db, "127.0.0.1:12345")
if err != nil {
	log.Printf("ListenXapianWire: %v", err)
}
```

- `ListenXapianWire(db, addr) error`：监听 TCP；每个连接在独立 goroutine 中处理；Accept 失败时返回。与 `xapian-tcpsrv` 一样，每个连接以只读方式打开自己的句柄；客户端发送写访问请求时，只有该连接升级为可写句柄（前提是服务端启动时传入的 `db` 本身可写），写锁让第二个并发写者立即得到 `DatabaseLockError`。
- 如果传入的是**带磁盘路径的可写句柄**，`ListenXapianWire` 会在开始服务前关闭它（服务端不能持有写者锁），之后不得再使用该 `db` 变量。若要支持远程写入，请在 Go 程序里用 `OpenWritableGlass` 打开（glass）或 `OpenWritable` 打开（自有格式）后启动监听；命令 `xapian-remoteserver -writable` 走 `OpenWritable`，**只支持自有格式**，glass 库远程写入请使用 Go 服务器。
- `ServeXapianWire(db, rwc)`：在任意 `io.ReadWriteCloser` 上服务单个客户端（SSH 隧道、in-process 连接等）；`ServeXapianWireStdio(db)` 使用标准输入输出（供 `xapian-progsrv` 风格客户端和 `OpenRemoteXapianProg` 使用）。
- 服务端没有认证/加密；只应监听可信网络（`127.0.0.1`、内网），需要跨公网时放在 TLS 隧道/VPN 后。
- 命令：`xapian-remoteserver -db PATH -xapian [-tcp :12345] [-writable]`。不给 `-tcp` 时通过 stdin/stdout 服务一个客户端。

### 10.2 Xapian 线协议：客户端

```go
// 远程只读句柄；查询在服务端求值，只回传请求的结果页
rdb, err := xapian.OpenRemoteXapian("127.0.0.1", 12345, xapian.WithRemoteTimeout(5*time.Second))
if err != nil {
	return err
}
defer rdb.Close()

qp, _ := xapian.NewQueryParser()
defer qp.Close()
qp.SetDatabase(rdb)
q, err := qp.Parse("xapian search")
if err != nil {
	return err
}
defer q.Close()
enq, _ := xapian.NewEnquire(rdb)
defer enq.Close()
enq.SetQuery(q)
ms, err := enq.GetMSet(0, 10)
if err != nil {
	return err
}
defer ms.Close()
for i := 0; i < ms.Len(); i++ {
	doc, err := ms.Document(i)
	if err != nil {
		return err
	}
	data, _ := doc.Data()
	doc.Close()
	fmt.Println(data)
}
```

方法：

| 方法 | 说明 |
|---|---|
| `OpenRemoteXapian(host string, port int, opts ...RemoteOption) (*Database, error)` | 连接 `xapian-tcpsrv` 风格的 Xapian 远程服务器（或 `ServeXapianWire` 端点），只读 |
| `OpenRemoteXapianWritable(host string, port int, opts ...RemoteOption) (*Database, error)` | 同上，但要求写权限（对应 `Remote::open_writable`）；服务端必须是可写实例，否则连接/写访问会失败 |
| `OpenRemoteXapianProg(program string, args []string, opts ...RemoteOption) (*Database, error)` | 启动一个 `xapian-progsrv` 风格的程序，通过其 stdin/stdout 使用 Xapian 协议 |
| `WithRemoteTimeout(d time.Duration) RemoteOption` | 设置连接与单次操作超时（0 表示不限，默认 10s） |
| `ServeXapianWire(db, rwc) error`、`ServeXapianWireStdio(db) error`、`ListenXapianWire(db, addr) error` | 服务端（见 10.1） |

远程写入（仅当服务端以可写方式启动）：

```go
wdb, err := xapian.OpenRemoteXapianWritable("127.0.0.1", 12345)
if err != nil {
	return err
}
defer wdb.Close()
doc, _ := xapian.NewDocument()
defer doc.Close()
doc.SetData(`{"id":"SKU-1"}`)
id, err := wdb.AddDocument(doc)
if err != nil {
	return err
}
if err := wdb.Commit(); err != nil { // 远程 Commit 会提交服务端句柄的变更
	return err
}
_ = id
```

远程模式的限制（Xapian 线协议服务端）：

- 服务端不执行 match spy、KeyMaker 排序器（只支持值槽排序）、折叠（collapse）、百分比/权重阈值、非默认 `docid_order`、元数据和 `reconstruct_text`；这些设置在远程 `Enquire` 上可能被忽略。远程场景请只依赖基础查询、值槽排序和分页；高级结果整形在本地库或服务端自建 API 里做。
- 查询在服务端求值，客户端只拿到请求页的文档；自定义 `MatchSpy` 只能看到返回页的文档。
- 部分操作（如远程协议没有对应消息的能力）返回 `ErrRemoteUnsupported`；连接失败/超时返回 `NetworkError`。
- `OpenRemoteXapianProg` 的生命周期：关闭数据库会关闭子进程的 stdin；请确保服务程序在 stdin 关闭后退出。

### 10.3 本包 net/rpc 协议

```go
// 服务端：每个连接调用 ServeRemote（阻塞直到客户端断开）
ln, err := net.Listen("tcp", "127.0.0.1:12346")
if err != nil {
	return err
}
defer ln.Close()
db, _ := xapian.OpenGlass("/data/xapian/shop") // 只读服务
defer db.Close()
for {
	conn, err := ln.Accept()
	if err != nil {
		break
	}
	go func(c net.Conn) {
		defer c.Close()
		if err := xapian.ServeRemote(db, c); err != nil {
			log.Printf("serve: %v", err)
		}
	}(conn)
}

// 客户端
rdb, err := xapian.OpenRemoteTCP("127.0.0.1", 12346, xapian.WithRemoteTimeout(5*time.Second))
if err != nil {
	return err
}
defer rdb.Close()
```

| 方法 | 说明 |
|---|---|
| `ServeRemote(db *Database, rwc io.ReadWriteCloser) error` | 在一条流上服务一个客户端；
阻塞到客户端断开或流出错，然后关闭 rwc |
| `ServeRemoteStdio(db *Database) error` | 在 stdin/stdout 上服务一个客户端（`OpenRemoteProg` 的传输） |
| `OpenRemoteTCP(host string, port int, opts ...RemoteOption) (*Database, error)` | 连接 `xapian-remoteserver`（默认 net/rpc 模式）的 TCP 服务，返回只读句柄 |
| `OpenRemoteProg(program string, args []string, opts ...RemoteOption) (*Database, error)` | 启动服务程序并通过其 stdin/stdout 使用 net/rpc；关闭返回的 Database 时会杀掉尚未退出的子进程 |
| `OpenRemoteConn(rwc io.ReadWriteCloser) (*Database, error)` | 包装已有流并做一次 Stats 校验，适合测试/自定义传输 |

- 本协议是 go-xapian 自己的 gob/net/rpc 协议，不兼容 libxapian；只用于 Go 进程之间。
- 客户端返回的是只读数据库；`xapian-remoteserver` 默认以 `Open` 只读打开数据库。服务端应保证每个连接访问的 `db` 只读且保持打开；多个连接共用只读 `Database` 是安全的（读方法可并发）。
- 命令：`xapian-remoteserver -db PATH -tcp :12346`（默认 net/rpc；加 `-xapian` 则走 Xapian 线协议）。

### 10.4 选择建议

- 需要 **libxapian / PHP / 其它语言的客户端** 互通：用 Xapian 线协议（`OpenRemoteXapian` + `ServeXapianWire`/`ListenXapianWire` 或 `xapian-remoteserver -xapian`）。
- 只在自己的 Go 服务之间通信，且不想依赖 Xapian 协议：用 net/rpc（`OpenRemoteTCP`/`OpenRemoteProg` + `ServeRemote`/`xapian-remoteserver`）。
- 对延迟敏感的检索（很多复杂查询）优先本地进程内打开 glass；远程会增加序列化与网络开销，并受限上面的功能范围。
- 远程服务没有内建认证/TLS，请限制监听地址并用防火墙/隧道；`WithRemoteTimeout` 一定要设置，避免网络故障拖住业务 goroutine。

---

## 11. 复制（主从同步）

复制用于让副本持续追赶主库（例如只读查询节点、离线备份节点）。它基于 glass 数据库与 libxapian 的复制协议（版本 1.0）和变更集格式（版本 4）；命令/API 对原生工具兼容。

### 11.1 前置条件与概念

- 主库必须是 **glass** 数据库，并且使用 `SetMaxChangesets(n)`（或 `glass.Options{MaxChangesets}`）保留足够多的变更集。未保留变更集也能复制，但每次都会整库拷贝；副本落后超出保留窗口或 UUID 变化时也会回退为整库拷贝。
- 单文件 glass 数据库不能作为主库或副本（复制按表文件发送）。
- 服务端参数是一个“数据库父目录”，客户端按数据库名选择子目录；客户端需要一个“副本目录”，内含 `replica_0`、`replica_1` 和 `XAPIANDB` 存根；在线槽位由 `LivePath()` 给出。
- 主库在发送整库拷贝期间不持有写者锁，写入不会被阻塞；拷贝期间的提交由随后的变更集链修复。客户端长时间运行须能容忍临时网络错误并重试。

主库写入侧的配置：

```go
master, err := xapian.OpenWritableGlass("/data/xapian/shop")
if err != nil {
	return err
}
defer master.Close()
if err := master.SetMaxChangesets(20); err != nil { // 保留最近 20 个修订的变更集
	return err
}
// 之后再 Add/Replace/Delete 并 Commit；每次 Commit 会保留相应变更集
if _, err := master.AddDocument(doc); err != nil {
	return err
}
if err := master.Commit(); err != nil {
	return err
}
```

`SetMaxChangesets(n)` 在 root 包里只支持可写 glass 库；应在需要增量复制的第一次提交之前设置。n=0（默认）不保留变更集。

### 11.2 服务端：提供复制

```go
// 服务父目录 /data/xapian 下的数据库（例如 /data/xapian/shop）
ln, err := net.Listen("tcp", "127.0.0.1:12345")
if err != nil {
	return err
}
defer ln.Close()
for {
	conn, err := ln.Accept()
	if err != nil {
		return err
	}
	go func(c net.Conn) {
		defer c.Close()
		// 不知道客户端要哪个数据库时，ServeReplication 读取协议请求的数据库名
		if err := glass.ServeReplication("/data/xapian", c); err != nil {
			log.Printf("ServeReplication: %v", err)
		}
	}(conn)
}
```

| API（`github.com/unphp/go-xapian/glass`） | 说明 |
|---|---|
| `ServeReplication(rootDir string, conn net.Conn) error` | 在一条连接上处理一个复制客户端；`rootDir` 是包含各数据库子目录的父目录 |
| `ServeReplicationWithInfo(rootDir string, conn net.Conn) (ReplicationInfo, error)` | 同上，同时返回服务端这次传输的计数（全量拷贝次数、变更集次数、是否变化） |
| `ReplicationInfo{ChangesetCount int, FullcopyCount int, Changed bool}` | 复制计数；`Clear()` 清零。服务端通过 `ServeReplicationWithInfo` 返回，客户端由 `Replica.Replicate` 返回 |
| `ErrReplicationProtocol` | 协议/连接级错误（等价于 `Xapian::NetworkError`）；守护进程会重试 |
| `ErrReplicationFailed` | 主库报告 FAIL（“无法完全同步”）；守护进程重试，一次性模式返回 |

命令（等价于上面的 Go 服务）：`xapian-replicate-server -parent /data/xapian -tcp :12345`；不给 `-tcp` 时用 stdin/stdout 服务单个客户端（供程序的 stdio 传输使用）。服务端没有认证/TLS，请限制网络访问。

### 11.3 客户端：一次性同步与守护进程

```go
rep, err := glass.NewReplica("/data/replica/shop")
if err != nil {
	return err
}
rep.SetReaderCloseTime(30 * time.Second) // 允许在线槽读者关闭的时间（-r）
rep.SetTimeout(10 * time.Second)         // socket 读写超时（-t）；0 表示不超时

info, err := rep.Replicate("127.0.0.1:12345", "shop", false) // forceCopy=false
if err != nil {
	return err
}
fmt.Printf("fullcopy=%d changesets=%d changed=%v\n", info.FullcopyCount, info.ChangesetCount, info.Changed)

// 在线槽可能已经切换，务必使用 LivePath() 打开当前副本
rdb, err := xapian.OpenGlass(rep.LivePath())
if err != nil {
	return err
}
defer rdb.Close()
```

| API（`glass` 包） | 说明 |
|---|---|
| `NewReplica(path string) (*Replica, error)` | 打开（必要时创建）副本目录；新目录会得到一个空的在线库和存根 |
| `(*Replica).Replicate(addr, masterDB string, forceCopy bool) (ReplicationInfo, error)` | 与 `addr`（host:port）处的主库同步；`forceCopy=true` 强制整库拷贝；返回传输计数。网络错误/协议错误可重试；本地数据库错误应停止 |
| `(*Replica).SetReaderCloseTime(d time.Duration)` | 在重复应用变更集到在线槽之前等待读者关闭的时间；`NewReplica` 默认 30s；0 关闭等待。读者应在此期间重新打开 |
| `(*Replica).SetTimeout(d time.Duration)` | socket 读写超时；0 表示不超时。超时属于可重试的网络错误 |
| `(*Replica).LivePath() string` | 当前在线槽目录；同步后可能变成 `replica_0`/`replica_1` 中的另一个，请每次重新获取 |
| `(*Replica).RevisionInfo() (string, error)` | 在线库的 uuid+修订号打包字符串；无在线库时返回 `""`（用于请求全量拷贝） |

**守护进程（按间隔持续同步）**：

```go
r, err := glass.NewReplicator("/data/replica/shop", glass.ReplicatorOptions{
	Host:            "127.0.0.1",
	Port:            12345,
	MasterDB:        "shop", // 留空时默认取副本目录的基本名
	Interval:        60 * time.Second,
	ReaderCloseTime: 30 * time.Second,
	Timeout:         10 * time.Second,
	Log:             os.Stderr, // 默认 io.Discard；Verbose=true 打印每一步
})
if err != nil {
	return err
}
// Run 会阻塞；网络错误会记录并在 Interval 后重试，其他错误结束运行。
// OneShot=true 时同步一次后返回。该类型没有 Stop/Context 接口：
// 常驻守护进程建议使用命令行 xapian-replicate，或自行用 Replica 加可控循环。
err = r.Run()
```

`ReplicatorOptions` 字段：`Host`、`Port`（必填）、`MasterDB`、`Interval`、`ReaderCloseTime`、`Timeout`、`OneShot`、`ForceCopy`、`Quiet`、`Verbose`、`Log`（`io.Writer`，默认丢弃）。注意库里 `Interval=0` 表示同步后立即继续循环、`ReaderCloseTime=0` 表示不等待读者，与 `xapian-replicate` 命令的默认值（60s/30s）不同；校验失败（缺 host、端口非法）返回 error。

**命令行**：

```bash
# 一次性同步
xapian-replicate -h 127.0.0.1 -p 12345 -m shop -o /data/replica/shop

# 常驻：每 60s 同步一次；-r 30 读者关闭时间，-t 10 超时秒数，-v 详细输出
xapian-replicate -h 127.0.0.1 -p 12345 -m shop -i 60 -r 30 -t 10 -v /data/replica/shop

# 强制首次整库拷贝、安静模式
xapian-replicate -h 127.0.0.1 -p 12345 -m shop -f -q -o /data/replica/shop
```

全量选项：`-h/--host`、`-p/--port`、`-m/--master`（主库名，默认副本目录基本名）、`-i/--interval`（秒，默认 60）、`-r/--reader-time`（秒，默认 30）、`-t/--timeout`（秒，0 不限）、`-o/--one-shot`、`-f/--force-copy`、`-q/--quiet`、`-v/--verbose`。

### 11.4 在副本上检索与状态

- 副本目录本身不是可直接检索的 glass 库（它带 `XAPIANDB` 存根）：请用 `rep.LivePath()` 得到实际的 `replica_0` 或 `replica_1`，再用 `xapian.OpenGlass` 打开。同步可能切换在线槽，因此每次同步后应重新打开（或重新 `Replica` 后取 `LivePath()`）。
- 副本也在被原地推进（同一在线槽）时，读者可能遇到 `DatabaseModifiedError` 或需要按照 `ReaderCloseTime` 自行关闭再打开。建议：查询进程定期重新打开 `LivePath()`，并在读错误时重试。
- `RevisionInfo()` 可用于比对主从状态（返回打包的 uuid+revision；与原生 `DatabaseReplica` 的格式一致）。

---

## 12. 运维工具：check / compact / 元数据

### 12.1 命令行工具

在仓库根目录构建全部命令：`go build ./cmd/...`；或安装到 `$GOBIN`：`go install github.com/unphp/go-xapian/cmd/...@latest`。

| 命令 | 用法 | 说明 |
|---|---|---|
| `xapian-check` | `xapian-check [-v] DATABASE_DIRECTORY\|SINGLE_FILE` | 逐块检查 glass 数据库：六张表的 B 树不变量、倒排表↔词表、位置↔词表、值流↔统计、版本统计↔文档长度表；有问题时退出码非 0。`-v` 输出进度/统计 |
| `xapian-compact` | `xapian-compact [-b BLOCKSIZE] [-f \| -ff] [-k] [-s] SOURCE DEST` | 把 glass 库重建成新副本：每张表顺序插入重建，无空闲块、无被取代的旧修订。`-b` 输出块大小（2K–64K，2 的幂，默认沿用源）；`-f`/`-ff` 尽量填满块；`-k` 保留源 UUID（只有用副本替换原库时才安全，因为副本按 UUID 识别主库）；`-s`/`--single-file` 输出只读单文件库。目录目标已存在会被拒绝；单文件目标会创建/覆盖 |
| `xapian-remoteserver` | `xapian-remoteserver -db PATH [-tcp ADDR] [-xapian] [-writable]` | 远程数据库服务；默认 net/rpc，`-xapian` 使用 Xapian 线协议；`-writable` 仅在 `-xapian` 下生效且走 `OpenWritable`（自有格式）。glass 库远程写入请用 Go 服务器（见 §10.1） |
| `xapian-replicate-server` | `xapian-replicate-server -parent DIR [-tcp ADDR]` | 复制服务端；`-tcp` 省略时用 stdio 服务一个客户端 |
| `xapian-replicate` | `xapian-replicate -h HOST -p PORT [OPTIONS] REPLICA_DIRECTORY` | 复制客户端/守护进程；选项见 §11.3 |

### 12.2 Go 形式：一致性检查与压缩

```go
import "github.com/unphp/go-xapian/glass"

// 一致性检查：返回发现的问题数；打开/IO 错误通过 error 返回
problems, err := glass.Check("/data/xapian/shop", &glass.CheckOptions{
	Verbose: true,
	Out:     os.Stdout,
})
if err != nil {
	return err
}
if problems != 0 {
	return fmt.Errorf("database has %d problems", problems)
}

// 压缩到新目录：源库在压缩期间不要被写入
if err := glass.Compact("/data/xapian/shop", "/data/xapian/shop-compacted", glass.CompactOptions{
	BlockSize: 0,                    // 沿用源块大小
	Level:     glass.CompactionFull, // 尽量填满块；默认 CompactionStandard
	KeepUUID:  false,                // 默认生成新 UUID；替换原库时才考虑 true
	SingleFile: false,               // true 输出只读单文件库
}); err != nil {
	return err
}
```

- `glass.CompactionLevel`：`CompactionStandard`（默认，重建六张表并释放空闲块）、`CompactionFull`（额外尽量填满块）、`CompactionFuller`（兼容 Xapian 的 FULLER，行为同 Full）。
- 压缩后的库与原库是两个独立数据库；若要用副本替换原库，请停写、替换目录，并注意 UUID 变化会影响复制（副本会重新整库拷贝）。
- 单文件库用 `xapian.Open`/`xapian.OpenGlass` 只读打开；不能写，也不能作为复制主/副本。
- `glass.Check` 只检查、不修复；`glass.Compact` 可用于清理碎片和减少空间。

### 12.3 元数据（Metadata）

根包 `Database.Metadata(key string) string` 只能**读取**元数据（glass 库有效；自有格式返回 `""`）；写入元数据要使用 `glass` 包的 `SetMetadata`：

```go
// 读：任一句柄
fmt.Println(rdb.Metadata("schema_version"))
fmt.Println(rdb.UUID()) // glass 库 UUID（自有格式为 ""）

// 写：用 glass 底层写句柄（不能与根包写句柄同时持有写锁）
gdb, err := glass.OpenWritable("/data/xapian/shop", glass.Options{})
if err != nil {
	return err
}
gdb.SetMetadata("schema_version", "2")
gdb.SetMetadata("owner", "search-team")
if err := gdb.Commit(); err != nil {
	return err
}
if err := gdb.Close(); err != nil {
	return err
}
```

- `glass.OpenWritable(dir, Options{Create: true, BlockSize: 8192, MaxChangesets: 10})` 也可用于创建时指定块大小和保留变更集数；`Options{Create: false}` 只打开已有库。
- 元数据是键值字符串，不会出现在检索结果/词项里；是否使用由业务决定。多库不聚合元数据。根包目前**没有** `Database.SetMetadata`，需要写入时按上面的方式使用 `glass` 包。
- `glass.OpenWritable` 持有写者锁；若根包已有可写句柄，会返回锁错误。设置元数据后需要 `Commit`。

---

## 13. 错误处理

### 13.1 错误类型

- 大多数库错误是 `*xapian.XapianError`，字段 `Type string`（异常类型名，如 `"DatabaseNotFoundError"`）和 `Msg string`（描述）；`Error()` 返回 `xapian: <Type>: <Msg>`，`errors.As` 可取到。
- `xapian.IsTypeError(err, "DatabaseLockError")` 判断 `*XapianError` 的 `Type`（支持包装后的 error）。
- 哨兵错误（`errors.Is` 判断）：`ErrClosed`（句柄已关闭）、`ErrReadOnly`（只读句柄上执行写操作）、`ErrIndexOutOfRange`（结果下标越界）、`ErrRemoteUnsupported`（远程协议不支持该操作）、`ErrKeyMakerNeedsPortedMatcher`（旧求值器上的 KeyMaker/Decider）。

常见 `XapianError.Type` 与处理：

| Type | 典型原因 | 处理 |
|---|---|---|
| `DatabaseNotFoundError` | `Open`/`OpenGlass` 路径不存在或不是数据库 | 检查路径/初始化数据库 |
| `DatabaseExistsError` | `Create` 于已存在的自有格式库 | 改用 `OpenWritable` 或删除旧库 |
| `DatabaseLockError` | 第二个写者打开可写句柄；打开单文件库为写；对 glass 用 `OpenWritable` | 释放已有写句柄；glass 改用 `OpenWritableGlass`；单文件库只能只读 |
| `DatabaseOpeningError` / `DatabaseFormatError` | 文件损坏、格式不符 | 检查磁盘/`xapian-check`，必要时重建 |
| `DatabaseCorruptError` | 读取发现损坏（包含 `glass` 层的 `ErrCorrupt` 等） | 停止使用该库，`xapian-check`；从备份/副本恢复 |
| `DatabaseModifiedError` | 只读句柄在并发写者提交后读到已被回收的块（原生同样会抛） | `Reopen()` 后重试本次读/查（见下） |
| `InvalidArgumentError` | 参数不合法（docid 0、空 term、非法范围、未知词干语言、`DeleteDocumentByTerm` 找不到/匹配多篇等） | 修正调用或输入 |
| `QueryParserError` | 查询串语法错误 | 返回 400/提示用户，不要当内部错误 |
| `DocNotFoundError` | 删除/替换不存在的 docid（主要出现在 glass 后端） | 先判断文档是否存在，或按业务幂等处理 |
| `UnimplementedError` | 如百分比截断 + 按值排序的组合、自有格式上的 advance 功能等 | 换用 glass/去掉不支持组合 |
| `NetworkError` | 远程连接/超时/握手失败 | 重试/告警；检查服务端和 `WithRemoteTimeout` |
| `UnsupportedOperationError` | 存储不支持拼写/同义词表 | 检查数据库类型/路径 |
| `DatabaseError` | 其他数据库级错误（如磁盘/IO） | 记录日志并上报，必要时重启/修复 |

### 13.2 只读与关闭错误

```go
if err := rdb.AddDocument(doc); errors.Is(err, xapian.ErrReadOnly) {
	// 用只读句柄做了写操作：改用可写句柄
}
if _, err := ms.Item(100); errors.Is(err, xapian.ErrIndexOutOfRange) {
	// 下标越界
}
if err := enq.SetQuery(q); errors.Is(err, xapian.ErrClosed) {
	// 句柄已关闭
}
```

### 13.3 并发写者导致 `DatabaseModifiedError` 的重试

```go
func searchWithRetry(enq *xapian.Enquire, db *xapian.Database, first, maxItems uint) (*xapian.MSet, error) {
	for attempt := 0; attempt < 3; attempt++ {
		ms, err := enq.GetMSet(first, maxItems)
		if err == nil {
			return ms, nil
		}
		if !xapian.IsTypeError(err, "DatabaseModifiedError") {
			return nil, err
		}
		// 读到旧修订的块：重开只读句柄后重试
		if _, rerr := db.Reopen(); rerr != nil {
			return nil, rerr
		}
	}
	return nil, fmt.Errorf("query still conflicting after retries")
}
```

- `Reopen` 对只读 glass 句柄有效；对可写句柄不需要（它总是看到自己最新的修订）。重试时请重新执行整个 `GetMSet`（不要只重试部分结果）。
- 并发读写压力下，偶尔出现 `DatabaseModifiedError` 是原生 Xapian 的正常行为；业务侧应把“重开并重试”作为只读查询的标准容错。
- 多库句柄的 `Reopen` 是否传播到分片取决于实现；若使用多库，建议在重试时重新打开触发错误的分片或整个多库组合。

### 13.4 写入/提交错误

- `Commit` 失败表示本次提交未完整落盘；不要假设部分成功。记录错误并停止继续写入（或重建写句柄/检查磁盘）。
- 写句柄长期存活时，如果发生 IO 错误，建议放弃当前句柄并重新打开，确认数据库状态后再继续。
- `DeleteDocument` 在两种格式上“删除不存在的 id”的行为不同（glass 返回 `DocNotFoundError`，自有格式是 no-op）；幂等删除需求可先 `GetDocument` 检查，或把 `DocNotFoundError` 当作成功。

---

## 14. 并发、生命周期与性能建议

### 14.1 线程模型

- **读方法**：`Database` 的读方法可跨 goroutine 安全调用（只读句柄或写句柄均可）。本地 glass 读并发由内部锁保护；多个进程/句柄也可同时只读打开同一个库。
- **写方法**：写句柄持有进程内独占写锁；除非你自行加锁，请把写操作（`AddDocument`、`ReplaceDocument`、`DeleteDocument`、`Commit` 等）限制在单个 goroutine（或外层 `sync.Mutex`）中执行。一个进程内第二个可写句柄也会因磁盘锁失败。
- **辅助对象**：`QueryParser`、`Enquire`、`MSet`、`Document`、`TermGenerator`、`Stem` 不是设计为多 goroutine 共享的可变对象；请每个 goroutine/每个请求使用自己的实例（`Query` 是不可变的，可在多个 `Enquire` 间共享；`RSet` 与 `ValueCountMatchSpy` 内部有锁，但把同一个 spy 挂到多个并发查询仍需按业务理解累积语义）。
- **生命周期**：`Enquire` 绑定数据库；关闭数据库前先关闭 `MSet`/`Enquire`/文档句柄；`MSet.Document(i)` 返回的文档在 `MSet` 关闭后仍可读取（只要数据库未关闭），但用完请 `Close()`。句柄的 `Close()` 幂等。

### 14.2 推荐的读写部署形态

1. **单写者 + 多读者（进程级）**：一个索引维护进程持有可写 glass 句柄，批量写入/删除并定期 `Commit`；Web/查询进程持有只读句柄。查询进程在检测到新修订（定时 `Reopen`、或收到更新通知）后重开/重试。优点：写锁不争抢；查询无写阻塞。
2. **同进程**：同进程内可同时有写句柄和只读句柄（不同句柄对象），但写操作仍需串行；并发读写可能遇到 `DatabaseModifiedError`，按 §13.3 重试。
3. **查询服务**：常驻只读句柄；每次请求/每个请求组调用 `Reopen()` 以获取最新数据（或按版本判断）。远程服务/多进程部署时注意镜像更新和 `Reopen`。
4. **写入批处理**：`AddDocument`/`ReplaceDocumentByTerm` 会立即反映在当前写句柄上，但只有 `Commit` 才持久化。批量提交比逐篇提交快得多；按业务容忍的“崩溃丢失窗口”选择批次大小（例如 100–1000 篇或每 1–5 秒提交一次）。需要复制的库要保留足够变更集（`SetMaxChangesets`）。

### 14.3 性能实践

- **新项目一律 glass**：glass 使用移植的匹配器，完整支持 KeyMaker/MatchDecider/多库/复制；自有格式只用于兼容旧数据。
- **查询形状**：把过滤条件做成布尔词项（`XCAT...`）或值范围（`price:...`）比在 `MatchDecider` 里逐文档判断更快；宽 OR 查询可评估分页大小和 `SetTimeLimit` 兜底。`SetTopKPruning(true)` 在实测中更慢，保持默认关闭。
- **排序**：按值槽排序用 `SetSortByValue`（等价于 `SetSortByKey` 读取单个值槽）；数值槽存 `SortableSerialise`。避免按 KeyMaker 排序时在回调中做重计算或查库。
- **值槽**：只设置必要的值槽；候选过滤、排序、分面、折叠都需要值槽，但值槽会进入文档和值流存储。
- **提交**：不要每篇文档 `Commit`；大索引任务可按批次提交。`SetAutoCompactThreshold` 仅作用于自有格式库，glass 无需调整；如有大量提交导致磁盘碎片，使用 `xapian-compact`/`glass.Compact` 离线压缩。
- **内存/GC**：本库是纯 Go；只读服务可结合部署环境评估 `GOGC`（例如较高的 GOGC 换取更少 GC、以内存换延迟），本库不修改运行时参数。长期运行的服务避免每次请求重新创建大量 `TermGenerator`/`Stem` 等昂贵对象；按 goroutine 复用。
- **复用对象**：`Enquire` 可以在多次查询间复用（替换 `Query` 即可），但需单 goroutine；`QueryParser` 也可复用（解析器内含少量可变状态，不要并发调用）。`Stem` 创建后可同时绑定到多个 `TermGenerator`/`QueryParser`（只读使用）；关闭前不要再绑定。`TermGenerator` 的位置计数器在多次 `IndexText*`/`SetDocument` 间累计，若要严格的字段位置边界，建议每篇文档/每个字段使用新的生成器或字段前缀（见 §17.2）。
- **查询统计**：`MSet.GetMatchesEstimated()` 在本地 glass 上通常精确；若只取一页，`maxItems` 控制实际返回与读取的文档数。`MatchSpy` 会遍历全部匹配，分面统计成本随匹配数增长。
- **远程**：每次远程调用的序列化/网络开销不可忽略；批量获取或本地打开优先。查询本身在服务端执行，客户端只承担协议往返和结果页读取。

### 14.4 大索引/海量文档

- 使用 `CreateGlass`/`OpenWritableGlass`；同一个写者按批次 `Commit`，定期运行 `xapian-check`。给复制预留空间（变更集文件）。
- 每篇文档尽量复用 `TermGenerator` 配置与 `Stem`；但 `Document` 每篇新建（或小心复用并清空字段——本库不提供公开的 `clear`，建议每篇 `NewDocument`）。
- 不要把整库读入内存；`MSet` 只加载命中页的文档、按需读取 `Data`/`Value`/词项。查询分页配合 `first`/`maxItems`。
- 需要拼写/同义词时注意其表随数据库提交落盘；词典过大时 `GetSpellingSuggestion` 可能变慢（见 §17）。

---
## 15. 完整业务案例：商品搜索

下面的完整程序模拟一个小型中文商品库：写库、建索引、用只读句柄检索，并演示字段查询、布尔过滤、数值范围、按值排序与品牌分面。代码可以直接放入业务项目作为骨架。

### 15.1 数据建模

| 数据 | 索引方式 | 说明 |
|---|---|---|
| SKU | `AddBooleanTerm("Q" + SKU)` | 唯一键，用于 upsert / 按词项删除 |
| 标题 | `IndexTextWithPrefix(title, 1, "T")`（字段词项）+ `IndexText(title+" "+category, 1)`（默认全文） | 支持 `title:...` 精确字段查询与普通全文查询 |
| 分类、品牌 | `AddBooleanTerm("XCAT"+分类)`、`AddBooleanTerm("XBRAND"+品牌)` | 布尔过滤，大小写保持 |
| 是否在售 | `AddBooleanTerm("XINyes")` | 布尔过滤（仅当为真时添加词项） |
| 价格 | `AddValue(2, string(SortableSerialise(price)))` | 数值排序与 `price:lo..hi` 范围 |
| 上架日期 | `AddValue(3, "YYYYMMDD")` | 日期排序与 `date:lo..hi` 范围 |
| 分类/品牌展示 | `AddValue(0, 分类)`、`AddValue(1, 品牌)` | 分面与折叠用值槽 |
| 完整商品 JSON | `SetData(json)` | 结果页读取原始记录 |

中文索引使用 `NewStem("chinese")` + `TermGeneratorCjkNgram`；查询使用同一词干器 + `FlagCjkNgram`。数值与日期分别用数字/日期范围处理器。

### 15.2 完整代码

```go
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/unphp/go-xapian"
)

type product struct {
	SKU      string  `json:"sku"`
	Title    string  `json:"title"`
	Category string  `json:"category"`
	Brand    string  `json:"brand"`
	Price    float64 `json:"price"`
	OnSale   string  `json:"onSale"` // YYYYMMDD
	InStock  bool    `json:"inStock"`
}

func main() {
	dir, err := os.MkdirTemp("", "go-xapian-shop-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dbPath := filepath.Join(dir, "shop.glass")

	products := []product{
		{"SKU-1001", "华为 Mate 70 手机", "手机", "华为", 5999, "20261101", true},
		{"SKU-1002", "苹果 iPhone 16 手机", "手机", "苹果", 6999, "20260920", true},
		{"SKU-2001", "机械键盘 青轴 87 键", "外设", "Keychron", 299, "20260115", true},
		{"SKU-2002", "无线鼠标 静音 办公", "外设", "罗技", 129, "20260302", false},
	}
	if err := buildShop(dbPath, products); err != nil {
		log.Fatal(err)
	}
	for _, qs := range []string{
		"手机 cat:手机 in:yes price:1000..7000",
		"title:机械",
		"键盘",
	} {
		if err := searchShop(dbPath, qs); err != nil {
			log.Fatal(err)
		}
	}
}

// buildShop 建库并写入全部商品（演示可重复执行的 upsert 管线）。
func buildShop(path string, products []product) error {
	db, err := xapian.OpenWritableGlass(path)
	if err != nil {
		return err
	}
	defer db.Close()

	// 若计划启用复制，应在第一次提交前保留变更集（本例仅预留配置）
	if err := db.SetMaxChangesets(20); err != nil {
		return err
	}

	stem, err := xapian.NewStem("chinese") // 简体/繁体/全角/半角归一化
	if err != nil {
		return err
	}
	defer stem.Close()

	for _, p := range products {
		if err := indexProduct(db, stem, p); err != nil {
			return err
		}
	}
	return db.Commit()
}

func indexProduct(db *xapian.Database, stem *xapian.Stem, p product) error {
	doc, err := xapian.NewDocument()
	if err != nil {
		return err
	}
	defer doc.Close()

	tg, err := xapian.NewTermGenerator()
	if err != nil {
		return err
	}
	defer tg.Close()
	if err := tg.SetStemmer(stem); err != nil {
		return err
	}
	if err := tg.SetFlags(xapian.TermGeneratorCjkNgram); err != nil {
		return err
	}
	if err := tg.SetDocument(doc); err != nil {
		return err
	}
	// 标题同时进入字段词项 T*（供 title: 查询）与默认全文索引
	if err := tg.IndexTextWithPrefix(p.Title, 1, "T"); err != nil {
		return err
	}
	if err := tg.IndexText(p.Title+" "+p.Category, 1); err != nil {
		return err
	}

	// 布尔过滤/唯一键词项：大小写保持原样，不做词干
	if err := doc.AddBooleanTerm("Q" + p.SKU); err != nil {
		return err
	}
	if err := doc.AddBooleanTerm("XCAT" + p.Category); err != nil {
		return err
	}
	if err := doc.AddBooleanTerm("XBRAND" + p.Brand); err != nil {
		return err
	}
	if p.InStock {
		if err := doc.AddBooleanTerm("XINyes"); err != nil {
			return err
		}
	}

	// 值槽：0 分类、1 品牌、2 价格（排序编码）、3 上架日期（YYYYMMDD）
	if err := doc.AddValue(0, p.Category); err != nil {
		return err
	}
	if err := doc.AddValue(1, p.Brand); err != nil {
		return err
	}
	price, err := xapian.SortableSerialise(p.Price)
	if err != nil {
		return err
	}
	if err := doc.AddValue(2, string(price)); err != nil {
		return err
	}
	if err := doc.AddValue(3, p.OnSale); err != nil {
		return err
	}

	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := doc.SetData(string(data)); err != nil {
		return err
	}

	// 按 SKU 唯一键 upsert：重复执行不会产生重复文档
	_, err = db.ReplaceDocumentByTerm("Q"+p.SKU, doc)
	return err
}

func searchShop(path, queryText string) error {
	db, err := xapian.OpenGlass(path)
	if err != nil {
		return err
	}
	defer db.Close()

	stem, err := xapian.NewStem("chinese")
	if err != nil {
		return err
	}
	defer stem.Close()

	qp, err := xapian.NewQueryParser()
	if err != nil {
		return err
	}
	defer qp.Close()
	if err := qp.SetDatabase(db); err != nil {
		return err
	}
	if err := qp.SetStemmer(stem); err != nil {
		return err
	}
	if err := qp.SetStemmingStrategy(xapian.StemSome); err != nil {
		return err
	}
	if err := qp.AddPrefix("title", "T"); err != nil {
		return err
	}
	if err := qp.AddBooleanPrefix("cat", "XCAT", true); err != nil {
		return err
	}
	if err := qp.AddBooleanPrefix("brand", "XBRAND", true); err != nil {
		return err
	}
	if err := qp.AddBooleanPrefix("in", "XIN", false); err != nil {
		return err
	}
	if err := qp.AddValueRangeProcessor(xapian.NewNumberValueRangeProcessor(2, "price:")); err != nil {
		return err
	}
	if err := qp.AddValueRangeProcessor(xapian.NewDateValueRangeProcessor(3, "date:")); err != nil {
		return err
	}

	q, err := qp.Parse(queryText, xapian.FlagDefault|xapian.FlagCjkNgram)
	if err != nil {
		return fmt.Errorf("parse %q: %w", queryText, err) // QueryParserError 应作为输入错误返回给调用方
	}
	defer q.Close()

	enq, err := xapian.NewEnquire(db)
	if err != nil {
		return err
	}
	defer enq.Close()
	if err := enq.SetQuery(q); err != nil {
		return err
	}

	// 演示按上架日期升序（值槽 3 为 YYYYMMDD）；省略这一行则按相关度排序。
	if err := enq.SetSortByValue(3, false); err != nil {
		return err
	}

	brandSpy := xapian.NewValueCountMatchSpy(1) // 品牌分面
	if err := enq.AddMatchSpy(brandSpy); err != nil {
		return err
	}

	ms, err := enq.GetMSet(0, 10)
	if err != nil {
		return err
	}
	defer ms.Close()

	fmt.Printf("\nquery %q: matches=%d page=%d\n", queryText, ms.GetMatchesEstimated(), ms.Len())
	for i := 0; i < ms.Len(); i++ {
		r, err := ms.Item(i)
		if err != nil {
			return err
		}
		doc, err := ms.Document(i)
		if err != nil {
			return err
		}
		data, _ := doc.Data()
		priceRaw, _ := doc.Value(2)
		doc.Close()
		fmt.Printf("#%d docid=%d weight=%.3f percent=%d price=%.2f data=%s\n",
			i+1, r.DocID, r.Weight, r.Percent,
			xapian.SortableUnserialise([]byte(priceRaw)), data)
	}
	fmt.Printf("brand facets (total=%d):", brandSpy.Total())
	for _, fv := range brandSpy.TopValues(5) {
		fmt.Printf(" %s=%d", fv.Value, fv.Count)
	}
	fmt.Println()
	return nil
}
```

运行结果（顺序取决于日期排序/相关度实现）：

```text
query "手机 cat:手机 in:yes price:1000..7000": matches=2 page=2
#1 docid=2 weight=1.384 percent=100 price=6999.00 data={"sku":"SKU-1002","title":"苹果 iPhone 16 手机",...}
#2 docid=1 weight=1.384 percent=100 price=5999.00 data={"sku":"SKU-1001","title":"华为 Mate 70 手机",...}
brand facets (total=2): 华为=1 苹果=1

query "title:机械": matches=1 page=1
#1 docid=3 weight=1.821 percent=100 price=299.00 data={"sku":"SKU-2001","title":"机械键盘 青轴 87 键",...}
brand facets (total=1): Keychron=1

query "键盘": matches=1 page=1
#1 docid=3 weight=2.736 percent=100 price=299.00 data={"sku":"SKU-2001","title":"机械键盘 青轴 87 键",...}
brand facets (total=1): Keychron=1
```

### 15.3 案例中的重要设计点

1. **字段与全文分开**：标题同时以 `T` 前缀词项和默认全文词项索引。`title:机械` 走字段精确匹配（仍做 CJK 分词），普通查询 `机械键盘` 走默认全文。前缀在索引与查询两侧必须一致。
2. **过滤条件用布尔词项**：`cat:`、`brand:`、`in:` 是布尔过滤，不参与 BM25 权重；比在 `MatchDecider` 中遍历文档快，也更符合 Xapian 的查询优化路径。
3. **值范围与排序共用值槽**：价格槽既用于 `price:1000..7000` 数值范围，也可用于 `SetSortByValue(2, ...)` 排序；本例为了展示日期排序而按槽位 3 排序。范围查询和排序都依赖值槽中存的是 `SortableSerialise`/`YYYYMMDD`。
4. **分面统计与结果页分离**：`brandSpy` 在所有匹配文档上统计（本地 glass），`GetMSet(0, 10)` 只返回前 10 条。若需要“所有匹配商品总数”，用 `ms.GetMatchesEstimated()`；若用了折叠/截断，用 `ms.GetUncollapsedMatchesEstimated()` 看折叠前数量。
5. **upsert 键**：`Q`+SKU 是唯一键；`ReplaceDocumentByTerm` 重复执行更新同一文档，不会造成重复数据，便于从上游重复消费消息。**不要**往同一个文档写两个相同的唯一键（或者让两个文档共用同一个 SKU）。
6. **错误分层**：`qp.Parse` 的 `QueryParserError` 是用户输入错误（返回 400/提示）；`OpenGlass` 的 `DatabaseNotFoundError`、`DatabaseLockError` 是部署/生命周期错误（告警、重试/修复）。
7. **写句柄只在构建索引时打开**：`buildShop` 提交后立即关闭写句柄；搜索函数每次用只读句柄打开。真实服务可以把只读句柄常驻，并用 `Reopen` 刷新（见 §14）。
8. **可扩展方向**：需要“相关搜索”时按 §8 收集前几条结果做 ESet；需要拼写提示时在索引时加 `TermGeneratorSpelling`（对纯中文场景可只为英文词建立词典），查询时打开 `FlagSpellingCorrection`；需要复制时启用 `SetMaxChangesets` 并按 §11 部署。

### 15.4 业务集成清单

- [ ] 明确数据建模：全文词项（字段/默认）、布尔过滤词项、值槽（排序/范围/分面/折叠）分别有哪些。
- [ ] 统一词干与分词：索引与查询使用同一 `Stem`、同一前缀、同一 CJK 标志。
- [ ] 写入口唯一：一个写者/进程；批量 `Commit`；处理 `DatabaseLockError`。
- [ ] 查询入口：`QueryParserError` 与内部错误分开；对 `DatabaseModifiedError` 重开重试；超时/分页有上限。
- [ ] 监控：`xapian-check` 定期运行；复制滞后（应用侧定时 `Replicate` 或使用 `xapian-replicate` 守护进程）；磁盘空间（变更集）。
- [ ] 安全：远程协议无认证/TLS，限制监听地址；GPL 许可义务明确。

---
## 16. API 速查表

以下列出根包 `github.com/unphp/go-xapian` 的全部导出函数（36 个）与方法（111 个），便于按名字查找；详细用法见对应章节。`go doc <符号>` 可查看每个符号的中英双语注释原文。

### 16.1 顶层函数（36 个）

| 函数 | 作用 | 章节 |
|---|---|---|
| `Version() string` | 返回兼容的 Xapian API 级别与纯 Go 引擎版本字符串（如 `"2.2.1-purego"`） | §1 |
| `Create(path) (*Database, error)` | 创建自有格式库（已存在则失败） | §2.2 |
| `OpenWritable(path) (*Database, error)` | 打开/创建自有格式库（可写） | §2.2 |
| `Open(path) (*Database, error)` | 只读打开已有库（自动识别格式） | §2.2 |
| `CreateGlass(path) (*Database, error)` | 打开/创建 glass 库（可写） | §2.2 |
| `OpenWritableGlass(path) (*Database, error)` | 打开/创建 glass 库（可写） | §2.2 |
| `OpenGlass(path) (*Database, error)` | 只读打开 glass 库 | §2.2 |
| `NewDatabase() (*Database, error)` | 空的多库只读句柄 | §9 |
| `NewDocument() (*Document, error)` | 新建空文档 | §3.2 |
| `NewEnquire(db *Database) (*Enquire, error)` | 创建检索器 | §5 |
| `NewQueryParser() (*QueryParser, error)` | 创建查询解析器 | §4 |
| `NewRSet() *RSet` | 创建相关文档集合 | §8 |
| `NewStem(language string) (*Stem, error)` | 创建词干器（`english`/`chinese`/`none`） | §3.4 |
| `NewTermGenerator() (*TermGenerator, error)` | 创建文本索引器 | §3.3 |
| `NewValueCountMatchSpy(slot ValueSlot) *ValueCountMatchSpy` | 创建值槽计数 spy（分面） | §6 |
| `NewStringValueRangeProcessor(slot ValueSlot, str string) *RangeProcessor` | 字符串值范围处理器 | §4.5 |
| `NewNumberValueRangeProcessor(slot ValueSlot, str string) *NumberRangeProcessor` | 数值范围处理器（槽内存 SortableSerialise） | §4.5 |
| `NewDateValueRangeProcessor(slot ValueSlot, str string) *DateRangeProcessor` | 日期范围处理器（槽内存 YYYYMMDD） | §4.5 |
| `CombineQuery(op QueryOp, a, b *Query) (*Query, error)` | 组合两个查询 | §4.8 |
| `SortableSerialise(value float64) ([]byte, error)` | 数值排序编码（error 恒为 nil） | §3.5 |
| `SortableUnserialise(data []byte) float64` | 数值排序解码 | §3.5 |
| `WithESetFlags(flags int) ESetOption` | 设置 ESet 扩展标志 | §8 |
| `WithESetMinWeight(min float64) ESetOption` | 设置 ESet 最小权重 | §8 |
| `WithRemoteTimeout(d time.Duration) RemoteOption` | 设置远程超时 | §10 |
| `IsTypeError(err error, subtype string) bool` | 判断 `*XapianError.Type` | §13 |
| `ServeRemote(db *Database, rwc io.ReadWriteCloser) error` | 在流上服务一个 net/rpc 客户端 | §10.3 |
| `ServeRemoteStdio(db *Database) error` | 在 stdin/stdout 服务一个 net/rpc 客户端 | §10.3 |
| `ServeXapianWire(db *Database, rwc io.ReadWriteCloser) error` | 在流上服务一个 Xapian 协议客户端 | §10.1 |
| `ServeXapianWireStdio(db *Database) error` | 在 stdin/stdout 服务一个 Xapian 协议客户端 | §10.1 |
| `ListenXapianWire(db *Database, addr string) error` | 监听 TCP 服务 Xapian 协议客户端 | §10.1 |
| `OpenRemoteTCP(host string, port int, opts ...RemoteOption) (*Database, error)` | 连接 net/rpc 远程服务（只读） | §10.3 |
| `OpenRemoteProg(program string, args []string, opts ...RemoteOption) (*Database, error)` | 启动 net/rpc 子进程服务（只读） | §10.3 |
| `OpenRemoteConn(rwc io.ReadWriteCloser) (*Database, error)` | 包装已有 net/rpc 流（只读） | §10.3 |
| `OpenRemoteXapian(host string, port int, opts ...RemoteOption) (*Database, error)` | 连接 Xapian 线协议服务（只读） | §10.2 |
| `OpenRemoteXapianWritable(host string, port int, opts ...RemoteOption) (*Database, error)` | 连接 Xapian 线协议服务（可写） | §10.2 |
| `OpenRemoteXapianProg(program string, args []string, opts ...RemoteOption) (*Database, error)` | 启动 Xapian 协议子进程服务（只读） | §10.2 |

### 16.2 类型一览（38 个）

| 类型 | 说明 | 章节 |
|---|---|---|
| `Database` | 数据库句柄（只读/可写/多库/远程） | §2、§9、§10 |
| `Document` | 文档：数据块、词项、值槽 | §3.2 |
| `TermGenerator` | 文本分词/索引器 | §3.3 |
| `Stem` | 词干器 | §3.4 |
| `QueryParser` | 查询串解析器 | §4 |
| `Query` | 不可变查询对象 | §4.8 |
| `QueryOp` | 查询运算符常量类型 | §4.8 |
| `QueryParserFlag` | QueryParser 标志位类型 | §4.3 |
| `Enquire` | 检索器 | §5 |
| `MSet` | 结果集（不可变） | §5 |
| `Result` | 单条结果摘要：`DocID`、`Weight`、`Percent`、`CollapseCount` | §5.1 |
| `ESet` | 扩展词集合 | §8 |
| `ESetItem` | 扩展词/权重：`Term`、`Weight` | §8 |
| `ESetOption` | GetESet 选项（`WithESetFlags`/`WithESetMinWeight`） | §8 |
| `RSet` | 相关文档集合 | §8 |
| `MatchSpy` | 匹配统计回调接口 | §5.6 |
| `ValueCountMatchSpy` | 值槽分面统计 spy | §6 |
| `FacetValue` | 分面条目：`Value`、`Count` | §6 |
| `MatchDecider` | 文档过滤接口 | §5.5 |
| `MatchDeciderFunc` | MatchDecider 的函数适配器 | §5.5 |
| `KeyMaker` | 排序键接口 | §5.2 |
| `KeyMakerFunc` | KeyMaker 的函数适配器 | §5.2 |
| `ValueSlot` | 值槽编号 `uint32` 的别名 | §2、§3 |
| `PostingEntry` | 倒排表条目：`DocID`、`Wdf` | §3.7 |
| `Spelling` | 拼写词条：`Word`、`Freq` | §7.1 |
| `TermGeneratorFlag` | TermGenerator 标志位类型 | §3.3 |
| `StemmingStrategy` | 查询词干策略（5 个常量） | §3.4 |
| `StopStrategy` | 停用词策略（3 个常量） | §4.6 |
| `FieldProcessor` | 字段处理器接口 | §4.4.2 |
| `ValueRangeProcessor` | 值范围处理器接口 | §4.5 |
| `RangeProcessor` | 字符串值范围处理器 | §4.5 |
| `NumberRangeProcessor` | 数值范围处理器 | §4.5 |
| `DateRangeProcessor` | 日期范围处理器 | §4.5 |
| `RemoteOption` | 远程连接选项 | §10 |
| `RemoteStats` | net/rpc 内部统计载荷（一般无需直接用） | §10.3 |
| `RemoteTermInfoReply` | net/rpc 内部词项统计载荷（一般无需直接用） | §10.3 |
| `RemoteGetDocReply` | net/rpc 内部文档读取载荷（一般无需直接用） | §10.3 |
| `XapianError` | 库错误（`Type`、`Msg`） | §13 |

`BadValueSlot` 是保留值槽 `0xffffffff`；`ValueSlot` 为 `uint32` 别名。

### 16.3 方法速查（按类型，共 111 个）

#### Database（33）

| 方法 | 作用 |
|---|---|
| `AddDatabase(other *Database) error` | 追加只读分片（多库，§9） |
| `AddDocument(doc *Document) (uint, error)` | 追加文档并返回 docid（§3.6） |
| `AddSpelling(word string, freqInc ...uint32) error` | 增加拼写词频（§7.1） |
| `AddSynonym(term, synonym string) error` | 添加同义词（§7.3） |
| `AllTerms() []string` | 全部词项（升序） |
| `ClearSynonyms(term string) error` | 清空某词项同义词 |
| `Close()` | 释放句柄/写锁（§2.2） |
| `CollectionFrequency(term string) uint64` | 词项 wdf 总和 |
| `Commit() error` | 提交写事务（§2.2） |
| `DeleteDocument(docID uint) error` | 按 docid 删除（§3.6） |
| `DeleteDocumentByTerm(uniqueTerm string) error` | 按唯一词项删除 |
| `DocCount() (uint, error)` | 文档数 |
| `GetDocument(docID uint) (*Document, error)` | 取文档 |
| `GetSpellingSuggestion(word string, maxEditDistance ...uint) (string, error)` | 拼写建议（§7.1） |
| `Glass() bool` | 是否 glass 句柄 |
| `Metadata(key string) string` | 读元数据（glass，§12.3） |
| `NumShards() int` | 分片数（§9） |
| `PositionList(docID uint, term string) ([]uint32, error)` | 词项位置列表（§3.7） |
| `PostList(term string) []PostingEntry` | 倒排表（§3.7） |
| `RemoveSpelling(word string, freqDec ...uint32) (uint, error)` | 减少拼写词频（§7.1） |
| `RemoveSynonym(term, synonym string) error` | 移除同义词 |
| `Reopen() (bool, error)` | 只读句柄重读数据库（§13.3） |
| `ReplaceDocument(docID uint, doc *Document) error` | 按 docid 替换 |
| `ReplaceDocumentByTerm(uniqueTerm string, doc *Document) (uint, error)` | 按词项 upsert（§3.6） |
| `SetAutoCompactThreshold(deltaBytes uint64) error` | 自有格式压缩阈值（§2.2） |
| `SetMaxChangesets(n uint32) error` | 复制变更集保留数（§11） |
| `Spellings() ([]Spelling, error)` | 全部拼写词条 |
| `SynonymKeys(prefix ...string) ([]string, error)` | 有同义词的词项键 |
| `Synonyms(term string) ([]string, error)` | 某词项的同义词 |
| `TermExists(term string) bool` | 词项是否存在 |
| `TermFrequency(term string) uint` | 文档频率 |
| `UUID() string` | glass UUID |
| `Writable() bool` | 句柄是否可写 |

#### Document（9）

| 方法 | 作用 |
|---|---|
| `AddBooleanTerm(term string) error` | 添加 wdf=0 的过滤词项（§3.2） |
| `AddTerm(term string, wdfInc uint32) error` | 手动添加词项 |
| `AddValue(slot ValueSlot, value string) error` | 设置值槽 |
| `Close()` | 关闭文档句柄 |
| `Data() (string, error)` | 读数据块 |
| `DocID() uint` | 文档 id |
| `SetData(data string) error` | 设置数据块 |
| `Value(slot ValueSlot) (string, error)` | 读值槽 |
| `ValuesCount() uint32` | 已设置值槽数 |

#### TermGenerator（7）

| 方法 | 作用 |
|---|---|
| `Close()` | 关闭生成器 |
| `IndexText(text string, wdfInc uint32) error` | 索引文本（无前缀，§3.3） |
| `IndexTextWithPrefix(text string, wdfInc uint32, prefix string) error` | 索引文本并加前缀 |
| `SetDatabase(db *Database) error` | 绑定可写数据库（拼写词典） |
| `SetDocument(d *Document) error` | 绑定目标文档 |
| `SetFlags(flags TermGeneratorFlag) error` | 设置标志（覆盖；拼写/CJK） |
| `SetStemmer(s *Stem) error` | 绑定词干器 |

#### Stem（1）：`Close()`

#### QueryParser（14）

| 方法 | 作用 |
|---|---|
| `AddBooleanPrefix(field, prefix string, exclusive bool) error` | 注册布尔过滤字段（§4.4.1） |
| `AddBooleanPrefixProcessor(field string, proc FieldProcessor, exclusive bool) error` | 布尔字段处理器 |
| `AddPrefix(field, prefix string) error` | 注册字段前缀 |
| `AddPrefixProcessor(field string, proc FieldProcessor) error` | 自由文本字段处理器 |
| `AddValueRangeProcessor(proc ValueRangeProcessor) error` | 注册范围处理器（§4.5） |
| `Close()` | 关闭解析器 |
| `GetCorrectedQueryString() string` | 取拼写纠正后的查询串（§7.2） |
| `Parse(queryString string, flags ...QueryParserFlag) (*Query, error)` | 解析查询（§4.1） |
| `SetDatabase(db *Database) error` | 绑定数据库 |
| `SetDefaultOp(op QueryOp) error` | 设置默认运算符（§4.6） |
| `SetStemmer(s *Stem) error` | 设置词干器 |
| `SetStemmingStrategy(s StemmingStrategy) error` | 设置词干策略 |
| `SetStopper(words []string) error` | 设置停用词表 |
| `SetStopperStrategy(strategy StopStrategy) error` | 设置停用词策略 |

#### Query（1）：`Close()`

#### Enquire（17）

| 方法 | 作用 |
|---|---|
| `AddMatchSpy(spy MatchSpy) error` | 注册统计回调（§5.6） |
| `ClearMatchSpies()` | 清空统计回调 |
| `Close()` | 关闭检索器 |
| `GetESet(maxItems uint, rset *RSet, opts ...ESetOption) (*ESet, error)` | 计算扩展词（§8） |
| `GetMSet(first, maxItems uint) (*MSet, error)` | 执行查询取结果页（§5.1） |
| `SetCheckAtLeast(n uint) error` | 兼容设置（§5.4） |
| `SetCollapseKey(slot ValueSlot, collapseMax uint) error` | 折叠（§5.3） |
| `SetCutoff(percentCutoff int, weightCutoff float64) error` | 结果截断（§5.4） |
| `SetExpansionScheme(name string, expandK ...float64) error` | ESet 方案（§8） |
| `SetMatchDecider(decider MatchDecider) error` | 文档过滤（§5.5，glass） |
| `SetQuery(q *Query) error` | 设置查询 |
| `SetSortByKey(sorter KeyMaker, reverse bool) error` | KeyMaker 排序（§5.2，glass） |
| `SetSortByKeyThenRelevance(sorter KeyMaker, reverse bool) error` | 先 key 后相关度 |
| `SetSortByRelevanceThenKey(sorter KeyMaker, reverse bool) error` | 先相关度后 key |
| `SetSortByValue(slot ValueSlot, reverse bool) error` | 值槽排序 |
| `SetTimeLimit(seconds float64) error` | 匹配超时（§5.4） |
| `SetTopKPruning(on bool) error` | 上界剪枝开关（§5.4） |

#### MSet（8）：`Item(i)`、`Document(i)`、`Len()`、`GetMatchesEstimated()`、`GetMatchesLowerBound()`、`GetMatchesUpperBound()`、`GetUncollapsedMatchesEstimated()`、`Close()`

#### ESet（5）：`Item(i)`、`Len()`、`Terms()`、`EBound()`、`Close()`

#### RSet（5）：`AddDocument(docID)`、`RemoveDocument(docID)`、`Contains(docID)`、`Size()`、`Documents()`

#### ValueCountMatchSpy（5）：`Match(doc, weight)`、`Slot()`、`Total()`、`Values()`、`TopValues(maxValues)`

#### 范围处理器（3）

| 方法 | 作用 |
|---|---|
| `(*RangeProcessor).CheckRange(b, e string) (QueryOp, ValueSlot, string, string, bool)` | 字符串范围处理（§4.5） |
| `(*NumberRangeProcessor).CheckRange(b, e string) (...)` | 数值范围处理 |
| `(*DateRangeProcessor).CheckRange(b, e string) (...)` | 日期范围处理 |

#### 适配器与错误（3）

| 方法 | 作用 |
|---|---|
| `(KeyMakerFunc).Key(doc *Document) string` | 函数实现 KeyMaker |
| `(MatchDeciderFunc).Match(doc *Document) bool` | 函数实现 MatchDecider |
| `(*XapianError).Error() string` | 错误文本 `xapian: <Type>: <Msg>` |

### 16.4 常量与变量

**QueryOp**：`OpAnd`(0)、`OpOr`(1)、`OpAndNot`(2)、`OpXor`(3)、`OpAndMaybe`(4)、`OpFilter`(5)、`OpNear`(6)、`OpPhrase`(7)、`OpValueRange`(8)、`OpScaleWeight`(9)、`OpEliteSet`(10)、`OpValueGe`(11)、`OpValueLe`(12)、`OpSynonym`(13)、`OpWildcard`(15)、`OpEditDistance`(16)。

**QueryParserFlag**：见 §4.3 表。**StemmingStrategy**：`StemNone`、`StemSome`、`StemAll`、`StemAllZ`、`StemSomeFullPos`（§3.4）。**StopStrategy**：`StopNone`、`StopAll`、`StopStemmed`（§4.6）。**TermGeneratorFlag**：`TermGeneratorSpelling`(128)、`TermGeneratorCjkNgram`(2048)。**ESet 标志**：`ExpandIncludeQueryTerms`(1)、`ExpandUseExactTermFreq`(2)。**查询标志**：`FlagDefault` = `FlagPhrase | FlagBoolean | FlagLovehate`。

**变量**：`ErrClosed`、`ErrReadOnly`、`ErrIndexOutOfRange`、`ErrRemoteUnsupported`、`ErrKeyMakerNeedsPortedMatcher`（§13.1）。

### 16.5 glass 包常用入口

普通业务通常只用根包；以下 `glass` 包 API 用于元数据、检查/压缩、复制：

| 符号 | 作用 | 章节 |
|---|---|---|
| `glass.OpenWritable(dir string, opts glass.Options) (*glass.DB, error)` | 低层打开/创建 glass 写句柄；`Options{Create, BlockSize, MaxChangesets}` | §12.3 |
| `(*glass.DB).SetMetadata(key, value string)` | 写入元数据（在 `Commit` 后生效） | §12.3 |
| `(*glass.DB).Commit() error`、`Close() error` | 提交/关闭低层写句柄 | §12.3 |
| `glass.Check(path string, opts *glass.CheckOptions) (uint, error)` | 结构与跨表一致性检查；返回问题数 | §12.2 |
| `glass.Compact(src, dst string, opts glass.CompactOptions) error` | 压缩/重建数据库 | §12.2 |
| `glass.Options` / `glass.CheckOptions` / `glass.CompactOptions` | 上述调用选项 | §12 |
| `glass.CompactionStandard` / `Full` / `Fuller` | 压缩级别 | §12.2 |
| `glass.IsSingleFile(path string) bool`、`glass.OpenSingleFile(path) (*glass.SingleFile, error)` | 单文件 glass 库识别与只读打开 | §2.1 |
| `glass.ServeReplication(rootDir string, conn net.Conn) error` | 复制服务端 | §11.2 |
| `glass.ServeReplicationWithInfo(rootDir string, conn net.Conn) (glass.ReplicationInfo, error)` | 复制服务端并返回计数 | §11.2 |
| `glass.NewReplica(path string) (*glass.Replica, error)` | 创建/打开副本 | §11.3 |
| `glass.NewReplicator(replicaPath string, opts glass.ReplicatorOptions) (*glass.Replicator, error)` | 创建复制守护进程 | §11.3 |
| `glass.Replica.Replicate(addr, masterDB, forceCopy) (glass.ReplicationInfo, error)` | 执行一次同步 | §11.3 |
| `glass.Replicator.Run() error` | 运行守护进程 | §11.3 |
| `glass.ErrDatabaseModified`、`glass.ErrReplicationProtocol`、`glass.ErrReplicationFailed` | 低层错误哨兵 | §11、§13 |
| 其余（`Table`、`Cursor`、`PostList`、编解码辅助等） | 底层存储实现，供需要直接操作 glass 表的高级场景；用 `go doc` 查看 | — |

---

## 17. 已知限制与注意事项

### 17.1 格式与写入

- **自有格式仅用于兼容**：`Create`/`OpenWritable` 产生本包自有格式（非 glass）；它没有 glass 的完整高级匹配能力（KeyMaker/MatchDecider 会被忽略且不报错）、不支持复制/元数据读取（`Metadata` 返回 `""`、`UUID` 返回 `""`）。新业务请一律使用 `CreateGlass`/`OpenWritableGlass`/`OpenGlass`，`OpenWritable` 也只接受自有格式（对 glass 返回 `DatabaseLockError`）。
- **根包没有 `SetMetadata`**：根包 `Database.Metadata` 只能读；写入元数据要使用 `glass.OpenWritable(...).SetMetadata`（见 §12.3）。
- **单文件 glass 库只读**：`xapian-compact -s` 生成的是只读单文件库，写入函数返回 `DatabaseLockError`；也不能作为复制主/副本。
- **写锁非阻塞**：同一时间一个写者；第二个写者立即得到 `DatabaseLockError`。读句柄可以并存。
- **`DeleteDocument` 差异**：glass 后端删除不存在的 docid 返回 `DocNotFoundError`；自有格式是 no-op（见 §3.6）。
- **没有事务/回滚 API**：只有 `Commit` 批次；`Commit` 失败请按错误处理。未提交的写入在 `Close`/崩溃时丢失。

### 17.2 功能缺口

- **词干器**只实现了 `english`、`chinese`（扩展）和 `none`；其它语言（法语/德语/俄语等 Snowball）返回 `InvalidArgumentError`。需要时可关闭词干化（`StemNone`）或按业务自行预归一化。
- **没有 PostingSource / ValueSetMatchDecider**：支持通用 `MatchDecider` 过滤和自定义 `MatchSpy` 统计，但没有自定义 score 的 PostingSource，也没有按值集合过滤的专用类（可用 `MatchDecider` 读取值槽实现）。ESet 没有 `ExpandDecider` 回调，需要在应用层过滤 `ESet.Terms()`。
- **Query/MSet 序列化**：除了 Xapian 远程协议（以及 net/rpc 的存储转发）外，没有公开的 Query 序列化/反序列化或 MSet 序列化 API，也没有 `reconstruct_text`。跨进程请用远程接口。
- **权重方案**：固定为 BM25 类加权，不支持在 `Enquire` 上选择其它权重方案（BM25+、PL2 等）；查询扩展 ESet 支持 `prob`/`bo1`。
- **多词同义词组**：项目 README 仍将多词同义词组列为未实现/限制；当前查询解析器里有对含空格同义词键的贪婪匹配代码（已验证 `AddSynonym("new york", "nyc")` + `FlagAutoMultiwordSynonyms` 可展开为基础场景），但未纳入官方回归向量，重叠/最长匹配等边界请业务侧自测后再依赖。
- **TermGenerator 的高级控制**：本 Go 绑定没有暴露 `increase_termpos`/`get_termpos`/`index_text_without_positions`/`set_max_word_length` 等原生 TermGenerator 的时间/字段间隙控制；字段分隔可通过字段前缀（`IndexTextWithPrefix`）实现，避免跨字段短语命中；每篇文档建议使用独立 `TermGenerator` 以免位置累计影响相邻字段的短语判定。
- **没有 TermGenerator 的停用词/自定义 Stopper**；停用词只在 QueryParser 侧（`SetStopper`）提供。
- **远程功能有限**：Xapian 线协议服务端不支持 match spy、KeyMaker（仅值槽排序）、折叠、百分比/权重阈值、非默认 docid_order、元数据、`reconstruct_text`；远程查询只返回请求页，复杂摘要在本地做。net/rpc 协议仅 Go 间使用且本质是只读句柄。
- **单文件库、复制**：见 §17.1 与 §11。`Replicator` 没有停止/取消接口；常驻进程建议用 `xapian-replicate` 命令或自行循环 `Replica.Replicate`。
- **`xapian-remoteserver -writable`**：走 `OpenWritable`，只支持自有格式；glass 库的远程写请用 Go 服务器（`OpenWritableGlass` + `ListenXapianWire`/`ServeXapianWire`），见 §10.1。
- **自建 SubMatch/Observer 等原生 C++ 扩展点**没有暴露；业务逻辑集中在索引 schema、查询构造（Parser/FieldProcessor/RangeProcessor）、过滤（MatchDecider/布尔词项）、统计（MatchSpy）和结果整形（排序/折叠/截断）层。

### 17.3 多库与远程

- 多库是只读视图；借用分片必须保持打开；`PositionList` 不跨分片聚合；`Metadata`/`UUID` 不适用于多库。多库使用 glass 分片才能获得完整匹配能力。
- 多库/远程上的 `Reopen` 语义不同；遇到 `DatabaseModifiedError` 时重新建立组合/连接或按 §13.3 重试（多库建议重开分片）。
- 远程服务无认证/TLS；限制监听地址，必要时用 VPN/TLS 隧道。设置 `WithRemoteTimeout` 以避免故障时无限等待。
- 远程只适合把查询下推到服务端；需要完整分面/折叠/自定义过滤的业务，应在服务端用本地库执行，并把结果通过自己的 HTTP/gRPC API 暴露（不要直接用受限的 Xapian 远程协议承载所有功能）。

### 17.4 性能与容量

- 拼写建议使用全词典候选过滤+编辑距离；超大词典（如数十万词）下建议测试延迟，或用 `maxEditDistance` 限制距离。`AddSpelling` 单字符被忽略。
- `MatchSpy` 会遍历所有匹配文档（本地 glass）；分面查询命中数很大时成本高。可先用 `SetCutoff`/过滤条件缩小集，或离线下用预聚合值。
- 大 `maxItems` 会读取更多文档、构造更多 `Document` 对象；Web 分页请限制每页大小（例如 ≤100）。
- `SetTopKPruning(true)` 默认关闭，在本引擎上通常更慢；除非有基准数据，否则保持关闭。
- GC/内存：索引与查询大量使用临时对象；高并发服务可评估 `GOGC` 并复用每 goroutine 的 `QueryParser`/`Enquire`/`Stem`。不要跨 goroutine 共享可变的 Enquire/QueryParser。
- 变更集文件会占用磁盘：`SetMaxChangesets(n)` 保留最近 n 个修订；复制落后超过窗口会回退全量拷贝，同时磁盘占用增加；请按复制间隔和磁盘容量选择 n。

### 17.5 许可

本库 GPL-3.0-or-later（含 libxapian 算法的 Go 移植）；详见仓库根目录 `LICENSE`/`NOTICE`。把它链接进分发程序需遵守 GPL；仅服务端使用不触发分发。远程协议（进程边界）可用于与需保持不同许可的客户端交互。

---

*文档版本：2026-12-28。API 以当前 `master` 为准；如与 `go doc` 或源码不一致，以源码/测试为准。*
