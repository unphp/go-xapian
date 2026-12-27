# go-xapian —— 纯 Go 实现的 Xapian 兼容检索引擎

[English](README.md) | **简体中文**

本目录是 [../cgo-xapian](../cgo-xapian)（基于 cgo 调用 libxapian C++ 库）的**纯 Go 等价重构**（目录在 2026-12-27 前名为 `go-xapian-pure`）：保留原版全部公开 API，并新增了拼写建议、同义词表、ESet/查询扩展与值槽分面、多库分片和远程后端等 Xapian 能力的 Go 实现。移除全部 cgo / C++ shim / libxapian 依赖，构建产物为单个静态二进制，`CGO_ENABLED=0` 下可交叉编译到任意平台部署。

- **模块路径**：`github.com/unphp/go-xapian`（与 cgo 版相同；调用方只需改 `replace` 指向本目录，import 与代码零改动）
- **依赖**：仅 Go 标准库，零第三方包、零 C 工具链
- **许可证**：**GPL-3.0-or-later**（见 [LICENSE](LICENSE) 与 [NOTICE](NOTICE)）。本模块不含 cgo、不链接 libxapian，但它是 libxapian 2.2.1（GPL）算法的**逐行 Go 移植**，属于演绎作品，因此整体沿用 GPL；详见下文「许可」一节。

**技术维护文档：** [docs/TECHNICAL.md](docs/TECHNICAL.md) —— 分层、glass 磁盘格式与 B-tree、读写路径、BM25 与查询求值、复制、验证方法，以及对常见 Xapian 说法逐条核对。

## 与原版的关系

| | `../cgo-xapian`（原版，保持不动） | `go-xapian`（本目录） |
|---|---|---|
| 实现 | cgo + `shim.cc` + libxapian.so.45 + libstdc++ | 纯 Go |
| 构建 | 需 g++、xapian 头/库、rpath、LD_LIBRARY_PATH | `CGO_ENABLED=0 go build ./...` |
| 索引格式 | Xapian glass（`*.glass`） | 默认自研格式；`OpenGlass`/`CreateGlass` 可读写 glass |
| 公开 API | `github.com/unphp/go-xapian` | 原 API 全部保留（drop-in），另加拼写/同义词/ESet/分片/远程 |
| 跨平台 | 仅已配置工具链的 Linux | linux/amd64、linux/arm64、windows/amd64、darwin/arm64、freebsd… 实测可编译 |

> `OpenWritable`/`Create` 创建的数据库使用本包自有格式（非 glass）。glass 库（包括已有的）用 `OpenGlass`/`Open` 打开、用 `CreateGlass`/`OpenWritableGlass` 写入；见"与原版 Xapian 的差距"第 2 条。

## 等价性验证证据

> 2026-12 的全面审计（发现的 32 个缺陷及修复、678 条官方 QueryParser 向量、963 条查询与 libxapian 的端到端差分、`-race`、性能前后对比）见 [docs/AUDIT-2026-12.md](docs/AUDIT-2026-12.md)。

1. **词干提取**：以 libxapian 2.2.1 `Stem("english")`（Snowball 算法）为基准，对 59,258 个英文单词做差分测试——`englishStemmer` **0 不一致**。仓库内嵌 167 条从真实 Xapian 提取的黄金向量回归测试（`stemmer_test.go`），覆盖 Porter2 全部规则族（例外词、step 0–5、区域前缀、dying/flying 类 y-ing 特例、-logy 处理、短音节边界等）。
2. **API/语义兼容**：原版模块的完整测试套件 `xapian_test.go`（索引、检索、BM25 排名、删改、只读保护、并发、TermGenerator、前缀查询、值槽排序……）**原样复制**后全部通过。
3. **sortable_serialise/unserialise**：与 Xapian 逐字节一致（含 ±Inf/NaN、负零、极小极大值），oracle 十六进制向量内嵌于测试；`ppos-searchd/indexer` 的 PHP 兼容断言亦通过。
4. **真实消费方端到端**：把 `ppos-searchd` 完整复制一份、仅将 `replace` 指向本模块后，在 `CGO_ENABLED=0`（无任何 C++ 工具链）下其全部测试通过——含中文商品搜索的通配符/前缀过滤/值槽排序/分页端到端用例与唯一词 upsert 写入管线。
5. **查询语法**：实现 Xapian QueryParser 的布尔算子及优先级、lovehate(`+`/`-`)、引号短语、字段前缀、右截断 `*`（FLAG_WILDCARD）、glob `*`/`?`、模糊 `~N`、CJK n-gram、词干策略（STEM_SOME 优先命中库中 Z 词干词）等，配套 AST 级单元测试与随机模糊测试。
6. **新增能力**：拼写/同义词、ESet/分面、多库、远程均有专项测试（`extras_test.go`、`eset_test.go`、`multidb_test.go`、`remote_test.go`）。ESet 使用与 Xapian 相同的概率扩展公式（默认 `prob`、`expand_k=1`）并支持 `bo1`，测试语料的 ESet 权重与 libxapian 2.2.1 完全一致；拼写建议在 21 词词典、18 个查询上也与 libxapian 结果一致；`ValueCountMatchSpy` 对所有匹配文档做值槽计数。

### 与 libxapian 2.2.1 的等价性审计

本轮对照本地编译的 libxapian 2.2.1 做了逐项审计，发现并修复的差异：

- **排序**：同权重结果改为按 docid **升序**（Xapian 默认 `ASCENDING`），此前是降序。
- **通配符/模糊/`SYN` 权重**：改用 Xapian `OP_SYNONYM` 的合并词项权重（独立估计 termfreq、按文档合并 wdf、整组只算一个 BM25 权重），不再按词项求和；权重与 libxapian 一致。
- **布尔语义**：`foo NOT bar` 等价 `AND_NOT`；一元 `NOT` 需要 `FLAG_PURE_NOT`（否则解析错误）；单独 `-foo` 等效 `foo`（love/hate 规则）；`+foo bar` 构造 `AND_MAYBE`；`AND_NOT`/`AND_MAYBE` 右侧权重正常累加（去掉了 0.1 系数）。
- **位置查询**：`NEAR/ADJ` 窗口为词数加 slop、默认 10 词窗口；支持多词位置链；位置必须互异（Xapian 的 `NEAR`/`PHRASE` 语义）；支持 `ADJ` 与 `NEAR/2`。
- **查询解析**：`.` `-` `/` `:` `\` `@` 连接的隐式短语；`U.S.A.` 缩写；`3.14` 数字中缀；`AT&T`/`don't`/`C++`；`FLAG_PARTIAL` 使末词成为前缀通配（**不**容忍尾部悬空运算符）；字段名大小写敏感、仅注册前缀生效，未注册的 `field:word` 作为短语；`FLAG_NO_POSITIONS` 把位置算子降为 AND；专有名词词干启发式（`Running` 与 `running` 区别）；`foo~0.2` 等小数模糊距离。
- **分词**：TermGenerator 词法重写以对齐 Xapian（`email@example.com`、点分缩写、中缀、`+`/`#` 后缀、CJK n-gram 的带位置单字与不带位置双字、数字开头词不词干化）。
- **拼写**：候选过滤改为 Xapian 的 head/tail/bookend/trigram 片段，忽略单字符词。5,000 词词典 + 1,000 个变造/随机查询，建议结果 1,000/1,000 与 libxapian 一致。
- **词干器**：语言名改为大小写敏感（与 Xapian 一致），去掉 `en-gb`/`en-us`/`english-us` 别名。
- **ESet**：候选词改为遍历 RSet 文档的词项表（基段 `docterms`），不再全词项扫描；`prob` 与 `bo1` 权重均与 libxapian 一致。

**QueryParser 已改为 libxapian 2.2.1 解析器（lemon 生成的 LALR 表 + 词法器）的逐行移植**：用 libxapian 自带测试套件 `tests/api_queryparser.cc` 提取的 **665 条官方向量**（查询串 → 期望 AST 描述/错误）逐条回归，**665/665 一致**，覆盖布尔算子与优先级、love/hate、NEAR/ADJ 及 `/N`、短语、字段前缀、FLAG_PURE_NOT、STEM_ALL/STEM_ALL_Z、模糊 `~N`、FLAG_BOOLEAN_ANY_CASE、CJK n-gram，以及原生的容错行为（未闭合括号/引号自动补齐；语法错误时去掉布尔功能重解析，因此 `a NEAR b c` 退化为词列表、`-foo` 单独出现等于 `foo`）。此前手写的递归下降解析器在十余类输入上与原生不一致（见 TECHNICAL.md §8.0）。

已核验数量：词干差异测试 59,258 词（0 不一致）；QueryParser 官方向量 665/665；`sortable_serialise` 52,529 个值（0 不一致）；拼写 5,000 词/1,000 查询（0 不一致）；105 个查询解析/检索用例对照 libxapian（仅计数标签文本不同，命中集合与权重一致）；另有 `tokenizer_test.go` 的分词用例。

### 性能审计

同一语料（10,000 文档 × 12 词项；libxapian 2.2.1 以 `-O2` 编译，纯 Go 正常编译）。本轮重写了评估器：倒排表按句柄缓存、打分使用按 docid 索引的稠密累加器（`sync.Pool` 复用）、每词项的 BM25 因子只算一次、top-K 堆选择代替全排序、位置查询先做文档交集再查位置；提交时 delta 超过基段四分之一（至少 1 MB）即自动压缩，对外服务的库不再重放 delta。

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

查询延迟已进入 libxapian 同一量级（单词与 AND 更快，OR/短语在 2–3 倍内波动，绝对差为几十微秒）。优化前同样的查询需要 2.7–34 ms。

glass 磁盘格式等价性（本轮对照 libxapian 2.2.1 验证）：对随机化操作脚本——增删改、4 个值的槽位、wdf 0–40、位置、拼写、同义词、元数据，跨数百次提交——`glass` 与 libxapian 写出的数据库**六张表解码后的内容一致**（全部 key 和全部解压后的 tag：倒排块、词项列表、位置列表、值流含 libxapian 的分块边界、拼写片段、同义词、元数据），版本统计一致，libxapian 自己的读取器对两个库产生的摘要也一致（文档、词项、位置、值、统计）。原始块字节不要求一致：tag 压缩流和块内布局属于实现细节，两个库都能通过 `xapian-check`。20 个"每个操作后提交"的随机脚本解码后的 key/tag 全部一致；20 个"每次提交暂存大量操作"的脚本解码后内容一致，除值统计边界外（libxapian 的暂存替换路径保留了过时的宽边界；两个库都通过 `xapian-check`，Go 的边界更紧且有效）。带有多个 chunk 的倒排列表脚本（数千条目、分散删除/替换、整块清空、全部倒排删除）在每次提交后都与 libxapian 的解码后 key/tag 一致。本轮借此修复了真实缺陷：过期的倒排续接块（任何超过 2,000 文档的库在下一次提交时都会损坏）、值流重建死循环、值流块重叠、B-tree 根塌缩错误、截断分支分隔键导致的叶查找错误（值槽跨多个 chunk 后读取会丢失条目）、丢失 wdf-0 词项、统计非单调、以及提交失败无回滚；暂存文档现在会复制调用方的词项/位置切片和值映射（跨 AddDocument 调用复用同一个词项切片曾会混入其他文档的词项）。

glass 写路径性能（50,000 文档 × 8–28 个词项带值，单进程，`-O1` libxapian 对纯 Go，同一机器；两边的基准程序都预计算词项/值标签并复用每文档的临时缓冲，因此数字衡量的是库本身而非测试程序）：

| 操作 | libxapian | 纯 Go |
|---|---|---|
| 索引，每 1,000 文档提交 | 1.43 s / 25 MB | 1.13 s / 19 MB |
| 索引，每 100 文档提交 | 3.24 s / 25 MB | 4.09 s / 20 MB |
| 打开 5 万文档库 | 0.1 ms | 0.1 ms |
| 迭代 10 个倒排列表 × 200 | 16 ms | 16 ms |
| 读取 2,000 文档+值 × 200 | 630 ms | 160 ms |
| `OR` 查询取前 20 × 50 | 18.3 ms | 5.4 ms |

（2026-12 复测：同一台机器、同一 50k 文档库，串行低优先级运行；上一版数字见 git 历史/TECHNICAL.md。）

提交路径现在按 libxapian 的方式增量合并：只重写包含变更文档的 chunk（前后 chunk 的字节保持不动），首个 chunk 的 termfreq/collectionfreq 原地更新，chunk 按 libxapian 的 2000 字节条目数据规则切分，纯追加走 `raw_append` 捷径（旧 chunk 字节原样复制、不逐条解码）。倒排列表不再整体读入：条目从旧 chunk 流式写入新 chunk，每文档的词项/位置合并复用临时缓冲，写入器只保留一个小而有界的块缓存（48 块，被淘汰的块按需从文件重读）而不再把整张表放进内存，deflate 编码器放在跨 GC 保留的空闲链表中。

上表使用精简基准程序。同一套程序下，每 1,000 文档提交的索引已快于 libxapian（0.96 s 对 1.27 s），每 100 文档提交的差距约 1.2 倍（2.18 s 对 1.78 s）；峰值 RSS 为 20–24 MB，libxapian 为 5–6 MB（一个空的 Go 进程本身已占约 4 MB）。用最初的基准程序（每文档在计时循环内新建词项切片并拼接字符串）测量，本轮的写路径改动把 Go 后端从 1.72 s / 5.8 s、64–127 MB 降到 1.16 s / 2.39 s、20–24 MB。读取处于同等水平或更快；OR 取前 20 查询的差距在约 10% 内（9.4 ms 对 8.7 ms）。

复制基准（50,000 文档、约 70 MB 主库、回环、4 次中位数、多次重复）：全量拷贝两种实现处于同一区间（约 20–30 ms，运行间噪声占主导）；两个变更集（新增 2,050 文档）的增量同步原生 client+server 约 7–9 ms、Go client+server 约 8–10 ms（含进程启动时间）。主库拷贝期间不持有写锁（与 libxapian 相同），写入不会因拷贝而停顿；拷贝期间的提交由变更集链修复。两个方向都采用流式处理：主库只打开一次变更集文件、只读其头部，然后从同一 fd 发送其余内容；副本直接从网络流应用块；全量拷贝文件也流式写入磁盘。

### 远程协议（Xapian 线协议兼容）

`ServeXapianWire`、`ServeXapianWireStdio`、`ListenXapianWire` 实现 Xapian 远程协议（版本 47.0，即 `xapian-progsrv`/`xapian-tcpsrv` 的协议）的**服务端**；`OpenRemoteXapian`、`OpenRemoteXapianWritable`、`OpenRemoteXapianProg` 实现**客户端**（`Xapian::RemoteDatabase`）。经此协议发送的查询在服务端执行、只回传请求的结果页，与 Xapian 自带远程后端一致。`xapian-remoteserver -xapian [-writable]` 可直接对外提供该协议。可写服务器与 `xapian-tcpsrv` 语义相同：每个连接以只读打开，客户端请求写访问时只升级**本连接**的句柄，第二个并发写者立即得到 `DatabaseLockError`（写锁非阻塞）。

已对本地编译的 libxapian 2.2.1 做双向验证：

- 原生 `Xapian::Remote::open`（TCP 与 program/stdio）连 Go 服务端：库统计、`allterms`、`termlist`、`postlist`、位置列表、文档与值、同义词、分页、`MatchAll`、空查询、scale weight、值域查询、QueryParser 均正常，MSet 权重与百分比与本地检索完全一致；
- Go 客户端连原生 `xapian-tcpsrv`：统计、词表、倒排表、文档、同义词与 MSet（权重、上下界）与原生客户端从同一服务端得到的完全一致。

原有 `net/rpc` 传输（`ServeRemote`、`OpenRemoteTCP`、`OpenRemoteProg`）保留，供 Go 之间使用。

## 许可（重要）

**本仓库整体按 GNU GPL v3 或更高版本（SPDX：`GPL-3.0-or-later`）发布。** 原因不是 cgo（这里没有 cgo），而是**代码来源**：glass 存储格式与 B-tree、提交/倒排合并、复制协议、远程线协议、QueryParser（含 lemon 生成的 LALR 表）、BM25/ESet/拼写/排序序列化以及官方向量，都是从 libxapian 2.2.1（`GPL-2.0-or-later`）**逐行移植**的 Go 演绎作品；把 C++ 翻译成 Go 在版权法上等同于翻译一本书，不因语言改变而脱离原许可。因此**不能**改用 MIT/Apache 等宽松协议再授权。

各部分归属见根目录 `NOTICE`：libxapian（Xapian developers，GPL-2.0-or-later）、Snowball 英文词干算法（Martin Porter，BSD-3-Clause）、OpenCC 繁简字表（Apache-2.0，与 GPLv3 兼容、与 GPLv2 不兼容——这是选用 v3 而非仅 v2 的原因）。每个移植文件头部都标明了来源文件和 SPDX 标识。

**对下游的影响（copyleft）**：任何把本库编译进去并**对外分发**（源码、二进制、容器镜像、交付给客户）的程序，整体必须以兼容 GPL 的协议发布。仅在服务端使用（SaaS、内部系统）而不分发二进制，不触发 GPL 的开源义务。若需要非 GPL 分发，Xapian 项目不提供商业许可，可行的架构是把检索放在独立的 GPL 服务进程之后、以远程协议（本仓库已实现）跨进程调用——进程边界两侧是独立作品。

## 与原版 Xapian（`../cgo-xapian`）的差距

原版是对 libxapian 2.2.1 的包装，因此拥有该库的全部能力。下面是当前**完整**的差距清单。“已验证”指本仓库通过差分测试与 libxapian 比对过（见“等价性验证证据”）。

### 已等价（已验证）

- AND / OR / AND_NOT / XOR / FILTER / AND_MAYBE / SYNONYM / 通配 / 模糊 / 短语 / NEAR / 值排序的 BM25 权重与结果顺序，含 docid 决胜顺序和同义词式合并权重。
- QueryParser 语法与标志：布尔算子及优先级、lovehate `+`/`-`、引号短语与隐式短语、字段前缀、通配符、模糊距离、`FLAG_PARTIAL`、`FLAG_PURE_NOT`、`FLAG_NO_POSITIONS`、`FLAG_CJK_NGRAM`（中日韩文本的 n-gram 索引，这正是 Xapian 自身的 CJK 策略）、词干策略与专有名词启发式。
- TermGenerator 分词、英语（`en`/`english`）Porter2 词干器（59,258 词 0 不一致）、`sortable_serialise`（52,529 个值）、拼写建议（5,000 词词典、1,000 查询）、ESet 权重（`prob` 与 `bo1`）。
- 查询延迟与 libxapian 处于同一量级，索引速度与 ESet 相当（见“性能审计”）。
- Xapian 远程线协议，服务端与客户端两个方向（见“远程协议”）。

### 未实现 —— 原版可以、本包不可以

1. **非英语词干器。** libxapian 内置 31 种 Snowball 词干器（arabic、armenian、basque、catalan、danish、dutch、english/en、estonian、finnish、french、german、greek、hindi、hungarian、indonesian、irish、italian、lithuanian、nepali、norwegian、porter、portuguese、romanian、russian、serbian、spanish、swedish、tamil、turkish、yiddish）。本包**只有英语**，其余 30 个语言名返回 `InvalidArgumentError`。这是最大的功能缺口。计划：用一个小型 Go 运行时承接 Snowball 生成代码并转译为 Go，每种语言都用验证英语时的差分方法逐一验证。
2. **磁盘格式——glass 已实现。** `glass` 包以纯 Go 实现了 libxapian 的 glass 格式（版本 2016-03-14），可读可写。`OpenGlass`/`Open` 可检索 libxapian 创建的库，权重与 libxapian 自身检索完全一致；`CreateGlass`/`OpenWritableGlass` 创建和修改的库能被 libxapian 2.2.1 的 `Xapian::Database` 打开，`xapian-check` 报告无错误，检索权重、位置、值、同义词、拼写、元数据、词干词项均经原生 Xapian 往返验证。索引维护遵循 GlassWritableDatabase（分块倒排表、文档长度表、前缀压缩词表、插值编码位置、值流与值统计、拼写字段表）；提交是原子的（先写新块、最后重命名版本文件），并持有写入锁（`flintlock`），Go 与原生写入者不会重叠。已验证：在 2 KB 块上做 12 轮随机插入/替换/删除与参考模型完全一致，libxapian 能读取每个修订版。默认的 `OpenWritable`/`Create` 仍写本包自有格式（与已有纯 Go 库 drop-in 兼容）；需要 glass 请用 `*Glass` 系列函数。`glass.Compact` 与 `xapian-compact` 命令按 libxapian 工具的语义压缩数据库：每张表以顺序插入重建为全新的修订版 1，无空闲块、无被取代的旧修订（`-f`/`-ff` 最大化填充块，`-b` 指定块大小，`-k` 保留 UUID）。一个含 7 个修订的库压缩后与原生 `xapian-compact` 的输出大小完全相同（49,265 字节），`xapian-check` 无错误，libxapian 可打开并检索。单文件数据库（`xapian-compact --single-file`）也已支持：`Open`/`OpenGlass` 会自动识别并只读打开（与 libxapian 一致，单文件库在原生里同样不能以可写方式打开），`glass.Compact` 的 `SingleFile` 选项与 `xapian-compact -s` 可写出单文件库（第 0 块为版本块，其后六张表的块号全局递增）。已验证：Go 写出的单文件库与原生 `xapian-compact -s` 输出大小完全相同（6 文档库 40,960 字节；7 修订库 57,344 字节），`xapian-check` 无错误，libxapian 从两者读出的文档、值和检索权重完全一致。新建的数据库立刻就是一个合法的空修订版 0 库：创建时即写入版本文件以及 libxapian 会立即创建的 `postlist.glass`/`termlist.glass` 文件（与原生 `DB_CREATE` 一致），因此尚未提交过的库 libxapian 也能打开（已用 `xapian-check` 验证）。只读句柄在访问块时会检查块版本号：若某块已被更新的修订回收重写，则与 libxapian 的 `throw_overwritten` 一样报 `DatabaseModifiedError`，因此与写入者并发的检索句柄不会静默读到新旧混合数据；此时应调用 `Reopen` 重试。复制主库在发送整库拷贝期间也不持有写锁（与 libxapian 相同）：拷贝期间的提交由随后的变更集链修复，需要变更集缺失或数据库被替换时会重新拷贝。通过多次提交构建 50,000 文档的库（多级 B-tree、值流、倒排表与值块、并额外做一次空提交）通过了 `xapian-check`；这次压力测试暴露并修复了若干写游标与 B-tree 分支分裂 bug。
3. **权重方案。** 只有 Xapian 默认 BM25（k1=1、k2=0、k3=1、b=0.5、min_normlen=0.5）。缺少 Bool、Trad、BM25+、BB2、LM、PL2、PL2+、DLH、DPH、IfB2、IneB2、InL2、Coord、Dice、TfIdf 以及自定义 `Weight` 子类；自定义 BM25 参数目前仅在线协议下生效（k1、b、min_normlen）。
4. **Enquire 功能。** 已实现折叠（`SetCollapseKey`，含 `Result.CollapseCount` 与 `GetUncollapsedMatchesEstimated`）、百分比/权重阈值（`SetCutoff`）、`SetCheckAtLeast`（本引擎总是评估全部命中，边界恒为精确值，因此该参数不影响结果），本地与 Xapian 线协议两端一致；`Result.Percent` 按 libxapian 的 `convert_to_percent` 计算。未实现：`set_docid_order`（仅默认升序）、时间限制、排序器/`KeyMaker`（仅 `SetSortByValue` 的单值槽排序）、`MatchDecider`/`ValueSetMatchDecider`、`PostingSource`，match spy 只有 `ValueCountMatchSpy`。`MSet.GetMatchesEstimated()` 返回精确匹配数而非 Xapian 的估算值（同一 AND 查询 2657 vs 估算 3000）；上下界也是精确值。
5. **QueryParser / TermGenerator 功能。** 已实现：停用词 `SetStopper` 与三种策略 `SetStopperStrategy`（`StopNone`/`StopAll`/`StopStemmed`，默认 `StopStemmed`，语义与 libxapian 一致：自由文本组去停用词，短语/NEAR/布尔操作数保留，全停用词组回滚保留）；`AddValueRangeProcessor` + `NewStringValueRangeProcessor`/`NewNumberValueRangeProcessor`/`NewDateValueRangeProcessor`（`date:2020-01-01..2020-12-31`、`price:100..200`、开放端、`YYYYMMDD`/`DMY`/`MDY`、序号化为 sortable 值），范围作为 `FILTER` 与自由文本组合，空下界归一为 `VALUE_LE`、倒置范围为 MatchNothing（均与原生一致；官方向量中的 stop/date/string 三张表全部通过）。已实现：布尔字段前缀 `AddBooleanPrefix(field, prefix, exclusive)`（值为不加词干、不转小写的 `prefix+value`，作为 FILTER；exclusive=true 同字段 OR、不同字段 AND，false 则全部 AND；`-field:v` 排除、`+field:v` 过滤、引号值可含空格）、`FieldProcessor`（`AddPrefixProcessor` 自由文本字段 / `AddBooleanPrefixProcessor` 布尔字段，返回任意 `Query`，错误即 `QueryParserError`）、范围处理器的 `RP_SUFFIX`/`RP_REPEATED`；官方向量新增 range2/range4/fieldproc1/fieldproc3（共 731 条全部通过）。未实现：多词同义词组、除线协议外无 `Query`/`MSet` 的（反）序列化 API、无 `reconstruct_text`。
6. **Database / Document API 面。** 无 `get_doclength_lower/upper_bound`、`get_unique_terms`、`get_wdfdocmax`、`has_positions`、`get_uuid`、`get/set_metadata`、值统计（`get_value_freq`/`get_value_lower_bound`/`get_value_upper_bound`）、除 `PositionList` 外的文档词项/位置迭代器、可写事务（`begin_transaction`/`commit_transaction`/`cancel_transaction`）；缺少带位置的 `remove_posting` 与 `Document` 级别的词项编辑。
7. **远程协议。** 服务端忽略非默认 `docid_order`、折叠、阈值、match spy、`KeyMaker` 排序器、元数据、`reconstruct_text` 及非默认 BM25 k2/k3；`net/rpc` 传输只读且为私有协议。通配/同义词权重：Go 服务端返回与 Xapian 本地检索一致的值，而 Xapian 自带服务端对通配查询返回减半的权重。
8. **复制（主从）——已实现。** libxapian 的复制协议（版本 1.0）与变更集格式（版本 4）已以纯 Go 实现。可写 glass 库在设置 `SetMaxChangesets`（对应 Xapian 的 `XAPIAN_MAX_CHANGESETS`）后保留变更集；`glass.ServeReplication`/`xapian-replicate-server` 命令对外提供复制服务（先全量拷贝，再增量变更集，副本落后过多或属于其他库时回退到全量拷贝）；`glass.Replica` 是客户端，像 `Xapian::DatabaseReplica` 一样维护两个槽位（`replica_0`/`replica_1`）和 `XAPIANDB` stub 文件。已对 libxapian 2.2.1 工具做双向验证：原生 `xapian-replicate` 从 Go 主库同步（全量拷贝与增量变更集）并能打开结果；Go 客户端从原生 `xapian-replicate-server` 主库同步并应用原生变更集。`xapian-replicate` 守护进程已实现，选项与输出格式和原生工具一致（`-i` 间隔循环、`-r` reader-close-time、`-t` 超时、`-o` one-shot、`-f` force-copy、`-q`/`-v`、`-m` 主库名）：verbose 输出与原生工具逐字节相同；按间隔轮询的守护进程无需干预即可追上主库修订。客户端状态机与 libxapian 一致：新建副本目录会得到一个空 live 库和 stub；变更集在 live 槽位原地应用（同一会话内重复应用之间按 reader-close time 等待）；尚未达到 DB_FOOTER 所要求修订的拷贝，其后续变更集先应用到离线槽位直至可切换；收到的库与 DB_HEADER 的 UUID 不一致时置 need-copy-next；协议和连接错误由守护进程重试，等价于 `Xapian::NetworkError`。`ReplicationInfo` 主从两侧均已完整实现（changeset_count、fullcopy_count、changed）：客户端由 `Replica.Replicate` 返回，服务端由 `ServeReplicationWithInfo`（`DatabaseMaster` 侧）返回；与原生构建做差分运行，在全量拷贝、增量变更集、无操作、回退拷贝和 UUID 变化等场景下计数完全一致。`glass.Replicator` 是库形式。单文件数据库不能作为复制主库或副本：libxapian 的复制协议按表文件发送，且原生同样把单文件库视为只读。
9. **其他后端。** 无 in-memory、honey 后端；`net/rpc` 传输下无远程可写数据库。
10. **校验工具——已实现。** `glass.Check` / `cmd/xapian-check` 等价于原生 `xapian-check`：逐块校验六张表的 B-tree 不变量，并做 postlist↔termlist、position↔termlist、值流↔统计、版本统计↔文档长度表的交叉检查（见 TECHNICAL.md §8.1b）。

### 超出 Xapian 的扩展（原版没有）

- 多库分片（`NewDatabase`、`AddDatabase`），Go 实现，只读。
- 中日韩：Xapian **没有 CJK 词干器**（Snowball 不含任何 CJK 语言，libxapian 中 `Stem("chinese")` 同样报错），因此这一点没有可对齐的对象——上面的 n-gram 策略就是等价行为。
- **已规划、尚未实现：中文词典分词**，作为 `TermGenerator`/`QueryParser` 的可选模式（按“怡宝 / 矿泉水 / 555ml”这样的词建索引，而非 n-gram）。它需要分词词典，而当前环境离线拿不到；将设计为可选开启，默认仍与 Xapian 兼容，其索引词项与 n-gram 索引不互通。

## 升级说明（2026-12：QueryParser 改为 libxapian 原生语法）

如果您的代码基于旧版手写解析器，以下是**有意的**行为变化（均以 libxapian 2.2.1 为准，TECHNICAL.md §8.0）：

- `FILTER`、`AND MAYBE`、`PHRASE` 不再是关键字（libxapian 没有），它们是普通词；位置算子是 `NEAR`、`ADJ`。
- `NOT x` 需要 `FLAG_BOOLEAN|FLAG_PURE_NOT`，得到 `(0 * <alldocuments>) AND_NOT x`；只有 `FLAG_PURE_NOT` 时 `NOT` 是普通词；缺操作数时报 `Syntax: <expression> NOT <expression>`。
- 未闭合的括号/引号、孤立的 `)`/`"` 不再报错（自动补齐）；`a AND`、`AND a` 等缺操作数仍报错。
- 语法错误时用去掉布尔功能的 flags 重新解析（原生行为）：`a NEAR b c` → `a OR near OR b OR c`；单独的 `-foo` → `foo`。
- `STEM_SOME` 始终生成 `Z` 词干词，不再回退到原词（原生无此回退）。
- 通配/模糊扩展在空前缀时跳过以大写字母开头的词项（`Z` 词干、`X` 前缀词），`FLAG_PARTIAL` 只扩展最高频的 100 个词——与原生一致，命中集可能因此变小。
- `*`、`title:*` 这类前导通配：仅 `FLAG_WILDCARD_MULTI` 下生效，且纯 `*` 等价 MatchAll；之前会匹配全库且权重异常。
- 字段前缀作用于其后 的括号/引号：`title:(a OR b)`、`title:"a b"` 现在正确带前缀。
- `MSet` 同分按 docid 升序；wdf=0 的布尔词权重为 0。

## 已知限制

- ESet 已改为使用 RSet 文档的词项表（基段 `docterms`），仅对旧版本数据库回退到全词项扫描；尚无 `ExpandDecider` 回调。
- 拼写建议按 Xapian 的片段方案过滤候选，但仍对全部候选逐一计算编辑距离（Xapian 也逐候选计算）；超大词典下建议查询可能读取较多候选。
- `FlagAutoMultiwordSynonyms` 仅按单词展开；多词同义词组未实现。
- Xapian 线协议服务端忽略非默认 `docid_order`、折叠、百分比/权重阈值、match spy、KeyMaker 排序器（仅支持值槽排序）、元数据、`reconstruct_text`（返回空）及非默认 BM25 `k2`/`k3`；远程 `Enquire` 上的 match spy 只能看到返回页。通配/同义词权重：Go 服务端返回与 Xapian 本地检索一致的值；Xapian 自带的远程服务端对通配查询返回不同（减半）的权重，因为其协议不传递扩展词项的统计。
- 多库合并视图只读，构建时对分片 docid 范围取快照；分片布局变化后需重新构建合并视图。
- 只读 glass 句柄在写入者提交期间若遇到被回收的块，会像 libxapian 一样报 `DatabaseModifiedError`；但 Go 中不带错误返回值的 getter（`TermFrequency`、`AllTerms`、`Metadata`、`Spellings` 等）无法上报该错误，只能返回零值；并发写入场景下使用这些方法请在写后 `Reopen` 重试。
- 仍未实现：`remove_posting` 级位置删除、Xapian glass 格式互操作、英语以外的词干。`net/rpc` 传输只读；远程写入请使用 Xapian 协议（`-xapian -writable`）。
- 词干仅内置英语 Porter2；其他语言代码返回 `InvalidArgumentError`（与 Xapian 对未知语言的报错一致）。**例外（扩展）**：`NewStem("chinese")` / `"zh"` 不是词干而是**中文文本归一化器**——繁体→简体（OpenCC 1.1.9 `TSCharacters` 表，3,751 对）+ 全角 ASCII→半角 + 全角空格；TermGenerator 在切分前、QueryParser 在词法分析前对整段文本应用，不生成 `Z` 词项。libxapian 没有 `Stem("chinese")`。
- `NEAR`/`PHRASE` 依赖 TermGenerator 写入的位置信息；手工 `AddTerm` 的文档无位置。
- 停用词在 `StopStemmed`（默认）下不会从短语、NEAR/ADJ 或布尔算子操作数中移除，这是 libxapian 的既定行为；若索引时用了 `Stopper`，请改用 `StopAll`。
- `MSet.GetMatchesEstimated()` 返回精确匹配数（Xapian 在大库上为估算值，此处更准确但语义略有差异）。
- Windows 下多读者并发打开不额外加锁（依赖不可变段+原子 meta，已论证安全）；写独占锁照常有效。
