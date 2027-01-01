# go-xapian —— 纯 Go 实现的 Xapian 兼容检索引擎

[English](README.md) | **简体中文**

go-xapian 是 [cgo-xapian](https://github.com/unphp/cgo-xapian)（基于 cgo 调用 libxapian C++ 库）的**纯 Go 等价重构**。它保留原版的公开 API，并用纯 Go 实现了 Xapian 的核心能力：与 libxapian 2.2.1 互操作的 glass 磁盘格式、QueryParser、BM25 匹配器、Porter2 词干器、拼写建议、同义词、ESet/查询扩展、值槽分面、多库分片、Xapian 远程协议（服务端与客户端）以及复制。模块只依赖 Go 标准库：无 cgo、无 C++ shim、无第三方包，`CGO_ENABLED=0` 下可交叉编译为单个静态二进制。

- **模块路径**：`github.com/unphp/go-xapian`（Go ≥ 1.23）。原 cgo 模块现为 `github.com/unphp/cgo-xapian`。
- **从 cgo 版迁移**：把 import 路径改到本模块即可，公开 API 保持兼容。读库的 `Open` 可以直接沿用（会自动识别 glass）；原 cgo 版的 `OpenWritable`/`Create` 操作的是 glass，本模块中这两个函数默认读写自有格式，操作 glass 库请改用 `OpenWritableGlass`/`CreateGlass`。本地开发可用 `replace` 指向本目录。
- **磁盘格式**：推荐 glass（`OpenGlass`/`CreateGlass`/`OpenWritableGlass`），可与 libxapian 2.2.1 互相读写；`Open`/`OpenWritable`/`Create` 仍兼容旧版自有格式。
- **使用说明**：[USAGE.zh-CN.md](USAGE.zh-CN.md)（集成指南：五分钟上手、逐方法说明、完整业务案例、运维与限制）。
- **许可证**：**GPL-3.0-or-later**（[LICENSE](LICENSE)、[NOTICE](NOTICE)）。本模块不含 cgo、不链接 libxapian，但包含 libxapian 2.2.1 算法的逐行 Go 移植，属演绎作品，因此整体沿用 GPL；详见[许可](#许可)。

**目录**：[与原版的关系](#与原版的关系) · [快速开始](#快速开始) · [等价性验证](#等价性验证) · [性能](#性能) · [远程协议与复制](#远程协议与复制) · [许可](#许可) · [与原版 Xapian 的差距](#与原版-xapian-的差距) · [升级说明](#升级说明) · [已知限制](#已知限制)

## 与原版的关系

| | [cgo-xapian](https://github.com/unphp/cgo-xapian)（原版） | go-xapian（本项目） |
|---|---|---|
| 实现 | cgo + C++ shim + libxapian.so + libstdc++ | 纯 Go |
| 构建 | g++、libxapian 头文件/库、rpath、LD_LIBRARY_PATH | `CGO_ENABLED=0 go build ./...` |
| 磁盘格式 | Xapian glass（`*.glass`） | 读写 glass（`OpenGlass`/`CreateGlass`/`OpenWritableGlass`）；`Create`/`OpenWritable` 默认写自有格式 |
| 公开 API | `github.com/unphp/cgo-xapian` | 保留 cgo 版公开 API（需改 import 路径），另加拼写/同义词/ESet/分片/远程/复制 |
| 跨平台 | 需要目标平台的 libxapian 工具链 | linux/amd64、linux/arm64、windows/amd64、darwin/arm64、freebsd 等已实测可编译 |

> `Create`/`OpenWritable` 创建的是本包自有格式（非 glass）；glass 库（包括已有的原生库）用 `OpenGlass`/`Open` 打开、用 `CreateGlass`/`OpenWritableGlass` 写入。新项目建议统一使用 glass，见 [USAGE.zh-CN.md](USAGE.zh-CN.md) 第 2 节。

## 快速开始

```bash
go get github.com/unphp/go-xapian@latest
```

下面程序用 glass 格式建库、索引 1 篇文档并查询。更多内容（格式选择、写入、QueryParser、Enquire/MSet、分面、拼写/同义词、ESet、多库、远程、复制、运维工具与错误处理）见 [USAGE.zh-CN.md](USAGE.zh-CN.md)。

```go
package main

import (
	"fmt"
	"log"

	xapian "github.com/unphp/go-xapian"
)

func main() {
	// 写句柄：不存在则创建 glass 库（同一时间只允许一个写者）
	wdb, err := xapian.OpenWritableGlass("demo.glass")
	if err != nil {
		log.Fatal(err)
	}
	tg, err := xapian.NewTermGenerator()
	if err != nil {
		log.Fatal(err)
	}
	doc, err := xapian.NewDocument()
	if err != nil {
		log.Fatal(err)
	}
	if err := tg.SetDocument(doc); err != nil {
		log.Fatal(err)
	}
	if err := tg.IndexText("Xapian search engine in pure Go", 1); err != nil {
		log.Fatal(err)
	}
	if _, err := wdb.AddDocument(doc); err != nil {
		log.Fatal(err)
	}
	doc.Close()
	tg.Close()
	if err := wdb.Commit(); err != nil { // 不 Commit 的数据不会落盘
		log.Fatal(err)
	}
	wdb.Close() // 释放写者锁

	// 读句柄
	rdb, err := xapian.OpenGlass("demo.glass")
	if err != nil {
		log.Fatal(err)
	}
	defer rdb.Close()

	qp, err := xapian.NewQueryParser()
	if err != nil {
		log.Fatal(err)
	}
	defer qp.Close()
	q, err := qp.Parse("xapian")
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
	fmt.Printf("matches ≈ %d, returned %d\n", ms.GetMatchesEstimated(), ms.Len())
}
```

## 等价性验证

> 2026-12 的审计以本地编译的 libxapian 2.2.1 为基准逐文件核对并修复了 35 个缺陷（glass B-tree 丢写、阻塞的写锁、缓冲双重释放、协议 OOM 等）；下列数字均为修复后复测。

**已核验的关键数字**

- **原生差分**：1028 条查询（含 lower/estimated/upper 三元组）与 libxapian 逐字段一致；真实 PPOS 索引（86,602 文档）的 596 条查询，有序结果 IDs、错误与 `total` 全部一致，整条 HTTP 链路回放 596 条响应 0 差异。
- **QueryParser**：731/731 官方向量（取自 libxapian 的 `tests/api_queryparser.cc`）。
- **词干**：59,258 个英文单词对 libxapian `Stem("english")`（Snowball/Porter2）0 不一致；仓库内嵌 167 条黄金向量（`stemmer_test.go`），覆盖例外词、step 0–5、区域前缀、dying/flying 类特例、-logy、短音节边界等全部规则族。
- **sortable_serialise/unserialise**：52,529 个值逐字节一致（含 ±Inf/NaN、负零、极值），oracle 十六进制向量内嵌于测试。
- **拼写与 ESet**：5,000 词词典、1,000 个变造/随机查询，建议结果 0 不一致；ESet 权重（`prob` 与 `bo1`）与 libxapian 2.2.1 一致。
- **API/语义**：原版完整测试套件 `xapian_test.go`（索引、检索、BM25 排序、删改、只读保护、并发、TermGenerator、前缀查询、值槽排序……）原样复制后全部通过。
- **真实消费方端到端**：把 `ppos-searchd` 复制一份，import 改到本模块、写库改用 `OpenWritableGlass` 后，在 `CGO_ENABLED=0`（无任何 C++ 工具链）下其全部测试通过——包含中文商品搜索的通配符/前缀过滤/值槽排序/分页端到端用例与唯一词 upsert 写入管线。
- **写侧 soak**：真实语料 2,020 文档全量重写 3 遍、4 个并发读者持续查询，每遍后原生 `xapian-check` 无错误、596 条响应与第 1 遍逐条一致，约 2.7 万次并发查询 0 错误；仓库内 `TestWriteRewriteSoakWithConcurrentReads`（`-race`）通过。

### QueryParser（逐行移植）

QueryParser 现在是 libxapian 2.2.1 解析器（lemon 生成的 LALR 表 + 词法器 `main_lex_loop`/`parse_term`）的逐行移植。用 libxapian 自带测试套件 `tests/api_queryparser.cc` 提取的 **731 条官方向量**（查询串 → 期望 AST 描述/错误）逐条回归，**731/731 一致**，覆盖布尔算子与优先级、love/hate、NEAR/ADJ 及 `/N`、短语、字段前缀、`FLAG_PURE_NOT`、`STEM_ALL`/`STEM_ALL_Z`、模糊 `~N`、`FLAG_BOOLEAN_ANY_CASE`、CJK n-gram、停用词/日期/数值范围处理器、布尔字段前缀与 `FieldProcessor`，以及原生的容错行为（未闭合括号/引号自动补齐；语法错误时去掉布尔功能重解析，因此 `a NEAR b c` 退化为词列表、`-foo` 单独出现等于 `foo`）。此前手写的递归下降解析器在十余类输入上与原生不一致（丢字段前缀、前导通配匹配全库、NEAR 操作数被词干化等）。

### 匹配器与读路径（逐行移植）

本地 glass 库（含多库）的 `Enquire.GetMSet` 走 libxapian 匹配器的逐行移植：glass 读游标（`postlist.go`、`positionlist.go`、`values.go`、`alltermslist.go`、`termlist.go`）、`LeafPostList`、`Weight::Internal`/`BM25Weight`、`matcher/` 下的全部 PostList（And/AndNot/AndMaybe/Or/BoolOr/Xor/Max/Synonym/Select/Wrapper、Phrase/ExactPhrase/Near、ValueRange/ValueGe 等）、`EstimateOp`、`QueryOptimiser`、`LocalSubMatch`、`ProtoMSet` 主循环、`round_estimate`、`convert_to_percent`，以及 `api/queryinternal.cc` 的查询编译部分；折叠（Collapser）、match spy、`MatchDecider`、`KeyMaker` 排序、时限与多库句柄也运行在移植匹配器上。

验证：1028 条差分查询（含 lower/estimated/upper 三元组）逐字段一致；7 文档库上的折叠键与百分比阈值、86,602 文档真实 PPOS 库的 596 条查询（IDs、错误、`total` 估算）均与 cgo 一致；用仪器化 libxapian 逐操作对账，修正 OR 树堆方向与块搜索提示两处不等价后，匹配器树的每项操作次数与原生逐项相同。`Enquire.GetMSet` 对自有格式仍使用旧的基于集合的求值器；设置 `XAPIAN_LEGACY_EVALUATOR=1` 可强制 glass 也回退到它（用于对照）。

### glass 格式、写路径与校验工具

`glass` 包以纯 Go 实现 libxapian 的 glass 格式（版本 2016-03-14），读、写、compact、单文件、复制与校验均已实现：

- **读**：`OpenGlass`/`Open` 打开 libxapian 创建的库；检索权重、位置、值、同义词、拼写、元数据、词干词项均经原生 Xapian 往返验证。
- **写**：`CreateGlass`/`OpenWritableGlass` 创建/修改的库能被 libxapian 2.2.1 的 `Xapian::Database` 打开并通过 `xapian-check`。索引维护遵循 GlassWritableDatabase（分块倒排表、文档长度表、前缀压缩词表、插值编码位置、值流与值统计、拼写字段表）；提交是原子的（先写新块、最后重命名版本文件），并持有 flintlock 写锁，Go 与原生写入者不会重叠。
- **格式等价性**：对随机化操作脚本（增删改、4 个值槽、wdf 0–40、位置、拼写、同义词、元数据，跨数百次提交），`glass` 与 libxapian 写出的库**六张表解码后的内容一致**（全部 key 与解压后的 tag：倒排块、词项表、位置表、含原生分块边界的值流、拼写片段、同义词、元数据），版本统计一致，libxapian 自己的读取器对两个库产生的摘要也一致。原始块字节不要求一致（tag 压缩流与块内布局属实现细节），两个库都通过 `xapian-check`。20 个“每个操作后提交”与 20 个“每次提交暂存大量操作”的脚本解码内容一致（libxapian 的暂存替换路径会保留过时的值统计宽边界；Go 的边界更紧且有效，两库均通过 `xapian-check`）；多 chunk 倒排列表脚本（数千条目、分散删除/替换、整块清空、全部倒排删除）也逐次一致。
- **本轮借此修复的真实缺陷**：过期的倒排续接块（任何超过 2,000 文档的库在下一次提交时都会损坏）、值流重建死循环、值流块重叠、B-tree 根塌缩、截断分支分隔键导致的叶查找错误、丢失 wdf-0 词项、统计非单调、提交失败无回滚；暂存文档现在会复制调用方的词项/位置切片和值映射。50,000 文档经多次提交构建的库（多级 B-tree、值流、倒排/值块，外加一次空提交）通过 `xapian-check`。
- **compact**：`glass.Compact` 与 `xapian-compact` 按 libxapian 的语义压缩（每张表顺序插入重建为修订版 1，无空闲块、无被取代的旧修订；`-f`/`-ff`、`-b`、`-k`）。7 个修订的库压缩后与原生输出大小完全相同（49,265 字节），`xapian-check` 无错误，libxapian 可打开并检索。
- **单文件**：`Open`/`OpenGlass` 自动识别并只读打开（与原生一致，单文件库在原生中也不能可写打开）；`glass.Compact` 的 `SingleFile` 选项或 `xapian-compact -s` 写出（第 0 块为版本块，其后六张表块号全局递增）。Go 写出的单文件库与原生输出大小相同（6 文档 40,960 字节；7 修订库 57,344 字节），两库读出的文档、值和检索权重一致。
- **新建**：创建时即写入版本文件以及 libxapian 会立即创建的 `postlist.glass`/`termlist.glass`（与原生 `DB_CREATE` 一致），是一个合法的空修订版 0 库，未提交过的库 libxapian 也能打开。
- **只读一致性**：只读句柄访问块时检查块版本号；若某块已被更新的修订回收重写，与 libxapian 的 `throw_overwritten` 一样报 `DatabaseModifiedError`，此时调用 `Reopen` 重试。
- **校验**：`glass.Check` / `cmd/xapian-check` 等价于原生 `xapian-check`：逐块校验六张表的 B-tree 不变量，并做 postlist↔termlist、position↔termlist、值流↔统计、版本统计↔文档长度表的交叉检查。

### 其他对齐项（摘要）

- **排序**：同权重结果按 docid **升序**（Xapian 默认 `ASCENDING`）。
- **通配/模糊/`SYN` 权重**：用 Xapian `OP_SYNONYM` 的合并词项权重（独立估计 termfreq、按文档合并 wdf、整组只算一个 BM25 权重），不再按词项求和。
- **布尔语义**：`foo NOT bar` 等价 `AND_NOT`；一元 `NOT` 需要 `FLAG_PURE_NOT`（否则解析错误）；单独 `-foo` 等效 `foo`（love/hate 规则）；`+foo bar` 构造 `AND_MAYBE`；`AND_NOT`/`AND_MAYBE` 右侧权重正常累加。
- **位置查询**：`NEAR`/`ADJ` 窗口为词数加 slop、默认 10 词窗口；支持多词位置链；位置必须互异（Xapian 的 `NEAR`/`PHRASE` 语义）；支持 `ADJ` 与 `NEAR/2`。
- **查询解析**：`.` `-` `/` `:` `\` `@` 连接的隐式短语；`U.S.A.` 缩写；`3.14` 数字中缀；`AT&T`/`don't`/`C++`；`FLAG_PARTIAL` 使末词成为前缀通配（不容忍尾部悬空运算符）；字段名大小写敏感、仅注册前缀生效，未注册的 `field:word` 作为短语；`FLAG_NO_POSITIONS` 把位置算子降为 AND；专有名词词干启发式（`Running` 与 `running` 区别）；`foo~0.2` 等小数模糊距离。
- **分词**：TermGenerator 词法对齐 Xapian（`email@example.com`、点分缩写、中缀、`+`/`#` 后缀、CJK 的带位置单字与不带位置双字 n-gram、数字开头词不词干化）。
- **拼写**：候选过滤使用 Xapian 的 head/tail/bookend/trigram 片段方案，忽略单字符词；5,000 词词典 + 1,000 个变造/随机查询，建议结果 1,000/1,000 一致。
- **词干器**：语言名大小写敏感（与 Xapian 一致），去掉 `en-gb`/`en-us`/`english-us` 别名。
- **ESet**：候选词来自 RSet 文档的词项表（基段 `docterms`），仅对旧版本数据库回退到全词项扫描；`prob` 与 `bo1` 权重均与 libxapian 一致。

## 性能

> 测量都在同一台共享机器上串行、低优先级运行；绝对值仅供参考，同轮比值更有意义。不同轮次的基准程序与测量方法不同，数字不能直接互相比较。

### 检索微基准（10,000 文档 × 12 词项）

审计轮（2026-12）的微基准：libxapian 2.2.1 以 `-O2` 编译，纯 Go 正常编译。当时重写了评估器（倒排表按句柄缓存、按 docid 索引的稠密累加器、每词项 BM25 因子只算一次、top-K 堆选择代替全排序、位置查询先做文档交集），后续轮次 glass 路径已改用移植匹配器。

| 操作 | libxapian | 纯 Go |
|---|---|---|
| 索引（10k 文档一次提交） | 238 ms | 243 ms |
| 只读打开 | 0.055 ms | 0.6 ms |
| 查询 `poker`（6,525 命中，取前 10） | 0.14 ms | 0.10–0.14 ms |
| 查询 `poker AND bloomed` | 0.21 ms | 0.16 ms |
| 查询 `poker OR bloomed` | 0.20 ms | 0.20–0.31 ms |
| 短语 `"rinks poker"` | 0.04 ms | 0.07–0.19 ms |
| 通配 `pok*` | 0.23 ms | 0.22 ms |
| ESet（10 篇相关文档） | 0.059 ms | 0.03 ms |

查询延迟与 libxapian 在同一量级（单词与 AND 更快，OR/短语在 2–3 倍内波动，绝对差为几十微秒）。优化前同样的查询需要 2.7–34 ms。

### 写路径（50,000 文档 × 8–28 个词项带值）

单进程，`-O1` libxapian 对纯 Go，同一机器；两边的基准程序都预计算词项/值标签并复用每文档的临时缓冲，因此数字衡量的是库本身而非测试程序。

| 操作 | libxapian | 纯 Go |
|---|---|---|
| 索引，每 1,000 文档提交 | 1.43 s / 25 MB | 1.13 s / 19 MB |
| 索引，每 100 文档提交 | 3.24 s / 25 MB | 4.09 s / 20 MB |
| 打开 5 万文档库 | 0.1 ms | 0.1 ms |
| 迭代 10 个倒排列表 × 200 | 16 ms | 16 ms |
| 读取 2,000 文档+值 × 200 | 630 ms | 160 ms |
| `OR` 查询取前 20 × 50 | 18.3 ms | 5.4 ms |

提交路径按 libxapian 的方式增量合并：只重写包含变更文档的 chunk（前后 chunk 的字节保持不动），首个 chunk 的 termfreq/collectionfreq 原地更新，chunk 按 libxapian 的 2000 字节条目数据规则切分，纯追加走 `raw_append` 捷径（旧 chunk 字节原样复制、不逐条解码）。倒排列表不再整体读入：条目从旧 chunk 流式写入新 chunk，每文档的词项/位置合并复用临时缓冲，写入器只保留一个小而有界的块缓存（48 块，被淘汰的块按需从文件重读），deflate 编码器放在跨 GC 保留的空闲链表中。

换用更精简的基准程序复测：每 1,000 文档提交的索引纯 Go 0.96 s、libxapian 1.27 s（纯 Go 更快），每 100 文档提交纯 Go 2.18 s、libxapian 1.78 s（约 1.2 倍）；峰值 RSS 20–24 MB，libxapian 为 5–6 MB（一个空的 Go 进程本身已占约 4 MB）。读取与 libxapian 处于同等水平或更快；`OR` 取前 20 的差距在约 10% 内。

### 真实业务对照：`ppos-searchd`（86,602 文档，596 条查询）

一个生产消费方（PHP 搜索服务移植到 Go；中文商品搜索，含通配符、前缀过滤、值槽排序、分页与逐文档提交的 upsert）用同一份源码构建两次，只切换依赖：一次连 [cgo-xapian](https://github.com/unphp/cgo-xapian)（libxapian 2.2.1），一次连本模块。两者读取**同一份 glass 数据库文件**；596 条真实查询的结果 IDs、错误与 `total` 全部一致，Go 写出的库都通过原生 `xapian-check`。所有数字都是同一台共享机器上的交错 A/B 测量（cgo 写侧基线本身在同一场会话里也在 2.7–4.2 s 间波动），因此只有比值有意义：

| 场景 | cgo（libxapian） | 纯 Go | 比值 |
|---|---:|---:|---:|
| 读，冷句柄（596 查询 × 3，每查询新开句柄） | 0.42 s | 0.87 s | 2.04×（`GOGC=400`：0.68 s / 1.60×） |
| 读，热句柄（只取匹配）p50 / p95 | 0.055 / 0.92 ms | 0.105 / 2.04 ms | 1.9× / 2.2× |
| 写，2,020 文档逐篇打开→提交→关闭 | 2.85 s | 3.96 s | 约 1.4× |
| HTTP `getSaleList` 串行中位 | 4.3–5.4 ms | 5.1–6.0 ms | 1.0–1.35×（约 1.2–1.3×） |
| HTTP，4 / 64 并发客户端吞吐 | 1153 / 1866 req/s | 957 / 1579 req/s | 0.83–0.88× |
| 常驻服务 RSS（200 次请求后） | 25.7 MB | 19.4 MB | 0.75× |

- 共享机器上串行 HTTP 延迟每轮总和摆动 ±40%，大于两者差距；单服务轮次的最新 15 轮复测：cgo 5.09 ms、纯 Go 5.88 ms（1.16×），均值 1.18×。精确值需要空闲机器或上百轮取最小。
- 两边从 1 到 64 并发的扩展性相同（×8.0）；纯 Go 的吞吐为 cgo 的 0.83–0.88×、p50 延迟 1.11–1.19×、常驻内存更低、0 错误。
- 逐系统调用对账：纯 Go 的读写系统调用次数**少于** cgo（索引：124k 读 / 35.5k 写 对 143k / 34k）；剩余差距来自分配与 GC。
- 真实流量回放（596 条查询，比较除 `search_time` 外的全部字段）：0/596 差异；串行总耗时 cgo 1.86 s、纯 Go 2.25 s（1.21×）。

## 远程协议与复制

### Xapian 线协议（服务端与客户端）

`ServeXapianWire`、`ServeXapianWireStdio`、`ListenXapianWire` 实现 Xapian 远程协议（版本 47.0，即 `xapian-progsrv`/`xapian-tcpsrv` 的协议）的**服务端**；`OpenRemoteXapian`、`OpenRemoteXapianWritable`、`OpenRemoteXapianProg` 实现**客户端**（`Xapian::RemoteDatabase`）。经此协议发送的查询在服务端执行、只回传请求的结果页，与 Xapian 自带远程后端一致。`xapian-remoteserver -xapian [-writable]` 可直接对外提供该协议。可写服务器与 `xapian-tcpsrv` 语义相同：每个连接以只读打开，客户端请求写访问时只升级**本连接**的句柄，第二个并发写者立即得到 `DatabaseLockError`（写锁非阻塞）。

已对本地编译的 libxapian 2.2.1 做双向验证：

- 原生 `Xapian::Remote::open`（TCP 与 program/stdio）连 Go 服务端：库统计、`allterms`、`termlist`、`postlist`、位置列表、文档与值、同义词、分页、`MatchAll`、空查询、scale weight、值域查询、QueryParser 均正常，MSet 权重与百分比与本地检索完全一致；
- Go 客户端连原生 `xapian-tcpsrv`：统计、词表、倒排表、文档、同义词与 MSet（权重、上下界）与原生客户端从同一服务端得到的完全一致。

原有 `net/rpc` 传输（`ServeRemote`、`OpenRemoteTCP`、`OpenRemoteProg`）保留，供 Go 之间使用（只读）。

### 复制（主从）

libxapian 的复制协议（版本 1.0）与变更集格式（版本 4）已以纯 Go 实现。可写 glass 库在设置 `SetMaxChangesets`（对应 Xapian 的 `XAPIAN_MAX_CHANGESETS`）后保留变更集；`glass.ServeReplication`/`xapian-replicate-server` 命令对外提供复制服务（先全量拷贝，再增量变更集，副本落后过多或属于其他库时回退到全量拷贝）；`glass.Replica` 是客户端，像 `Xapian::DatabaseReplica` 一样维护两个槽位（`replica_0`/`replica_1`）和 `XAPIANDB` stub 文件；`glass.Replicator` 是库形式；`xapian-replicate` 守护进程的选项与输出格式与原生工具一致（`-i` 间隔循环、`-r` reader-close-time、`-t` 超时、`-o` one-shot、`-f` force-copy、`-q`/`-v`、`-m` 主库名，verbose 输出与原生工具逐字节相同）。客户端状态机与 libxapian 一致：新建副本目录得到一个空 live 库和 stub；变更集在 live 槽位原地应用（同一会话内重复应用之间按 reader-close time 等待）；尚未达到 DB_FOOTER 所要求修订的拷贝，其后续变更集先应用到离线槽位直至可切换；收到的库与 DB_HEADER 的 UUID 不一致时置 need-copy-next；协议和连接错误由守护进程重试，等价于 `Xapian::NetworkError`。

已对 libxapian 2.2.1 工具做双向验证：原生 `xapian-replicate` 从 Go 主库同步（全量拷贝与增量变更集）并能打开结果；Go 客户端从原生 `xapian-replicate-server` 主库同步并应用原生变更集。`ReplicationInfo` 主从两侧均已完整实现（`changeset_count`、`fullcopy_count`、`changed`）：客户端由 `Replica.Replicate` 返回，服务端由 `ServeReplicationWithInfo` 返回；与原生构建做差分运行，在全量拷贝、增量变更集、无操作、回退拷贝和 UUID 变化等场景下计数完全一致。单文件数据库不能作为复制主库或副本：libxapian 的复制协议按表文件发送，且原生同样把单文件库视为只读。

复制基准（50,000 文档、约 70 MB 主库、回环、4 次中位数、多次重复）：全量拷贝两种实现处于同一区间（约 20–30 ms，运行间噪声占主导）；两个变更集（新增 2,050 文档）的增量同步原生 client+server 约 7–9 ms、Go client+server 约 8–10 ms（含进程启动时间）。主库拷贝期间不持有写锁（与 libxapian 相同），写入不会因拷贝而停顿；拷贝期间的提交由变更集链修复。两个方向都采用流式处理：主库只打开一次变更集文件、只读其头部，然后从同一 fd 发送其余内容；副本直接从网络流应用块；全量拷贝文件也流式写入磁盘。

## 许可

本仓库按 **GNU GPL v3 或更高版本**（SPDX：`GPL-3.0-or-later`）发布，全文见 [LICENSE](LICENSE)。

它是 libxapian 2.2.1（GPL-2.0-or-later）算法的 Go 移植，属于演绎作品，因此沿用 GPL。各组件的版权归属见 [NOTICE](NOTICE)：libxapian、Snowball 英文词干算法（BSD-3-Clause）、OpenCC 繁简字表（Apache-2.0）。每个源文件头部标明来源与 SPDX 标识。

将本库编译进程序并对外分发时，整个程序须以 GPL 兼容的协议发布；仅在服务端运行而不分发二进制不受此约束。

## 与原版 Xapian 的差距

原版是对 libxapian 2.2.1 的包装，因此拥有该库的全部能力。下面是当前**完整**的差距清单。“已验证”指本仓库通过差分测试与 libxapian 比对过（见[等价性验证](#等价性验证)）。

### 已等价（已验证）

- AND / OR / AND_NOT / XOR / FILTER / AND_MAYBE / SYNONYM / 通配 / 模糊 / 短语 / NEAR / 值排序的 BM25 权重与结果顺序，含 docid 决胜顺序和同义词式合并权重。
- QueryParser 语法与标志：布尔算子及优先级、lovehate `+`/`-`、引号短语与隐式短语、字段前缀、通配符、模糊距离、`FLAG_PARTIAL`、`FLAG_PURE_NOT`、`FLAG_NO_POSITIONS`、`FLAG_CJK_NGRAM`、词干策略与专有名词启发式。
- TermGenerator 分词、英语（`en`/`english`）Porter2 词干器、`sortable_serialise`、拼写建议、ESet 权重（`prob` 与 `bo1`）。
- 匹配器：本地 glass 库的检索走移植匹配器（见上）；折叠、`SetCutoff`、`SetCheckAtLeast`、`MatchDecider`、`KeyMaker` 排序、`SetTimeLimit`、spy（`ValueCountMatchSpy`）与多库句柄均已接入。1028 条差分查询的权重、结果顺序与匹配数上下界/估算与 libxapian 一致。
- glass 格式读写、`glass.Compact`/`xapian-compact`（含单文件）、`glass.Check`/`cmd/xapian-check`。
- Xapian 远程线协议，服务端与客户端两个方向；复制协议、变更集与 `xapian-replicate` 守护进程（见上）。
- 查询延迟与 libxapian 处于同一量级，索引速度与 ESet 相当（见[性能](#性能)）。

### 未实现 —— 原版可以、本包不可以

1. **非英语词干器。** libxapian 内置 31 种 Snowball 词干器（arabic、armenian、basque、catalan、danish、dutch、english/en、estonian、finnish、french、german、greek、hindi、hungarian、indonesian、irish、italian、lithuanian、nepali、norwegian、porter、portuguese、romanian、russian、serbian、spanish、swedish、tamil、turkish、yiddish）。本包**只有英语**，其余 30 个语言名返回 `InvalidArgumentError`。这是最大的功能缺口。计划：用一个小型 Go 运行时承接 Snowball 生成代码并转译为 Go，每种语言都用验证英语时的差分方法逐一验证。
2. **权重方案。** 只有 Xapian 默认 BM25（k1=1、k2=0、k3=1、b=0.5、min_normlen=0.5）。缺少 Bool、Trad、BM25+、BB2、LM、PL2、PL2+、DLH、DPH、IfB2、IneB2、InL2、Coord、Dice、TfIdf 以及自定义 `Weight` 子类；自定义 BM25 参数目前仅在线协议下生效（k1、b、min_normlen）。
3. **Enquire 功能。** 已实现折叠（`SetCollapseKey`，含 `Result.CollapseCount` 与 `GetUncollapsedMatchesEstimated`）、百分比/权重阈值（`SetCutoff`）、`SetCheckAtLeast`、`SetSortByValue`、`SetSortByKey`/`SetSortByKeyThenRelevance`/`SetSortByRelevanceThenKey`、`SetMatchDecider`、`SetTimeLimit`、match spy（`ValueCountMatchSpy`）与多库。未实现：`set_docid_order`（仅默认升序）、`ValueSetMatchDecider`、`PostingSource`、其他 match spy 与 spy 序列化。`MSet.GetMatchesEstimated()` 在 glass 路径上按 libxapian 的 `EstimateOp`（未截断或满足 `check_at_least` 时精确，否则为 Xapian 的估算值），上下界同样遵循该移植；`XAPIAN_LEGACY_EVALUATOR=1` 或自有格式仍使用旧求值器（返回精确值）。
4. **QueryParser / TermGenerator 功能。** 已实现：停用词 `SetStopper` 与三种策略 `SetStopperStrategy`（`StopNone`/`StopAll`/`StopStemmed`，默认 `StopStemmed`，语义与 libxapian 一致：自由文本组去停用词，短语/NEAR/布尔操作数保留，全停用词组回滚保留）；`AddValueRangeProcessor` + `NewStringValueRangeProcessor`/`NewNumberValueRangeProcessor`/`NewDateValueRangeProcessor`（`date:2020-01-01..2020-12-31`、`price:100..200`、开放端、`YYYYMMDD`/`DMY`/`MDY`、序号化为 sortable 值），范围作为 `FILTER` 与自由文本组合，空下界归一为 `VALUE_LE`、倒置范围为 MatchNothing（均与原生一致；官方向量中的 stop/date/string 三张表全部通过）；布尔字段前缀 `AddBooleanPrefix(field, prefix, exclusive)`（值为不加词干、不转小写的 `prefix+value`，作为 FILTER；exclusive=true 同字段 OR、不同字段 AND，false 则全部 AND；`-field:v` 排除、`+field:v` 过滤、引号值可含空格）；`FieldProcessor`（`AddPrefixProcessor` 自由文本字段 / `AddBooleanPrefixProcessor` 布尔字段，返回任意 `Query`，错误即 `QueryParserError`）；范围处理器的 `RP_SUFFIX`/`RP_REPEATED`；官方向量共 731 条全部通过。未实现：多词同义词组、除线协议外无 `Query`/`MSet` 的（反）序列化 API、无 `reconstruct_text`。
5. **Database / Document API 面。** 已实现 `UUID`、只读 `Metadata`、`PositionList`，以及 glass 包内的元数据写入（`glass.DB.SetMetadata`）与值统计（`glass.DB.ValueStats`、`ValueManager.GetValueFreq`/`GetValueLowerBound`/`GetValueUpperBound`）。顶层 API 仍缺：`get_doclength_lower/upper_bound`、`get_unique_terms`、`get_wdfdocmax`、`has_positions`、值的频率/上下界查询、可写事务（`begin_transaction`/`commit_transaction`/`cancel_transaction`）、除 `PositionList` 外的文档词项/位置迭代器、带位置的 `remove_posting` 与 `Document` 级词项/值编辑（`RemoveTerm`/`RemoveValue`/`ClearValues`）。
6. **远程协议。** 服务端忽略非默认 `docid_order`、折叠、阈值、match spy、`KeyMaker` 排序器（仅支持值槽排序）、元数据、`reconstruct_text` 及非默认 BM25 k2/k3；`net/rpc` 传输只读且为私有协议。通配/同义词权重：Go 服务端返回与 Xapian 本地检索一致的值，而 Xapian 自带服务端对通配查询返回减半的权重。
7. **其他后端。** 无 in-memory、honey 后端；`net/rpc` 传输下无远程可写数据库。

### 超出 Xapian 的扩展

- 多库分片（`NewDatabase`、`AddDatabase`），Go 实现，只读。
- **中文文本归一化**：`NewStem("chinese")` / `"zh"` 不是词干器，而是中文文本归一化器——繁体→简体（OpenCC 1.1.9 `TSCharacters` 表，3,751 对）+ 全角 ASCII→半角 + 全角空格；TermGenerator 在切分前、QueryParser 在词法分析前对整段文本应用，不生成 `Z` 词项。libxapian 没有 `Stem("chinese")`（它同样不会做 CJK 词干化，Snowball 不含任何 CJK 语言）；CJK 检索依赖 Xapian 自身的 n-gram 策略（`FLAG_CJK_NGRAM`），本包在这一策略上是等价实现。
- **已规划、尚未实现：中文词典分词**，作为 `TermGenerator`/`QueryParser` 的可选模式（按“怡宝 / 矿泉水 / 555ml”这样的词建索引，而非 n-gram）。它需要分词词典，而当前环境离线拿不到；将设计为可选开启，默认仍与 Xapian 兼容，其索引词项与 n-gram 索引不互通。

## 升级说明

2026-12：QueryParser 改为 libxapian 原生语法。如果您的代码基于旧版手写解析器，以下是**有意的**行为变化（均以 libxapian 2.2.1 为准）：

- `FILTER`、`AND MAYBE`、`PHRASE` 不再是关键字（libxapian 没有），它们是普通词；位置算子是 `NEAR`、`ADJ`。
- `NOT x` 需要 `FLAG_BOOLEAN|FLAG_PURE_NOT`，得到 `(0 * <alldocuments>) AND_NOT x`；只有 `FLAG_PURE_NOT` 时 `NOT` 是普通词；缺操作数时报 `Syntax: <expression> NOT <expression>`。
- 未闭合的括号/引号、孤立的 `)`/`"` 不再报错（自动补齐）；`a AND`、`AND a` 等缺操作数仍报错。
- 语法错误时用去掉布尔功能的 flags 重新解析（原生行为）：`a NEAR b c` → `a OR near OR b OR c`；单独的 `-foo` → `foo`。
- `STEM_SOME` 始终生成 `Z` 词干词，不再回退到原词（原生无此回退）。
- 通配/模糊扩展在空前缀时跳过以大写字母开头的词项（`Z` 词干、`X` 前缀词），`FLAG_PARTIAL` 只扩展最高频的 100 个词——与原生一致，命中集可能因此变小。
- `*`、`title:*` 这类前导通配：仅 `FLAG_WILDCARD_MULTI` 下生效，且纯 `*` 等价 MatchAll；之前会匹配全库且权重异常。
- 字段前缀作用于其后的括号/引号：`title:(a OR b)`、`title:"a b"` 现在正确带前缀。
- `MSet` 同分按 docid 升序；wdf=0 的布尔词权重为 0。

## 已知限制

- 词干仅内置英语 Porter2；其他语言代码返回 `InvalidArgumentError`（与 Xapian 对未知语言的报错一致）。`chinese`/`zh` 是扩展的中文归一化器，见[超出 Xapian 的扩展](#超出-xapian-的扩展)。
- `ESet` 已改为使用 RSet 文档的词项表（基段 `docterms`），仅对旧版本数据库回退到全词项扫描；尚无 `ExpandDecider` 回调。
- 拼写建议按 Xapian 的片段方案过滤候选，但仍对全部候选逐一计算编辑距离（Xapian 也逐候选计算）；超大词典下建议查询可能读取较多候选。
- `FlagAutoMultiwordSynonyms` 仅按单词展开；多词同义词组未实现。
- Xapian 线协议服务端忽略非默认 `docid_order`、折叠、百分比/权重阈值、match spy、`KeyMaker` 排序器（仅支持值槽排序）、元数据、`reconstruct_text`（返回空）及非默认 BM25 `k2`/`k3`；远程 `Enquire` 上的 match spy 只能看到返回页。通配/同义词权重：Go 服务端返回与 Xapian 本地检索一致的值；Xapian 自带的远程服务端对通配查询返回不同（减半）的权重。`net/rpc` 传输只读；远程写入请使用 Xapian 协议（`-xapian -writable`）。
- 多库合并视图只读，构建时对分片 docid 范围取快照；分片布局变化后需重新构建合并视图。
- 只读 glass 句柄在写入者提交期间若遇到被回收的块，会像 libxapian 一样报 `DatabaseModifiedError`；但 Go 中不带错误返回值的 getter（`TermFrequency`、`AllTerms`、`Metadata`、`Spellings` 等）无法上报该错误，只能返回零值；并发写入场景下使用这些方法请在写后 `Reopen` 重试。
- `NEAR`/`PHRASE` 依赖 TermGenerator 写入的位置信息；手工 `AddTerm` 的文档无位置。
- 停用词在 `StopStemmed`（默认）下不会从短语、NEAR/ADJ 或布尔算子操作数中移除，这是 libxapian 的既定行为；若索引时用了 `Stopper`，请改用 `StopAll`。
- `MSet.GetMatchesEstimated()`：glass 路径与 libxapian 相同（未截断或满足 `check_at_least` 时精确，否则为 Xapian 的估算与上下界）；自有格式或 `XAPIAN_LEGACY_EVALUATOR=1` 时返回精确匹配数。
- 扩展开关 `Enquire.SetTopKPruning(true)` 启用精确 top-K 剪枝（默认关闭）；当前在内存倒排表上实测更慢，且开启时 glass 库退回旧的基于集合的求值器（`KeyMaker`/`MatchDecider` 不可用）。
- Windows 下多读者并发打开不额外加锁（依赖不可变段+原子 meta，已论证安全）；写独占锁照常有效。
- 仍未实现：带位置的 `remove_posting`、英语以外的词干器、`Document` 级词项/值编辑；完整清单见[与原版 Xapian 的差距](#与原版-xapian-的差距)。
