# Ponder-Go

Ponder-Go 把 Ethereum 链上事件交给 Go 处理函数，将索引结果写入数据库，并通过 HTTP 提供查询。它移植自 Ponder 0.18.2，固定上游提交为 `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334`。[上游源码](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334)

**可以用 Go 编写单链索引器，也可以让多条链独立运行，或按全局顺序写入同一份业务数据。** 第一次使用可以从本地 ERC-20 示例开始。它会从 Anvil 读取一条 `Transfer` 日志，在 PostgreSQL 中记录两个地址的余额变动，并让你通过 SQL 核对结果。[本地使用指南](docs/USAGE.md) · [独立多链示例](docs/USAGE.md#从同一个-go-项目索引多条链)

## 快速开始

在仓库根目录使用 Go 1.25 或以上版本、启用 CGO 并准备好 C 编译器，然后构建 CLI。

```sh
go build -o bin/ponder ./cmd/ponder
./bin/ponder --version
```

CLI 版本为 `0.18.2-go.0`。运行 `ponder init my-indexer` 创建 ERC-20 索引器，或用 `ponder init --template erc721 my-nfts` 选择其他 Go 模板。进入项目执行 `go mod tidy` 后即可构建。本地使用 PGlite 时在生成目录执行 `npm install` 安装固定版本驱动。也可直接运行仓库内的 `examples/erc20`。[示例源代码](examples/erc20/main.go) · [从零启动并查询示例](docs/USAGE.md)

## 功能状态

| 功能 | 可以使用的范围 |
| --- | --- |
| 链上索引 | 单链支持历史同步、持续索引、重组撤销和重新索引。单库的三种排序均可用 WebSocket 新区块通知追块，并按重组窗口清理撤销日志。可处理静态合约及 factory 发现的日志；账户、交易和合约调用 trace 的支持范围见矩阵。[运行模式](docs/RUNTIME_SUPPORT.md) |
| 多链 | 默认多链可通过 `runtime.NewIndexer` 处理有限区间或持续追块。已编译的 Go 来源配置可以直接交给 `runtime.NewIndexerFromSource`，一次启动有注册回调的所有链。可按链名传入自定义 Go RPC 函数，其他链仍可使用节点 URL。[自定义传输](docs/USAGE.md#为单条链配置-go-rpc-传输) 默认排序下，较快的链可先提交回调，链重组时会重放受影响的跨链回调。原生 Omnichain 支持持续追块、历史回填和跨链重组重放；已验证区块、静态和工厂合约日志、账户交易与转账、合约调用 trace 的组合。Isolated 模式可让各链独立索引、重试和撤销重组。[编译配置用法](docs/USAGE.md#用编译后的-go-来源配置启动多链) · [多链边界](docs/RUNTIME_SUPPORT.md) |
| 回调查链 | 类型化 Go 回调提供上游列出的 21 个高层方法，包括历史合约调用、gas 估算、ABI 模拟、交易及 ENS 地址、文本和头像查询。EIP-3668 支持网关取数、合约验证和 ENS 批量查询。原生脚手架的普通回调还可直接发送 JSON-RPC 请求。[方法清单](docs/RUNTIME_SUPPORT.md#callback-rpc-methods) · [链下读取](docs/USAGE.md#合约的-eip-3668-链下读取) |
| 数据库 | 生成项目默认将 PGlite 数据存到 `.ponder/pglite`，设置数据库 URL 后使用 PostgreSQL。业务写入、撤销日志和 checkpoint 在事务中提交。各存储组件只支持自己的当前格式；旧库需使用新命名空间重新索引。自定义 Go 类型可以通过列编解码器用于主键、普通列和数组。回调中可使用生成的列组合 AND、OR 条件，对单表数据筛选、排序和分页，也可以对双表内连接和左连接结果筛选、排序和分页，支持复合键和自连接。可继续追加表，用已联接的任一侧匹配新表。[单表筛选与分页](docs/USAGE.md#在-go-回调中过滤和分页) · [查询地址的转入和转出](docs/USAGE.md#查询地址转入或转出的记录) · [跨表查询](docs/USAGE.md#在-go-回调中连接两张表) · [按发送方余额分页](docs/USAGE.md#按发送方余额分页查询转账) · [三表授权查询](docs/USAGE.md#查询授权事件的所有者和当前额度) · [自定义类型读写](docs/USAGE.md#为数据库列绑定自定义-go-类型) · [本地 PGlite 使用与管理](docs/USAGE.md#使用本地-pglite) · [存储格式](parity/runs/current-database-formats/RESULT.md) |
| 查询 | 支持只读 SQL、SSE 订阅、状态与指标接口。Go 项目可用 `serve` 独立查询正在写入的 PostgreSQL 部署，只需数据库连接和部署命名空间。单库和双库 Go 项目均可挂载 GraphQL 处理器，支持实体、过滤、分页、关联及视图。网络地址、时间、间隔和几何列均可用于查询。[双库挂载 GraphQL](docs/USAGE.md#在双库-go-索引器中挂载-graphql) · [列类型与表示](docs/USAGE.md#列类型与-graphql-表示) · [HTTP 查询示例](docs/USAGE.md#查询索引结果) · [GraphQL](graphql) |
| CLI 与应用 | `dev` 支持热重载，交互终端显示每链 RPC 速率、回填进度和 ETA，以及各回调的执行次数和平均耗时。`start` 和 `serve` 可启动索引或查询服务，均支持 `--hostname` 和 `--port`。全局 `--log-level` 和 `--log-format json` 同时控制 CLI 和生成的 Go 应用的诊断日志。生成的项目通过 `start --views-schema` 在追上链头后切换查询视图。另有代码生成和 checkpoint 编解码。PostgreSQL 和已停机的本地 PGlite 部署可用 `db list` 列出命名空间、`db create-views` 发布查询视图、`db prune` 清理已停用的部署。[数据库命令](docs/USAGE.md#发布查询视图与清理部署) · [日志选项](docs/USAGE.md#控制-cli-和-go-应用日志) · [CLI 使用](docs/USAGE.md#用于自己的项目) |

## 原生 Go 索引器还缺什么

**现在可以用 Go 从零编写并运行索引器。** Go 回调可以消费合约事件、交易和调用轨迹，写入 PostgreSQL 或 PGlite，再通过 SQL、GraphQL 或 SSE 提供查询。单链、默认多链、Isolated 和 Omnichain 都已有历史回填、持续追块及重组恢复入口。新项目使用当前数据库格式。[从零创建 Go 项目](docs/USAGE.md#用于自己的项目) · [选择运行入口](docs/USAGE.md#选择-go-索引器的运行入口)

以下三项发布验收仍在进行。

1. **全量回归能否通过？** 固定清单的 53 个 Go 包均已完成普通回归，其中 6 个存储用例在修正 PostgreSQL 控制连接池的测试断言后通过。竞态回归已完成 52 个包，还剩 `historical`。[逐包结果](parity/runs/native-component-regression/RESULT.md)
2. **故障后能恢复到哪次提交？** 已验证应用和数据库进程中断，包括两条链同时分叉、数据库在重放工厂子合约日志时退出。PostgreSQL 和 PGlite 的独立写入、冷启动步骤已通过进程中断演练。仍需在真实掉电后的同一持久卷上核对业务行和两条链的检查点。[掉电验收步骤](docs/USAGE.md#在主机重启前后核对双链恢复) · [初始化中断](parity/runs/native-multichain-setup-exit/RESULT.md) · [双链分叉后重放途中停库](parity/runs/native-simultaneous-factory-forks/RESULT.md#database-exit-during-log-replay) · [混合回调中断](parity/runs/native-mixed-callback-restart/RESULT.md)
3. **完整回填需要多久？** rETH 的 4,600,001 个区块和 Uniswap V4 四条链共 24,300,004 个区块，都还需要从空业务表、已预热的同步缓存启动，记录首次 `/ready` 返回 HTTP 200 的时间，并核对业务表。已用 15 个真实历史区块抽查四条链的 RPC 数据，可用同一工具检查自建节点。[检查归档节点](docs/USAGE.md#检查基准使用的历史-rpc-节点) · [运行 Go 基准](docs/USAGE.md#测量索引器启动到就绪的时间) · [计时条件与小样本结果](parity/runs/native-paired-benchmark-startup/RESULT.md)

PGlite 长 SQL 的取消能力取决于所选引擎。商业 RPC 的限流断言只在需要验证对应网关时适用。使用自建节点开发索引器可以直接按使用指南开始。[PGlite 长查询实测](parity/runs/native-engine-timeout/RESULT.md) · [自建节点历史数据验收](parity/runs/native-swell-archive/RESULT.md)

<details>
<summary>逐项验证记录与复现方法</summary>

| 类别 | 项目 | 已验证到哪里，还差什么 |
| --- | --- | --- |
| 引擎限制 | PGlite 长查询 | 已提交的长 SQL 会在引擎中继续运行。Go 调用方可以取消排队请求，也可以让已提交的只读查询或显式事务语句提前返回。连接要等语句结束并清理事务后才能再次使用。在相同的 25 毫秒时限下，原生 PostgreSQL 中止了测试写入，Go 和上游的 PGlite 0.2.13 都执行完毕。[同一条 SQL 的对照结果](parity/runs/native-engine-timeout/RESULT.md) · [PGlite 使用说明](docs/USAGE.md#使用本地-pglite) · [事务取消验证](parity/runs/native-pglite-submitted-cancel/RESULT.md) |
| 恢复验收 | 故障恢复 | PostgreSQL 和 PGlite 已覆盖数据库进程中断。双库 Isolated 还覆盖 Go 进程在重组记录写入、业务回滚提交、同步库确认三个时点退出，连续两次重启后两条链的数据均正确。单库还验证了切换节点后，数据库在替换分支的交易、日志、CALL 或转账写入时退出。CALL 和转账共享检查点，重启后只补上未提交的回调。双库 Omnichain 仅监听日志时，两条链都有事件和一条链没有事件的用例都已验证。写入器在回调中退出后分别保留 24 个和 8 个已提交的回调，两者都在重启时补上最后 8 个。真实主机掉电和其他来源组合仍待验证。[日志回调中断后的持久化状态](parity/runs/native-pglite-logonly-exit/RESULT.md) 两条链注册相同的 ABI 时，还验证了同一条日志或 CALL 的第二个回调写入失败后如何重启，以及另一条链如何重放依赖的结果。[跨链 ABI 回调恢复](parity/runs/native-cross-chain-abi-replay/RESULT.md) · [逐个回调的恢复结果](parity/runs/native-mixed-callback-restart/RESULT.md) · [Isolated 应用退出](parity/runs/native-isolated-app-exit/RESULT.md) · [数据库中断与恢复](docs/RUNTIME_SUPPORT.md) |
| 应用验收 | 参考应用 | 8 个应用均已在 PostgreSQL 和 PGlite 上完成固定历史区间的逐表对账，也都验证过实时分叉与重启。写入失败测试还覆盖 BasePaint 铸造、The Compact 四链存款、三链 `assessment` 的 Optimism 区块重放，以及 Uniswap V4 恢复 Base 分支后的兑换。三链 `super-assessment` 还验证了 Base 铸造回调在事务内写入五行后发生 SQL 错误，重启后能恢复六张业务表。ERC-20 的另一组公开种子在 8 个高度共触发 10 次读块失败。Go 索引器在授权事件写入中止后，从同一笔交易内的前一条转账记录恢复，四张表在重启前后均与上游一致。[授权写入中断与恢复](parity/runs/native-erc20-repeated-rpc/RESULT.md) 八个公开种子还分别覆盖了两个独立 Go 部署重读同一批 99 个区块。三链 WETH 在 Base 分叉后重放 Optimism 存款时触发 SQL 错误，重启只需重试这笔存款。Uniswap V3 Flash 已验证替换分支上的还款写入被数据库拒绝时，两张表都回到共同祖先的金额，重新启动后恢复借款和还款记录。[Flash 借款与还款的事务回滚](parity/runs/native-uniswap-v3-flash-live-fork/RESULT.md#interrupted-replacement-payment) · [三链存款的回滚与重试](parity/runs/native-weth-live-fork/RESULT.md#interrupted-optimism-replay) · [逐种子重读结果](parity/runs/native-erc20-seeded-block-reads/RESULT.md) · [Base 兑换中断与恢复](parity/runs/native-uniswap-v4-live-fork/RESULT.md#interrupted-swap-replay) · [应用清单](docs/RUNTIME_SUPPORT.md#application-verification) · [Optimism 区块中途失败](parity/runs/native-assessment-interrupted-replay/RESULT.md) · [四链存款回滚](parity/runs/native-compact-replay-write/RESULT.md) · [画笔重放失败](parity/runs/native-basepaint-replay-write/RESULT.md) · [super-assessment 三链分叉](docs/USAGE.md#复现-super-assessment-的三链分叉与重启) · [五行写入的回滚与重试](parity/runs/native-super-assessment-live-fork/RESULT.md#interrupted-mint-replay) |
| 性能测量 | 完整回填耗时 | rETH 已归档 4,600,001 个区块内的 590,113 条匹配日志。Uniswap V4 的四条链已覆盖全部 24,300,004 个区块，Go 解码了 7,626,562 条匹配日志。两个基准均已用 Go 和上游写入器核对各链最后一个高度的业务表。原始处理函数的完整日志回放已给出 rETH 四张表和 Uniswap 各链两张表的预期行数及摘要。Go 在 PostgreSQL 中重建了 rETH 的 696,336 行业务数据，也逐链写入并读回了 Uniswap V4 的 29,486 条池记录和 7,597,076 条兑换记录。两个基准所有业务表的行数及摘要均与上游一致。小样本已在相同 PostgreSQL 设置下比较启动到就绪的耗时。各测三次，rETH 八块的中位数为 Go 3.90 秒、上游 1.96 秒，Uniswap 四链各一块为 Go 3.28 秒、上游 2.22 秒。完整区间的预热回填耗时仍待测量。[全区间业务表基线](parity/runs/native-benchmark-reference-rows/RESULT.md) · [计时方法与逐次结果](parity/runs/native-paired-benchmark-startup/RESULT.md) · [四链输入与逐链结果](parity/runs/native-benchmark-input-coverage/RESULT.md) · [Base 全区间输入与 Go 解码](parity/runs/native-uniswap-base-input/RESULT.md) · [八个区块的 RPC 实测](parity/runs/native-reth-warm-block-reads/RESULT.md) · [基准条件](docs/RUNTIME_SUPPORT.md#pending-application-benchmarks) |
| 外部服务验收 | 服务商 RPC 行为 | 16 条服务商用例仍待通过。2026 年 12 月 1 日使用公开地址重跑的 8 条原始断言全部失败，另 8 条需要服务商专用端点。用例检查特定网关何时按区块范围或响应大小拒绝请求。自建节点可验证历史数据，包括 Swell 的 58 条日志。Base 节点可用一条已核实的 Swap 检查历史日志。[检查自己的节点](docs/USAGE.md#检查-base-节点能否返回历史日志) Go 自动分页已支持 dRPC 与 Tatum 的 100 块范围提示。复现特定商业网关的拒绝策略仍取决于端点和套餐。[逐项实测](parity/runs/provider-policy-assertions/RESULT.md) · [Swell 验收](parity/runs/native-swell-archive/RESULT.md) |
| 发布验收 | 当前版本全量回归 | 固定发布基线有 53 个 Go 包，其中 27 个没有测试文件。按原清单和修正后的存储测试合计，普通回归覆盖 53 个包，通过 5,831 个叶子用例。已完成的竞态回归覆盖 52 个包，通过 4,872 个。两种模式各跳过 17 个在线服务商用例。`historical` 的普通回归通过全部 959 个叶子用例，竞态仍在运行。`store` 在两种模式下均已核对 1,420 个叶子用例。每种模式均保留了原断言的 6 条失败记录。[当前逐包结果](parity/runs/native-component-regression/RESULT.md) · [已归档的全量基线](parity/runs/complete-module-regression/RESULT.md) |

</details>

### 已验证的 Go 用法

改写回调并从空业务表重新索引时，默认多链、Isolated 和 Omnichain 都能从旧部署复用已确认的静态日志、合约 CALL、原生转账及工厂注册记录。可按链选择预热。回调中的余额和合约读取也可单独预热。从历史游标或实时分支恢复时，已查询过的工厂日志还可以按相同的区块哈希和过滤条件复用。[调用轨迹](docs/USAGE.md#为新部署复用已确认的调用轨迹) · [静态日志](docs/USAGE.md#为新部署复用已确认的静态日志缓存) · [工厂注册记录](docs/USAGE.md#为已确认的历史回填复用工厂子地址) · [回调 RPC](docs/USAGE.md#为新部署复用已确认的回调-rpc-结果) · [恢复时的工厂日志](docs/USAGE.md#恢复时复用按区块哈希查询的工厂日志)

项目按部署 schema 和用途标记业务、只读和内部连接，同步池使用 `ponder_sync`。可在 `pg_stat_activity` 查看，或通过 URL 指定名称。写连接的空闲事务时限为 1 小时，只读查询默认最多等锁 500 毫秒，`work_mem` 为 512 MB。Go 默认继承 PostgreSQL 的提交策略。要对齐上游写连接的默认值，可在 Go 项目的连接 URL 中指定 `synchronous_commit=off`。[设置写入提交策略](docs/USAGE.md#设置-postgresql-写入提交策略) · [查看连接用途](docs/USAGE.md#在-postgresql-中查看索引器连接) · [会话时限](docs/USAGE.md#设置-postgresql-锁等待和事务空闲时限)

Go 项目可以通过 `database.poolConfig.max` 调整 PostgreSQL 连接预算。预算设为 14 时，写入进程的每个普通查询池有 4 个名额，独立 `serve` 查询进程有 12 个。[配置示例](docs/USAGE.md#配置-postgresql-连接预算) · [连接占满与释放实测](parity/runs/native-postgres-pool-budget/RESULT.md)

Go 写入进程和独立 `serve` 支持在项目的 `ponder.json` 中设置 PostgreSQL 连接串、TLS 客户端证书和连接超时。使用环境变量提供连接串的项目可以沿用现有配置。JSON TLS 对象支持 CA、证书、私钥、服务器名和证书验证开关。需要其他 Go TLS 设置时，可以传入自行配置的 pgx 连接。项目中的 `idleTimeoutMillis` 控制已归还连接的保留时间，默认 10 秒，设为 0 可关闭空闲回收。[数据库配置范围](docs/SOURCE_CONFIGURATION.md#数据库配置) · [PostgreSQL 连接配置](docs/USAGE.md#从项目配置连接-postgresql) · [双向 TLS 实测](parity/runs/native-postgres-project-settings/RESULT.md) · [空闲回收实测](parity/runs/native-postgres-idle-timeout/RESULT.md)

Go 项目可通过 `poolConfig.min` 设置连接归还时的空闲回收阈值，通过 `maxLifetimeSeconds` 轮换已到期的会话。已借出的事务可以完成后再释放连接。写入池默认限制每条 SQL 执行 2 分钟，HTTP 只读 SQL 默认 30 秒，均可用 `statement_timeout` 调整。[保留和轮换连接](docs/USAGE.md#保留和轮换-postgresql-连接) · [限制语句执行时间](docs/USAGE.md#限制-postgresql-语句执行时间)

双库 Omnichain 也能按全局顺序持续处理多条链。启用 `RuntimeOptions.Live` 后，快链会等到慢链的进度足以确定回调顺序。分叉时，运行器会撤销共同祖先之后受影响的跨链写入，再按新顺序执行回调。只处理已最终确认数据的作业仍可分次回填。[多链实时配置](docs/USAGE.md#双库-omnichain-在多条链上持续追块) · [分次回填](docs/USAGE.md#分次回填双库-omnichain)

Go 建表已支持字符长度、数值精度、带时区的时间戳和 `interval` 的字段范围。例如，`numeric(12,4)` 会把 `12.34567` 存为 `12.3457`。[Go 列定义示例](docs/USAGE.md#声明字符长度数值精度和时区)

- **业务表列**。可以用 `integer[][]` 保存矩阵，也可以给数组声明默认值。例如，回调插入时省略 `samples` 列，就能从默认值读回 `[[1,2],[3,4]]`。同一维度的子数组须等长。[Go 多维数组用法](docs/USAGE.md#读写多维数组) · [建表对照](docs/RUNTIME_SUPPORT.md#native-schema-declarations)
- **数据库索引**。Go 可以声明 B-tree 和哈希索引，为每个键指定排序方向和空值位置，并设置 `fillfactor` 等存储参数。例如，可用 `lower(label)` 对忽略大小写后的值建立唯一索引，再用 `where` 将约束限定为部分行。索引名称可省略。[Go 索引声明示例](docs/USAGE.md#声明索引方法排序和表达式) · [双库验证](parity/runs/native-index-options/RESULT.md)

| 使用场景 | 当前能用什么 | 还缺什么 |
| --- | --- | --- |
| 从现成模板创建 Go 索引器 | 上游创建菜单的 16 个示例都有 Go 模板。默认 `erc20` 适合本地入门。`reference-erc20` 提供主网固定区间的余额、授权历史及账户转账关系。另有 NFT、金库、工厂、多链存款、Friendtech、Uniswap V3 闪电贷等模板。参考模板提供示例的 GraphQL 入口。[选择模板与启动](docs/USAGE.md#选择-go-项目模板) | 8 个参考应用已完成固定区间逐表对账。其他模板的实测范围见各模板记录，部分仅在本地 Anvil 上验证。[应用对账范围](docs/RUNTIME_SUPPORT.md#application-verification) |
| 用 Go 在同一个进程索引多链 | `runtime.NewIndexer` 支持默认、Isolated 和 Omnichain 三种排序。工厂发现、合约 CALL、日志、交易和转账都已有节点切换与分叉测试。Isolated 保留另一条链已提交的回调，默认多链和 Omnichain 会重新执行受影响的跨链回调。已验证在替换分支的合约 CALL 回调中中断数据库并恢复。两种全局排序还覆盖了重放另一条链的日志回调时中断。[数据库中断与恢复](parity/runs/native-mixed-engine-recovery/RESULT.md) · [混合来源重组与重启](parity/runs/native-mixed-source-reorg/RESULT.md) | 主机掉电和更多混合来源的中断时机仍待验证。[运行模式矩阵](docs/RUNTIME_SUPPORT.md) |
| 双库默认多链 | 默认多链支持实时追块、链重组、从创世区块开始、工厂来源和按链配置 RPC 缓存。可在各链达到结束高度后退出，也可用 `ponder start` 持续运行，通过 HTTP 查询已提交的进度与业务数据。停止后可以重启补块。PostgreSQL 部署也可通过 `ponder serve` 启动独立的只读 SQL/SSE 服务。`ponder dev` 支持修改 Go 处理函数后按修订重新索引，编译失败时仍可查询原进程。[热重载用法](docs/USAGE.md#双库-go-项目的热重载) · [独立查询进程](docs/USAGE.md#双库-postgresql-的独立查询进程) · [双库 CLI 示例](docs/USAGE.md#用-cli-启动独立存储的多链索引器) · [有限区间用法](docs/USAGE.md#独立存储的有限区间索引) 有限区间的作业在未确认区块分叉时也会自动撤销并重放跨链回调，退出前会核对各链的未确认结束区块。[分叉与重放验收](parity/runs/native-bounded-reorg/RESULT.md) | 更多来源组合和 RPC 故障场景仍待验证。[运行模式矩阵](docs/RUNTIME_SUPPORT.md) |
| 双库 Isolated | 可按链初始化、回填和持续追块。一条链的节点持续返回 503，或能返回最新高度却取不到缺失区块或该区块的日志时，健康链仍能提交。故障链从自己的已提交位置恢复。运行中分叉只撤销该链的孤块，重启后各链从自己的安全检查点重放。[实时追块与重启](docs/USAGE.md#双库-isolated-实时追块) · [部分 RPC 故障实测](parity/runs/native-isolated-partial-rpc/RESULT.md) | 重放工厂子合约 CALL 或转入该子地址的账户交易时，已验证数据库进程中断后健康链的已确认进度得以保留。[账户交易恢复](parity/runs/native-mixed-account-engine/RESULT.md) [双库中断实测](parity/runs/native-isolated-mixed-engine/RESULT.md) |
| 双库 Omnichain，使用账户、CALL 或区块回调 | 支持已最终确认的区块。分次回填时，来源可以省略结束高度。各链可独立开关缓存，处理静态或工厂发现的合约日志与 CALL、账户交易与转账。账户交易、转账和合约 CALL 均可单独订阅。合约 CALL 支持静态地址、工厂子地址及逐链开关缓存。[合约 CALL 回填与重启](parity/runs/native-omnichain-sparse-contract-calls/RESULT.md) [关闭缓存的账户回填](parity/runs/native-omnichain-uncached-accounts/RESULT.md)其他链可以只监听日志，也可以注册区块回调。每条链支持不同的采样间隔和区间，同块命中的多个区块回调一同提交。[按间隔回填](parity/runs/native-omnichain-block-intervals/RESULT.md) 所有链的 `setup` 在首个事件前一起提交。[账户回填与重启](parity/runs/native-omnichain-sparse-accounts/RESULT.md) · [混合回调用法](docs/USAGE.md#在不同链上使用不同的回调) · [工厂发现与恢复](parity/runs/native-omnichain-factory/RESULT.md) · [初始化与重启](parity/runs/native-omnichain-setup/RESULT.md) | 已验证区块回调的多链实时追块，也验证了工厂日志和子合约 CALL 的跨链重放。重放工厂子地址上的账户交易时，已验证数据库中断后的全局顺序及恢复，中断点覆盖发生分叉的链和需要重放的另一条链。[账户交易恢复](parity/runs/native-mixed-account-engine/RESULT.md) [区块调度](parity/runs/native-omnichain-live-scheduler/RESULT.md) · [工厂及 CALL 重放](parity/runs/native-omnichain-mixed-engine/RESULT.md) |
| 双库 Omnichain，所有链只监听日志 | 支持已最终确认的静态合约日志和工厂子合约日志，各来源的区间可重叠或不相交。可逐链关闭 RPC 缓存。即使区间中间或末尾没有可解码的事件，也能核对扫描进度、就绪并重启。[工厂发现与重启](parity/runs/native-omnichain-log-factory/RESULT.md) · [逐来源区间](parity/runs/native-omnichain-log-ranges/RESULT.md) · [关闭缓存与恢复](parity/runs/native-omnichain-uncached-logs/RESULT.md) | 已验证静态日志在多链实时追块中的回调顺序，含一条关闭缓存的链。两条链都只监听工厂日志时，节点即使已丢弃孤块，也可以从共同祖先重新发现子地址、重放另一条链的日志。已在开启与关闭 RPC 缓存的链上分别触发分叉。两条链在同一次轮询前都更换分支时，测试还覆盖了新子地址在两条链上于不同高度注册的情况。[双链同时分叉](parity/runs/native-simultaneous-factory-forks/RESULT.md)[子地址替换与冷重启](parity/runs/native-omnichain-factory-log-fork/RESULT.md) [实时日志验收](parity/runs/native-omnichain-live-scheduler/RESULT.md) |
| 在 RPC 故障或链重组时保持索引一致 | PostgreSQL 和 PGlite 均已验证同一条日志命中三个 Go 回调、同一笔 CALL 命中两个函数选择器相同的回调，以及回调失败后的重启和链重组重放。默认多链和 Omnichain 在同链节点切换、分支改变后均会重放受影响的跨链回调。 | 服务商对日志请求区间和响应大小的限制，仍待逐项在具备相应策略的端点复验。Swell 指定区间的全部日志已通过本地网关核验。[Swell 历史数据](parity/runs/native-swell-archive/RESULT.md) [节点实测](parity/runs/provider-policy-assertions/RESULT.md) · [节点切换测试](parity/runs/native-rpc-pool-reorg/RESULT.md) · [回调重放测试](parity/runs/native-callback-overlap/RESULT.md) |
| 在分叉后复用 RPC 结果 | 普通 Go 索引器会保留共同祖先及更早高度的回调 RPC 结果，替换分支上的请求会重新读取。有限日志区间按结束高度判断，未参与回滚的链保留缓存。[用法与边界](docs/USAGE.md#在分叉后复用按高度读取的-rpc-结果) | 仅给出区块哈希、动态标签或无法确定高度的请求，在该链回滚时仍会清除。 |
| 用 Prometheus 监控索引器 | 写入进程和独立查询进程的 `/metrics` 提供 Go 版本、运行命令和数据库类型。写入进程还报告排序模式、按链和事件统计的回调耗时、历史回填每批等待取数与处理的累计耗时、各步骤耗时、按链和方法统计的 RPC 耗时与失败次数，以及每条链成功处理的分叉次数。写入进程可按链查看已处理的区块高度、区块时间和实时或完成状态。用 `ponder_indexing_timestamp` 可查看已提交事件的链上时间，Omnichain 各链共享同一个值。普通 Go 索引器和双库持续索引作业还会按链记录出块到接收、接收到提交的耗时。写入进程按链报告回填区块总数、可复用区块数、本次补齐区块数，以及开始与结束时间。[回填区块数](docs/USAGE.md#查看历史回填的区块数) [回填起止时间](docs/USAGE.md#查看历史回填的起止时间) 可按动作查看回调查链耗时，按链和方法查看请求由预取、数据库或节点满足的次数。[回调 RPC 指标](docs/USAGE.md#查看回调查链耗时和请求来源) 写入进程可按链查看预测合约读取时查缓存和发起 RPC 的次数。[RPC 预取计数](docs/USAGE.md#查看-rpc-预取次数) 写入进程可查看回调 SQL、缓存查库与刷盘耗时。[回调数据库耗时](docs/USAGE.md#查看回调-sql-和缓存耗时) 写入与查询进程都可查看已标记数据库操作的耗时、错误次数，以及 PostgreSQL 各连接池的 SQL 提交次数。[数据库指标](docs/USAGE.md#查看数据库操作) · [同步位置与状态](docs/USAGE.md#查看每条链的同步位置) · [查询进程信息](docs/USAGE.md#查看版本与运行配置) · [回调耗时](docs/USAGE.md#查看-go-回调耗时) · [实时区块延迟](docs/USAGE.md#查看实时区块延迟) · [回填指标](docs/USAGE.md#查看历史回填耗时) · [RPC 指标](docs/USAGE.md#查看-rpc-耗时与错误数) · [分叉指标](docs/USAGE.md#查看发生分叉的链) | Go 写入进程已注册上游全部 39 个具名指标族。有限历史运行器、单库和双库的各个历史回填入口均发布总链上秒数、已缓存秒数和本轮完成秒数。[按链上秒数查看进度](docs/USAGE.md#查看回填覆盖的链上秒数) [各运行入口的指标覆盖](docs/RUNTIME_SUPPORT.md#prometheus-coverage) |
| 验收生产部署 | 单库已验证受限账号写入、分叉回滚、发布与清理，以及写事务中断后的恢复。双库默认多链与 Isolated 都已验证 Go 进程在重组的三个提交时点异常退出后恢复。[Isolated 恢复步骤](docs/USAGE.md#独立业务库与同步库的中断恢复) 双库 Omnichain 的已确认区间已验证初始化、运行回调、就绪后的应用退出，以及区块回填后就绪事务提交前的数据库中断。仅监听日志时，还覆盖写入首个区块头分页后和就绪事务提交前中断数据库。[日志扫描恢复](parity/runs/native-omnichain-scan-activation/RESULT.md) · [PostgreSQL 账号配置](docs/USAGE.md#postgresql-写入与部署管理账号) · [原生多链恢复](parity/runs/native-multichain-engine-recovery/RESULT.md) · [双库默认多链恢复](parity/runs/native-coordinated-engine-recovery/RESULT.md) · [双库 Omnichain 中断恢复](docs/USAGE.md#独立业务库与同步库的中断恢复) 双库 PostgreSQL 已验证写入账号在撤销数据库级建 schema 权限后完成回填、重启和默认多链重组，缓存对象由独立角色持有。[双库账号配置](docs/USAGE.md#双库-postgresql-的写入与管理权限) | 仍需验收真实主机掉电。双链各扫描 13,000 个区块、仅两个高度有日志时，两种引擎都已验证写入进程在远端日志回调中退出后的恢复。事件查询批大小设为 6 时保留 16 条已提交的写入，设为 12,000 时重放全部 32 个回调。[稀疏日志的提交边界](parity/runs/omnichain-long-sparse-v17/RESULT.md#sparse-application-exits-on-both-databases) |

双库索引器还支持以下回调和回填选项。

- 双库默认多链、Isolated 和单条参与链的 Omnichain 按链配置的 `ws` 接收新区块通知，订阅断线时按该链的 `pollingInterval` 补块。多链 Omnichain 由任一链的通知唤醒，并按最短间隔共同检查。可用 `RuntimeLiveOptions.PollingInterval` 统一覆盖各链的轮询间隔。[实时调度配置](docs/USAGE.md#用-websocket-通知追块)
- 双库 Go 索引器可通过 `RuntimeOptions.OnCommitted` 接收已提交事件组的进度，包括实时区块和分叉后的重放。通知带有事务编号、链、区块哈希和当前安全状态。默认多链和实时部署重启时可能再次处理尚未安全确认的组。[订阅提交通知](docs/USAGE.md#订阅双库索引器的事件组提交) · [回填、分叉与重启验证](parity/runs/native-runtime-commit-notifications/RESULT.md)
- 双库三种排序都可以用 `QuerySize` 调整历史事件 SQL 查询的初始行数，用 `MaxQueryParameters` 调整同步库批量写入大小。有限区间 Omnichain 还支持调度时钟 `Clock`。PostgreSQL 的初始化和回填事务遇到冲突时，可以用 `RetryWait` 调整等待。[回填选项](docs/USAGE.md#独立存储的有限区间索引) · [事务重试](docs/USAGE.md#双库-postgresql-回填的事务重试)

Go 来源配置支持带符号的区块采样间隔，例如从第 2 块开始、间隔为 `-3` 时，会依次触发第 2、5、8 块。直接构造 `config.BlockSource` 时可写 `Interval: config.BlockPeriod(-3)`。[区块采样与重启](docs/USAGE.md#配置双库-omnichain-的区块回调)

## 当前验证与计数

ERC-20 转账和工厂创建交易对这两个上游端到端场景均已移植。Go 回调处理自建 Anvil 上的真实合约事件，测试通过 HTTP 核对 PostgreSQL 和 PGlite 上的结果。[端到端测试](runtime/application_source_test.go)

8 个上游模拟应用都已完成固定历史区间对账。`feature-multichain` 回放三条链的 11,756 条 WETH 存款，核对 332 个地址的合并余额。`reference-erc20` 回放 Ethereum 上的 4,970 条 Adventure Gold 事件，校验余额、授权额度和两张事件历史表，共 6,925 行。该用例还按上游种子在 39 个高度首次读取区块时注入故障，验证重试后的数据。在 Ethereum、Optimism 和 Base 上，Uniswap V4 的 Go 回调也已逐行核对 3 个新建资金池和 1,016 笔兑换。`assessment` 已对照三条链上的 31,078 条 WETH 转账日志和 25,108 次 `transfer()` 调用，核对每条链的回调顺序及 `state` 表的全部字段。[复现 assessment 对账](docs/USAGE.md#复现-assessment-历史对账) Uniswap V3 Flash 的 Go 模板处理了主网上 40 个官方池的 318 条事件，两张累计金额表各 37 行，与上游逐行一致。[复现 Uniswap V3 Flash 对账](docs/USAGE.md#复现-uniswap-v3-flash-历史对账)

Go 的历史日志分页已用上游全部 8 个公开种子验证。每次先读 Adventure Gold 的 4,970 条日志，再用同一个 RPC 客户端分别读出 1,213 条授权和 3,757 条转账，逐条核对区块、交易、日志位置和内容。[分页与重试记录](parity/runs/native-erc20-seeded-log-pages/RESULT.md)

`super-assessment` 按一个上游公开种子选择三条链上的回调，在 PostgreSQL 和 PGlite 上核对六张表的全部 32,536 行。Optimism 的指定区间没有匹配事件。Go 和上游应用都只写入 Ethereum 和 Base 的业务检查点，Go 运行器另行保存三条链的扫描终点。[复现六表对账](docs/USAGE.md#复现-super-assessment-历史对账)

`the-compact` 在 Ethereum、Optimism、Unichain 和 Base 的固定区间共触发 951 次回调，Go 在 PostgreSQL 和 PGlite 上都复现了全部 12 张表的 1,215 行记录。[复现四链历史对账](docs/USAGE.md#复现-the-compact-历史对账)

BasePaint 已在两种数据库上复现八张业务表及全部事件回调。[BasePaint 对账结果](parity/runs/native-basepaint-history/RESULT.md) ERC-20 已验证实时 RPC 和数据库故障恢复，也已验证在空分支上重启后重放主链事件，最终核对四张表的 6,925 行。三链 WETH 已在 16 个高度注入读块故障，并验证 Optimism 回调失败后重启时的 79 个账户余额、后续跨链回调顺序和全部最终余额。Base 分叉用例还验证了空分支和恢复主链两个时点的全部余额。[WETH 分叉与恢复](parity/runs/native-weth-live-fork/RESULT.md) 更多种子和实时故障组合仍待验证。rETH 和 Uniswap 的同条件回填性能对比仍待完成。[三链余额对账](docs/USAGE.md#复现三链-weth-历史对账) · [三链实时恢复](parity/runs/native-weth-live-restart/RESULT.md) · [ERC-20 四表对账](docs/USAGE.md#复现-erc-20-历史对账) · [ERC-20 实时恢复](parity/runs/native-erc20-live-restart/RESULT.md) · [Uniswap V4 双表对账](docs/USAGE.md#复现-uniswap-v4-历史对账) · [应用清单](docs/RUNTIME_SUPPORT.md#application-verification)

固定上游共有 **905 条测试记录**。其中 **883 条已移植为 Go 用例并执行，867 条通过，16 条服务商 RPC 用例失败**。剩余 16 条都断言特定服务商对区块范围或响应大小的限制。Swell 的成功用例已在自建归档上读出预期的 58 条日志。[逐块核对](parity/runs/native-swell-archive/RESULT.md) 另有 5 条保留的 SDK 用例通过。自建节点的实测结果已逐项记录。其余为上游跳过 10 条、TODO 2 条，以及已退出 Go 支持范围的旧缓存迁移 5 条。[逐例台账](parity/test-ledger.json) · [RPC 实测结果](parity/runs/provider-policy-assertions/RESULT.md)

在已归档的全模块回归基线上，Go 普通和竞态运行各覆盖 30 个包，各通过 4,877 个叶子用例。此后新增功能的验证结果列在各功能的测试报告中。两种离线运行各跳过了 17 条在线用例。后续在线复验中，Swell 的成功用例已通过。上游原版全量复验为 876 通过、17 失败、10 跳过、2 TODO。[Go 全模块回归](parity/runs/complete-module-regression/RESULT.md) · [固定上游复验](parity/runs/current-release-verification/RESULT.md)

## 开发与验证资料

- 配置链和合约、生成 Go 类型并编写回调。[使用指南](docs/USAGE.md#用于自己的项目) · [来源配置](docs/SOURCE_CONFIGURATION.md) · [类型化配置](docs/TYPED_SOURCE_CONFIGURATION.md)
- 使用索引数据库、恢复索引或了解同步缓存。[数据库生命周期](docs/DATABASE_LIFECYCLE.md) · [数据库操作](docs/DATABASE_ACTIONS.md) · [同步缓存](docs/SYNC_MIGRATIONS.md)
- 对接浏览器和 React，或复现服务商相关测试。[浏览器 SDK](sdk/typescript/browser/README.md) · [React SDK](sdk/typescript/react/README.md) · [历史日志 RPC](docs/HISTORICAL_LOG_RPC.md)
- 查阅里程碑、历史命令和原始测试证据。历史执行文件可按归档说明恢复。[里程碑](docs/MILESTONES.md) · [此前的开发记录](https://github.com/ysh0566/ponder-go/blob/cc0e1ef16a2f1fd31035e30c05c1aefb91de6ba3/README.md) · [验证资料与归档](parity/README.md)

## 来源与许可

项目保留上游 MIT 许可证和各 SDK 的许可证。Go 依赖许可列在清单中。本地 `third_party/pg_query_go` 基于 v5.1.0，保留其原始许可证。[LICENSE](LICENSE) · [依赖许可证清单](licenses/manifest.json) · [SQL 解析器源码](third_party/pg_query_go)
