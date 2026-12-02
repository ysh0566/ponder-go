# 原生 Go 索引器使用指南

这份教程使用仓库里的 ERC-20 示例、一个临时 PostgreSQL 数据库和一条本地 Anvil 链。你将部署一个只在构造时发出标准 `Transfer` 事件的演示合约，启动索引器，再通过 HTTP 查到这笔事件产生的两条余额记录。[索引器](../examples/erc20/main.go) · [表定义](../examples/erc20/schema.json)

## 选择 Go 索引器的运行入口

| 业务需要 | 运行入口 | 可用的多链模式 |
| --- | --- | --- |
| 用 Go 配置链和来源，在回调里写业务表 | `runtime.NewIndexer` | 默认多链、Isolated、Omnichain 均可回填并持续追块。 |
| 用来源声明和 Go 回调启动单库索引器 | `runtime.NewSourceIndexer` | 三种排序均可用，固定区块边界可离线编译。 |
| 已用 Go 编译来源配置，并注册了 `runtime.Handler` | `runtime.NewIndexerFromSource` | 沿用编译配置选定的排序，一次启动所有注册了来源的链。 |
| 分开管理业务数据和同步缓存，使用 `indexing.Handler` | `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` | 三种排序均可持续运行。Omnichain 按全局检查点提交各链区块，也可只回填已最终确认的区间。 |

如果各链分别维护自己的余额，使用 Isolated，在业务表主键中包含 `chain_id`。如果多条链共同维护一个按事件先后计算的值，使用 Omnichain，运行器会按跨链 checkpoint 排序回调。PostgreSQL 双库存储使用同一数据库内的两个命名空间，PGlite 使用两个数据目录。[独立多链示例](#从同一个-go-项目索引多条链) · [跨链排序示例](#按全局顺序索引多条链) · [双库存储](#独立存储的有限区间索引)

**一条链在启动时就离线。** 单库 Isolated 可直接用 `runtime.NewIndexer`，或将来源声明与回调交给 `runtime.NewSourceIndexer`。后者会按声明校验所有来源与工厂，只有起止高度显式写为 `"latest"` 的链才需要在编译时读取区块头。同一条链上的所有动态边界共用一次读取。例如从第 1 块开始持续追块，可写 `"startBlock": 1` 并省略 `endBlock`。这样即使另一条已注册的链离线，健康链也可以先提交，故障链恢复并追上后部署才就绪。冷重启也可按链恢复。[来源配置示例](#用编译后的-go-来源配置启动多链) · [双链启动测试](../runtime/isolated_indexer_test.go)

双库 Isolated 使用 `config.BuildRuntimeSourceIndexing` 编译 Go 回调时，固定或省略的区块边界无需访问 RPC。设置 `RuntimeOptions.Live` 后，首次启动和冷重启都可在一条链暂时离线时让健康链先提交。使用明确的 `"latest"` 边界时，编译仍需读取对应链的节点。仅执行已确认区间的回填需要在打开时核验各参与链。[Isolated 实时配置](#双库-isolated-实时追块) · [首启与恢复测试](../historical/isolated_live_outage_test.go)

多条链按全局顺序更新同一份业务数据时，可以选单库 Omnichain，也可以用双库 Omnichain 并启用 `RuntimeOptions.Live`。多条链使用 `Live = nil` 回填已最终确认的区间，也可以提前启动，等待区间最终确认。[双库多链实时配置](#双库-omnichain-在多条链上持续追块) · [跨链排序示例](#按全局顺序索引多条链) · [提前启动](#等待双库-omnichain-的区间最终确认) · [运行器检查](../historical/live_runtime.go)

### 从项目配置连接 PostgreSQL

单库 Go 模板与独立业务库、同步库示例均支持以下 `ponder.json`。已有链和来源声明的项目可以只合并 `database` 部分。示例依赖运行主机信任数据库服务器的证书，并通过环境提供登录密码。

```json
{
  "database": {
    "kind": "postgres",
    "connectionString": "postgres://indexer@pg.example.com/index",
    "poolConfig": {
      "max": 30,
      "ssl": true,
      "connectionTimeoutMillis": 2500,
      "idleTimeoutMillis": 30000
    }
  }
}
```

`dev`、`start` 与独立 `serve` 都先读项目中的连接串。省略连接串时，程序依次读取 `DATABASE_PRIVATE_URL` 和 `DATABASE_URL`。也可在 `poolConfig` 中指定 `host`、`port`、`database`、`user` 和 `password`。单库模板的显式 `PONDER_LOCAL_DATABASE_URL` 优先于项目连接串。只设置本地覆盖目录 `PONDER_PGLITE_DIR` 时，该模板使用 PGlite。独立 `serve` 可以使用仅含数据库配置的文件，也可以仅从环境中取得 PostgreSQL URL。

`ssl: true` 要求 TCP 连接通过 TLS 校验主机名和受信任的证书链。使用私有 CA 或双向认证时，将 `ssl` 设为对象。`ca` 接受 PEM 文本或 PEM 字符串数组，`cert` 和 `key` 接受配对的 PEM 文本，`servername` 可显式指定证书中的服务器名。程序也识别布尔值 `rejectUnauthorized`。存有密码或私钥的项目文件应按凭据保存。URL 指定的 `sslmode` 或证书路径优先于 JSON TLS 对象。省略 `ssl` 时，Go 驱动沿用 URL 及 `PGSSLMODE` 的连接策略。

`connectionTimeoutMillis` 同时限制建立连接和等待空闲池连接的时间。已经取得连接的 SQL 及事务使用调用方的 context。配置为 `0` 时关闭此项超时。查询、部署锁和独立通知连接使用同一套登录及 TLS 设置。自行打开数据库时，可将 `pgx.ParseConfig` 返回的配置传入 `store.PostgresConnectionSettings{ConnConfig: cfg}`，然后用 `store.OpenPostgresConfig` 打开。[连接配置与超时验证](../parity/runs/native-postgres-project-settings/RESULT.md)

`idleTimeoutMillis` 从连接归还池中开始计时。上例允许空闲 30 秒。项目默认 10 秒，设为 `0` 可以关闭按空闲时间回收。Go 的 `database/sql` 定期清理，毫秒值是空闲时长阈值，实际关闭可能稍晚。已借出的事务和部署持有的锁连接可以跨过这一时长继续工作。单库写入、独立 `serve` 和双库运行器都使用这个设置。直接调用 Go 存储 API 时，可用 `store.PostgresConnectionSettings.IdleTimeout` 指向相应的 `time.Duration`。`IdleTimeout` 为 `nil` 且 `Min` 为 0 时沿用 `database/sql` 的默认空闲策略。[连接池验证](../parity/runs/native-postgres-idle-timeout/RESULT.md)

### 保留和轮换 PostgreSQL 连接

下面的 `ponder.json` 让每个池在连接归还时检查当前大小。池内有 1 至 2 条连接时，归还的连接可以持续空闲。超过 2 条时，归还的连接开始计时，空闲 30 秒后回收。每条普通池连接的总寿命为 15 分钟。

```json
{
  "database": {
    "kind": "postgres",
    "poolConfig": {
      "max": 32,
      "min": 2,
      "idleTimeoutMillis": 30000,
      "maxLifetimeSeconds": 900,
      "maxUses": 5000
    }
  }
}
```

`min` 默认为 0。池按需建立连接。假设已有 3 条连接，先归还 1 条并等它回收，再归还剩余 2 条，这 2 条会保留。如果 3 条一起归还，三条都可能因空闲而回收。每个池的实际容量仍由 `max` 和进程角色决定。

`maxLifetimeSeconds` 以秒计，支持小数。省略或设为 0 会关闭按总寿命轮换。寿命从建立会话开始计算，即使池内连接数已经降到 `min`，也会回收已到期的空闲连接。已借出的连接可以完成事务，归还后再关闭。业务库和同步库为部署锁长期借用的会话可以一直持有到释放锁。Go 存储 API 对应的字段是 `Min` 和 `MaxLifetime`，后者使用 `time.Duration`。[PostgreSQL 会话验证](../parity/runs/native-postgres-pool-retention/RESULT.md)

`maxUses` 接受非负整数，表示一条物理连接可以归还给池的次数。省略或设为 0 时可不限次使用。上面的例子允许每条连接使用至多 5,000 次，同时保留 900 秒的总寿命上限。每次借出后可以执行多条 SQL。同一事务可以一直使用该连接，直到提交或回滚。Go 项目打开数据库时的连通性检查也会借用并归还一次连接。达到上限时会关闭会话，即使池内连接数已低于 `min`。Go 存储 API 对应字段为 `MaxUses`。[写入池、查询池和部署锁验证](../parity/runs/native-postgres-max-uses/RESULT.md)

### 限制 PostgreSQL 语句执行时间

在项目的 `ponder.json` 中设置 `database.poolConfig.statement_timeout`，单位为毫秒。下面的配置让 PostgreSQL 在一条语句超过 15 秒时将其中止。相同设置适用于业务写入、同步库、独立 `serve` 和写入进程内的 HTTP 只读 SQL。

```json
{
  "database": {
    "kind": "postgres",
    "connectionString": "postgres://indexer@pg.example.com/index?sslmode=verify-full",
    "poolConfig": { "statement_timeout": 15000 }
  }
}
```

| 配置 | PostgreSQL 实际执行时限 |
| --- | --- |
| 省略该项 | 项目写入会话为 2 分钟。独立查询会话和写入进程内的 HTTP 只读 SQL 为 30 秒。 |
| 正整数 | 按指定的毫秒数执行，最大为 `2147483647`。 |
| JSON 值 `0` 或 `false` | 沿用数据库、角色或启动选项设定的时限。 |
| 连接 URL 含 `statement_timeout` | URL 的值优先。已有查询参数时可追加 `&statement_timeout=30000`。URL 中的 `statement_timeout=0` 显式关闭服务器语句时限。 |

重启进程后，新连接会使用更新后的配置。可在数据库会话执行 `SHOW statement_timeout` 查看当前时限。服务器中止语句会返回 SQLSTATE `57014`。调用方的 context 可以设置更短的时限。`connectionTimeoutMillis` 单独控制建立或等待连接的时间。[数据库会话与 HTTP 查询实测](../parity/runs/native-postgres-statement-timeout/RESULT.md)

### 设置 PostgreSQL 锁等待和事务空闲时限

Go 项目会按连接用途设置以下默认值。写入进程的 HTTP 只读查询会临时采用读取设置，查询事务结束后连接恢复写入设置。

| PostgreSQL 参数 | 项目写入连接 | 独立 `serve` 和写入进程的 HTTP 只读 SQL |
| --- | --- | --- |
| `lock_timeout` | 继承服务器 | 500 毫秒 |
| `idle_in_transaction_session_timeout` | 1 小时 | 继承服务器 |
| `work_mem` | 继承服务器 | 512 MB |

例如，给连接 URL 追加 `?lock_timeout=2s&idle_in_transaction_session_timeout=15min&work_mem=32MB`，即可为这套项目连接指定相同设置。URL 已带查询参数时用 `&` 追加。将任一超时参数设为 `0` 可关闭该项时限。可用 `SHOW lock_timeout`、`SHOW idle_in_transaction_session_timeout` 和 `SHOW work_mem` 查看当前会话。排序和哈希等操作分别使用工作内存，多个查询可以同时分配内存。

等锁超过时限会收到 SQLSTATE `55P03`。若语句执行时限更短，则先收到 `57014`。[数据库角色与实际等锁验证](../parity/runs/native-postgres-session-defaults/RESULT.md)

### 设置 PostgreSQL 写入提交策略

Go 索引器默认继承 PostgreSQL 会话的 `synchronous_commit`。要与 Ponder 0.18.2 的写入进程比较回填耗时，可在 Go 项目的写入连接 URL 中加入 `synchronous_commit=off`。例如，本地测试库可使用 `postgresql://localhost/ponder_test?sslmode=disable&synchronous_commit=off`。要让这个项目使用同步提交，可将值设为 `on`。重启索引器后，新连接会应用这个值。

`off` 允许 PostgreSQL 在 WAL 写入持久存储前确认提交。数据库或主机在这段时间内崩溃时，最近已确认的事务可能丢失。可通过该连接执行 `SHOW synchronous_commit` 查看实际值。双库项目的业务、同步与控制连接都会使用 URL 中指定的值。独立运行的 `ponder serve` 使用自己的连接 URL。[PostgreSQL 实测](../parity/runs/native-project-pool-options-audit/RESULT.md#synchronous_commit-on-native-go-projects)

### 在 PostgreSQL 中查看索引器连接

Go 项目会把部署的业务 schema 和连接用途写入 PostgreSQL 的 `application_name`。例如，在启动时指定 `--schema ponder_go_orders`，可以在运维账号的 SQL 会话中执行以下查询。

```sql
SELECT pid, application_name, state, wait_event_type, wait_event
FROM pg_stat_activity
WHERE datname = current_database()
  AND application_name IN ('ponder_go_orders_user', 'ponder_go_orders_readonly',
                           'ponder_go_orders_internal', 'ponder_sync')
ORDER BY application_name, pid;
```

| 连接名称 | 对应操作 |
| --- | --- |
| `ponder_go_orders_user` | 业务索引和写入 |
| `ponder_go_orders_readonly` | 独立 `serve` 查询、HTTP 只读 SQL 和通知监听 |
| `ponder_go_orders_internal` | 双库部署的控制连接，或单库部署的持锁连接 |
| `ponder_sync` | 双库部署的同步连接。同库中多个部署可使用这个名称 |

进程内的 HTTP 查询借用写入连接时，在查询事务内使用只读名称。查询成功或回滚后，同一 PID 恢复原名。可给连接 URL 设置 `application_name=orders_eu` 来统一命名，也可通过 `PGAPPNAME` 提供名称。URL 优先于环境变量，项目的 `poolConfig.application_name` 沿用上游按角色命名的规则。自行通过 `store.OpenPostgresConfig` 创建项目连接时，在 `store.PostgresPoolOptions.Namespace` 中传入实际业务 schema。单库使用默认 schema 时，可通过 `store.DefaultNamespace(model, ordering)` 取得名称。[连接验证](../parity/runs/native-postgres-application-names/RESULT.md)

### 配置 PostgreSQL 连接预算

在项目根目录的 `ponder.json` 中配置 `database.poolConfig.max`。如果已有这个文件，将 `database` 合并到已有配置中。生成的 Go 模板与独立多链示例都支持项目连接配置或数据库 URL 环境变量。

```json
{
  "database": {
    "kind": "postgres",
    "poolConfig": { "max": 32 }
  }
}
```

预算按进程设置。写入进程为内部操作预留两个名额，再将余数除以三并向下取整，作为每个普通查询池的容量。单库索引器共用一个这样的池。双库索引器各有一个业务池和同步池，每个池还从预留名额中使用一条长期连接来持有写入锁。托管运行器将第三份查询名额用于独立的租约核验和心跳，以便业务查询占满时仍能检验写入权。独立 `serve` 将预留后的全部名额用于查询。

| 部署预算 | 写入进程每个池的普通查询连接数 | 独立 `serve` 的查询连接数 |
| ---: | ---: | ---: |
| 14 | 4 | 12 |
| 30（默认） | 9 | 28 |
| 32 | 10 | 30 |

Go 写入进程要求预算至少为 5，独立 `serve` 至少为 3，以便每个活动查询池至少能接纳一次请求。同时部署多个进程时，请为每个进程及其独立的通知和部署锁会话留出 PostgreSQL 连接数。调整配置后重启相应进程。

自行用 Go 打开单库时，将预算传给 `store.OpenPostgresWithPool(ctx, url, store.PostgresPoolOptions{Max: 32})`。独立查询进程再设置 `Serve: true`。双库运行器从编译后的来源配置读取预算，也可以用 `store.IndependentStorageOptions.PostgresPoolMax` 显式覆盖。[配置与持久库重开测试](../historical/postgres_pool_test.go) · [实际连接数验证](../parity/runs/native-postgres-pool-budget/RESULT.md)

### 读取 Omnichain 历史和实时事件

需要自己消费事件流时，可调用 `runtime.StreamSourceOmnichain(ctx, history, nil)`。传入与 `HistoricalSourceOmnichain` 相同的 `runtime.SourceHistoricalCoordinatorOptions`，其中包含各链的来源、RPC、已确认区块、同步进度及所使用的缓存。传入 `nil` 时，事件流先提取历史，再按各链配置的 `pollingInterval` 轮询链头。也可传入 `runtime.SourceRealtimeFeed` 接入已有的 Go 实时同步器。[双节点可运行用例](../runtime/source_omnichain_stream_test.go)

例如，下面的函数可以观察交接期间各条链的事件和发生回滚的检查点。

```go
func observe(ctx context.Context, history runtime.SourceHistoricalCoordinatorOptions) error {
    for update, err := range runtime.StreamSourceOmnichain(ctx, history, nil) {
        if err != nil {
            return err
        }
        switch update.Type {
        case "events", "block":
            for _, event := range update.Events {
                log.Printf("event %v at %v", event["type"], event["checkpoint"])
            }
        case "reorg", "finalize":
            log.Printf("%s through %s", update.Type, update.Checkpoint)
        }
    }
    return nil
}
```

`Events` 已按全局 checkpoint 排序。历史批次的 `Groups` 另外列出各链的进度，其中的事件与 `Events` 重复。实时批次可以包含其他链先前暂缓交付的事件。处理函数应只读访问事件映射，同一事件可能在分叉后再次交付。一条链分叉时，消费者收到 `reorg` 后应撤销全局检查点之后的业务写入。后续批次会重新交付仍在规范链上的事件。`finalize` 给出各链共同确认的位置。使用自定义事件源时，如有 `update.Source.BlockCallback`，在处理完该次交付后按实际结果应答。

此接口在进程内协调事件顺序。消费方负责业务事务、检查点持久化和重启恢复。内置 RPC 轮询在交付各链配置的结束块后即可返回，此时结束块可能仍处于重组窗口内。需要记录全局安全进度时，以各链已共同确认的位置为准。持续索引可通过取消 `ctx` 或跳出循环来停止。节点错误会返回给调用方。[轮询的退出条件](../runtime/source_omnichain_poll.go) · [双链交接测试](../runtime/source_omnichain_stream_test.go)

## 准备环境

需要 Git、Go 1.25 或以上版本、启用 CGO 的 C 编译环境、Docker、Foundry 的 `anvil` 和 `forge`，以及 `curl`、`jq`。以下命令适用于 Bash。示例已用 Go 1.25.11、PostgreSQL 14.24 和 Foundry 1.8.5 验证。首次构建会下载 Go 依赖，Forge 首次编译会按合约声明获取 Solidity 0.8.37；本机已有该编译器时也可将 `FOUNDRY_SOLC` 设为其绝对路径。

在终端 A 克隆项目、构建 CLI 并启动本地链。示例应用配置的链 ID 为 1，启动 Anvil 时也要指定为 1。

```sh
git clone https://github.com/ysh0566/ponder-go.git
cd ponder-go
go build -o bin/ponder ./cmd/ponder
./bin/ponder --version
anvil --host 127.0.0.1 --port 18545 --chain-id 1 --silent
```

版本命令应输出 `0.18.2-go.0`。保持 Anvil 运行，在终端 B 进入同一仓库根目录，启动本次教程专用的临时数据库。示例口令仅用于这个绑定到本机的容器，停止容器会清除这次的数据库。

```sh
docker run --rm -d --name ponder-erc20-guide \
  -p 127.0.0.1:55432:5432 \
  -e POSTGRES_USER=ponder -e POSTGRES_PASSWORD=local_demo \
  -e POSTGRES_DB=ponder postgres:14.24-bookworm
until docker exec ponder-erc20-guide pg_isready -h 127.0.0.1 -U ponder -d ponder; do sleep 1; done

export PONDER_LOCAL_DATABASE_URL='postgres://ponder:local_demo@127.0.0.1:55432/ponder?sslmode=disable'
export PONDER_LOCAL_RPC_URL='http://127.0.0.1:18545'
```

## 生成一条可索引的日志

继续在终端 B 执行。Forge 使用这条本地链已解锁的第一个账户部署合约。部署交易会从零地址向部署账户发出数值为 25 的 `Transfer(address,address,uint256)` 日志。

```sh
demo_dir=$(mktemp -d)
mkdir -p "$demo_dir/src"
cat > "$demo_dir/src/TransferDemo.sol" <<'SOL'
// SPDX-License-Identifier: MIT
pragma solidity 0.8.37;

contract TransferDemo {
    event Transfer(address indexed from, address indexed to, uint256 value);

    constructor() {
        emit Transfer(address(0), msg.sender, 25);
    }
}
SOL

sender=$(curl -fsS -H 'Content-Type: application/json' \
  --data '{"jsonrpc":"2.0","id":1,"method":"eth_accounts","params":[]}' \
  "$PONDER_LOCAL_RPC_URL" | jq -er '.result[0]')
forge create --root "$demo_dir" "$demo_dir/src/TransferDemo.sol:TransferDemo" \
  --rpc-url "$PONDER_LOCAL_RPC_URL" --unlocked --from "$sender" \
  --broadcast --json > "$demo_dir/deploy.json"
PONDER_LOCAL_CONTRACT=$(jq -er '.deployedTo' "$demo_dir/deploy.json")
export PONDER_LOCAL_CONTRACT
```

## 启动索引器

在同一终端 B 中运行以下命令，使索引器继承刚才设置的三个环境变量。`--root` 指向包含 Go 入口和 `schema.json` 的示例目录，`--schema` 为这次索引指定独立的 PostgreSQL 命名空间。

```sh
./bin/ponder start --root ./examples/erc20 --schema ponder_go_erc20_demo
```

CLI 会调用 PATH 中的 `go` 构建示例，先打开 HTTP 服务，在历史同步完成后继续跟踪新区块。回填期间可查看 `/health` 和 `/status`，`/ready` 返回 503。临时 RPC 连接或网关错误会触发退避重试，恢复到已提交进度后 `/ready` 返回 200。保持终端 B 运行。日志会给出实际监听地址，默认从 `127.0.0.1:42069` 开始，端口占用时会尝试下一个端口。

## 查询索引结果

在终端 C 执行。若启动日志显示其他端口，先相应修改 `base`。

```sh
base=http://127.0.0.1:42069
curl -fsS -o /dev/null -w '%{http_code}\n' "$base/ready"
curl -fsS "$base/status" | jq .
curl -fsSG "$base/sql/db" \
  --data-urlencode 'sql={"json":{"sql":"SELECT id, balance FROM account ORDER BY id","params":[]}}' \
  | jq '.rows'
```

`/ready` 应返回 HTTP 200。在上述全新链上，`/status` 中的 `local.block.number` 为 1。SQL 返回两行；使用 Anvil 默认账户时结果如下。示例按收到的事件累计净变动，因此零地址扣减 25，部署账户增加 25。`balance` 以十进制字符串返回。

```json
[
  {"id": "0x0000000000000000000000000000000000000000", "balance": "-25"},
  {"id": "0xf39fd6e51aad88f6f4ce6ab8827279cfffb92266", "balance": "25"}
]
```

| HTTP 接口 | 用途 |
| --- | --- |
| `GET /health`、`GET /ready` | 检查服务是否响应、是否就绪。 |
| `GET /status` | 读取各链上次提交的索引进度。 |
| `GET /sql/db` | 在应用定义的表和视图上执行只读查询。将 SQL 和参数放在上例的 JSON 对象中，再对 `sql` 参数进行 URL 编码。 |
| `GET /sql/live` | 用同样的 `sql` 参数建立 SSE 订阅。先用 `/sql/db` 读取当前结果；订阅在相关表变动且结果改变时发送数据。 |
| `GET /metrics` | 以 Prometheus 文本格式读取服务指标。 |

服务就绪后，两个重叠的 `/sql/db` 请求若使用相同的 `sql` 参数，且依赖表没有变化，可以共用一次数据库查询。最后一个请求返回后，Go 可以回收该结果。稍后再发相同的请求，可能会重新执行 SQL。[并发查询验证](../parity/runs/native-concurrent-query-cache/RESULT.md)

### 查看版本与运行配置

读取应用的 `/metrics`，可以核对当前进程使用的 Go 版本、启动命令和业务数据库。下面是用 `ponder start` 启动 PostgreSQL 默认多链索引器时的两个样本。

```text
ponder_version_info{major="0",minor="18",patch="2",version="0.18.2-go.0"} 1
ponder_settings_info{command="start",database="postgres",ordering="multichain"} 1
```

`database` 为 `postgres` 或 `pglite`。写入进程的 `ordering` 为 `multichain`、`omnichain` 或 `experimental_isolated`。热重载子进程报告 `command="dev"`。抓取独立的 `ponder serve` 进程时，配置样本为 `ponder_settings_info{command="serve",database="postgres"} 1`。

直接调用 `runtime.LaunchApplication` 时，若未指定 CLI 命令，传入索引器会报告 `start`，仅启动查询服务会报告 `serve`。自行把 `query.Server` 挂到 HTTP 路由时，可调用 `server.SetApplicationMetrics("serve")` 为独立查询服务发布相同的进程信息。[命令与数据库验证](../parity/runs/native-process-info/RESULT.md)

### 查看每条链的同步位置

抓取 Go **写入进程**的 `/metrics`，用 `chain` 标签选择配置中的链名。下面的命令只显示已有样本。

```sh
curl -fsS http://127.0.0.1:42069/metrics | grep -E '^ponder_(sync_(block|is_)|indexing_timestamp)'
```

| 指标 | 如何解读 |
| --- | --- |
| `ponder_sync_block` | 写入进程已处理的区块高度。分叉回滚后，高度可以下降。 |
| `ponder_sync_block_timestamp` | 上述区块的 Unix 时间戳，单位为秒。 |
| `ponder_indexing_timestamp` | 已提交的索引进度所对应的链上时间，单位为 Unix 秒。默认多链与 Isolated 各自推进，每个 Omnichain 标签显示同一全局进度。 |
| `ponder_sync_is_realtime` | 链进入实时阶段时为 1。如果这条链随后完成有限区间，变为 0。 |
| `ponder_sync_is_complete` | 链完成配置的有限区间时为 1。只做历史回填就已完成的链会直接发布此值。 |

新进程在取得进度或进入对应阶段后才发布样本。只做回填的链可以一直没有实时状态样本。只监听日志的双库 Omnichain 作业完成时，高度可到达已核验的扫描终点，即使最后一条匹配日志在更早的区块。需要判断 RPC 故障是否影响整个部署时，查询 `/ready`。独立 `serve` 进程有自己的注册表。自行调用运行器时，将 `metrics.WithChainSync(ctx, registry)` 传给 `RunIndexing` 或双库运行器的 `Run`。[运行与重启验证](../parity/runs/native-chain-sync-metrics/RESULT.md)

例如，`ponder_indexing_timestamp{chain="mainnet"}` 可以查看主网回调已处理到的链上时间。若两条 Omnichain 链在同一秒出块，按全局顺序提交第一条链的区块后，两个标签都会显示这一秒。第二条链的实际区块高度仍可通过 `ponder_sync_block` 单独查询。分叉回滚时索引时间可以下降。双库 Omnichain 在完成经核验的有限区间后，将索引时间更新为各链扫描终点中的最晚时间，即使尾部没有匹配事件。[提交、回滚与重启验证](../parity/runs/native-indexing-timestamp/RESULT.md)

### 查看 Go 回调耗时

抓取写入进程的 `/metrics`，可按配置中的链名和事件名查看 setup、历史回填及实时追块的回调耗时。下面的 PromQL 返回过去 5 分钟各回调的 P95，单位为毫秒。

```promql
histogram_quantile(0.95, sum by (le, chain, event) (rate(ponder_indexing_function_duration_bucket[5m])))
```

例如，`ponder_indexing_function_duration_count{chain="mainnet",event="Token:Transfer"}` 表示已记录多少次执行。回调返回错误时不采样。回调正常返回后，即便事务随后回滚，已经产生的样本也会保留。实际重放该回调时会再采样。双库事件回调捕获可重试错误并返回成功时，会先采样再由运行器处理错误。setup 会先检查该错误。直接调用 Go 运行器时，可用 `metrics.WithHandlers(ctx, registry)` 指定注册表。[普通索引器与双库验证](../parity/runs/native-handler-duration/RESULT.md)

### 查看历史回填耗时

在运行索引器的进程上读取 Prometheus 指标。将端口换成应用实际监听的端口。

```sh
curl -fsS http://127.0.0.1:42069/metrics | grep '^ponder_historical_'
```

| 指标 | `step` 和含义 |
| --- | --- |
| `ponder_historical_extract_duration` | `format` 整理同步库查询返回的行，`build` 组装原始事件，`decode` 解码供 Go 回调使用的事件。 |
| `ponder_historical_transform_duration` | `prefetch` 调度预取，`begin` 开启业务事务，`index` 执行索引回调，`load` 刷新写入缓存，`finalize` 推进最终确认位置，`commit` 提交业务事务。 |

读数是当前进程内已完成步骤的累计**毫秒数**，按步骤聚合所有链。可用两次抓取之差观察这段时间内各步骤的耗时。并发链上的时间会分别累加。一笔事务后续回滚时，此前已完成步骤的耗时仍会保留。未执行的步骤没有样本，例如直接在内存中构建事件时不会产生同步库的 `format` 样本。

`runtime.NewIndexer` 和 `runtime.NewIndexerFromSource` 在首次追平过程中计入已达到最终确认范围的区块。双库 `historical.RuntimeRunner` 按实际回填阶段计时。实时追块和实时分叉重放均沿用原有累计值。独立 `serve` 进程拥有自己的指标注册表，要看回填耗时应抓取写入进程。`runtime.LaunchApplication` 自动连接查询服务的注册表。直接调用 `Run` 时，可传入 `metrics.WithHistorical(ctx, registry)`，再用 `registry.Collect(ctx)` 读取。[运行时验证](../parity/runs/native-historical-duration-metrics/RESULT.md)

在写入进程上执行下面的 PromQL 查询，即可查看历史数据的等待和处理耗时。

```promql
ponder_historical_concurrency_group_duration
```

`group="extract"` 累计等待下一批历史数据就绪的毫秒数，`group="transform"` 累计消费这批数据的毫秒数，包括其中执行的回调和数据库写入。启用预取时，只计算消费端实际等待数据的时间。两组按进程汇总所有链，支持小数毫秒。并行链的耗时会累加；要查看整次回填经过的时间，可使用下节的起止时间。索引指标重置会保留这两个累计值，重启进程后从新注册表开始记录。[分组计时验证](../parity/runs/native-historical-group-duration/RESULT.md)

### 查看历史回填的区块数

写入进程的 `/metrics` 按 `chain` 提供三个区块数。区间包含起点和终点。比如从第 100 块到第 104 块，总数为 5。

| 指标 | 含义 |
| --- | --- |
| `ponder_historical_total_blocks` | 本次历史扫描覆盖的区块数 |
| `ponder_historical_cached_blocks` | 扫描开始时已有覆盖的区块数，包含来源范围间无需重新取数的高度 |
| `ponder_historical_completed_blocks` | 本次扫描新补齐的区块数，包含已扫过但没有事件的区块 |

以下 PromQL 显示各链还需获取的区块数。三个值均为 0 意味着当前回填区间为空。

```promql
ponder_historical_total_blocks - ponder_historical_cached_blocks - ponder_historical_completed_blocks
```

单库写入进程在首轮扫描完成后，根据已经确认的连续区间发布快照。Omnichain 只计入全局排序已允许处理的区间。双库默认多链和 Isolated 在启动时统计已验证的持久化进度，随后按成功提交的历史区块推进。启动时离线并直接加入实时阶段的链没有本次回填样本。

双库来源扫描会复用已有区间，重叠来源只计算一次。关闭 RPC 缓存时，正在运行的来源扫描将已扫过的范围计入 `completed_blocks`。已完成的有限作业再次运行时，可以复用整个持久化结果。这些数值描述区块取数进度，回调的提交位置可查看 `ponder_indexing_timestamp`。[缓存、空区间与重启测试](../parity/runs/native-historical-block-counts/RESULT.md)

### 查看回填覆盖的链上秒数

单库 Go 项目使用 `ponder start` 运行时，可在 `/metrics` 查看下列三个指标。默认多链和 Isolated 分别计算每条链，Omnichain 使用所有链共同的历史区间。有限历史回填运行器（`historical.Runner`）和双库运行器（`historical.RuntimeRunner`）也发布这三个指标。双库默认多链、Isolated 在有限作业或持续索引的首次回填时按链计算，双库有限区间 Omnichain 使用共同的历史区间。直接使用 Go API 时，可将 `metrics.WithHistorical(ctx, registry)` 传给运行器。

| 指标 | 含义 |
| --- | --- |
| `ponder_historical_total_indexing_seconds` | 本轮起始区块与历史结束检查点之间的链上秒数，结束位置受开启作业时的最终性约束。 |
| `ponder_historical_cached_indexing_seconds` | 本轮开始时，业务库已提交并能恢复的链上秒数。 |
| `ponder_historical_completed_indexing_seconds` | 从恢复位置起，本轮已处理的链上秒数。每次成功提交历史分组后更新，完成时包括末尾没有事件的区间。 |

下列查询显示每条链已覆盖的秒数。若起止区块具有相同时间戳，总秒数为零。判断作业是否结束可结合运行器返回的完成状态。

```promql
ponder_historical_cached_indexing_seconds + ponder_historical_completed_indexing_seconds
```

单库和双库索引器都从本次启动可恢复的业务提交位置计算已缓存秒数。即使禁用 RPC 缓存，重启后仍能显示已处理的时间。首次回填期间遇到暂时性故障，重试前已提交的工作仍算入本轮完成秒数。切换到实时追块后，这三个值保留在首次回填完成时的读数。[单库重试与重启验证](../parity/runs/native-atomic-chain-time/RESULT.md)

双库 Isolated 按链结束回填。启动时离线、恢复后直接进入实时阶段的链，本轮没有历史回填样本。可用 `ponder_sync_block` 查看它加入后的处理高度。[双库回填与离线重启验证](../parity/runs/native-dual-chain-time/RESULT.md)

例如，区间为链上时间 100 到 130，恢复位置为 115。启动时三项依次为 30、15、0，成功结束时为 30、15、15。有限历史回填运行器按链确定区间。双库 Omnichain 以最早起点和共同最终性确定历史区间，各链仍使用自己的恢复位置。若最后一批含有晚于共同最终性时间的事件，已缓存秒数与本轮完成秒数之和可能暂时超过总量。回填成功结束时会将进度对齐到历史区间终点。[双库中断与恢复用例](../historical/omnichain_finalized_tail_test.go)

### 查看历史回填的起止时间

抓取写入进程的 `/metrics`。以下 PromQL 表达式按链计算本次回填的墙钟耗时，单位为秒。

```promql
ponder_historical_end_timestamp_seconds - ponder_historical_start_timestamp_seconds
```

两个指标都带 `chain` 标签，使用写入进程的系统时间，四舍五入到最近的 Unix 秒。回填未完成时只有开始时间，表达式会在结束时间发布后返回结果。同一秒内完成的回填可以得到 0。查看最近一个已处理区块的链上时间可用 `ponder_sync_block_timestamp`。

默认多链和 Omnichain 为参与链报告同一组起止时间。单库入口在首次成功追平时记录结束时间。双库默认多链在已提交的历史区间结束时记录，双库 Omnichain 会先核验整个区间的扫描进度。Isolated 按链记录，健康链可以先结束。已初始化的双库 Isolated 在某条链离线时冷重启，该链恢复后直接进入实时恢复流程，本次运行不会为它生成历史起止时间。后续实时轮询和重放保留已发布的时间。[实现及验证](../parity/runs/native-backfill-wall-clock/RESULT.md)

### 在分叉后复用按高度读取的 RPC 结果

普通 Go 运行器开启 RPC 缓存后，回调可用 `rpc.Client.CallCached` 重复读取已最终确认的数据。例如，`eth_getBalance` 在参数中指定 `"0x64"`，缓存就记录第 100 块。若链回滚到第 100 块，重放时会复用该结果。若共同祖先是第 99 块，下一次读取会重新请求节点。全局回滚需要重放其他链的回调时，每条受影响的链按自己的回退高度清理。处理函数失败时，本次事务新写入的缓存也会回滚。

区块查询、状态读取、存储证明和费用历史可使用显式十六进制高度。支持 EIP-1898 的状态读取也可传仅含 `blockNumber` 的对象。对于 `eth_getLogs`，同时指定数值 `fromBlock` 和 `toBlock` 时，以结束高度判断整个区间能否复用。只给区块哈希、动态标签或自定义方法的结果会在该链分叉时清除。需要随新区块变化的数据应使用 `Call`。[两种数据库上的分叉测试](../parity/runs/native-rpc-rewind-heights/RESULT.md)

### 检查基准使用的历史 RPC 节点

运行完整回填前，可以先检查自建或公开的归档节点。将 `PONDER_RPC_URL_1` 设为 Ethereum 节点地址。四链 Uniswap V4 还会读取 `PONDER_RPC_URL_130`（Unichain）、`PONDER_RPC_URL_10`（Optimism）和 `PONDER_RPC_URL_8453`（Base）。在仓库根目录运行以下命令。加上 `--chain-id 8453` 可单独检查 Uniswap 的 Base 节点。

```sh
probe=parity/runs/native-benchmark-input-coverage/check_archive.py
python3 "$probe" reth
python3 "$probe" uniswap
```

工具在每个工作负载的每条链上选取三个有匹配事件的历史高度，检查包含完整交易的区块、合约过滤后的日志，以及产生这些日志的交易收据。每个通过的高度输出一行 JSON。节点缺少历史数据或返回不同内容时，工具会报告对应的链或高度并以非零状态退出。抽查通过后，完整回填仍需覆盖配置中的整个区间。[样本高度与预期摘要](../parity/runs/native-benchmark-input-coverage/archive-samples.json) · [公开节点实测](../parity/runs/native-benchmark-input-coverage/RESULT.md#historical-blocks-logs-and-receipts)

### 测量索引器启动到就绪的时间

先构建 CLI，再选一个空闲的本机端口。下面的命令使用项目已有的数据库和 RPC 配置，计时包含 CLI 构建并启动项目的时间。测量已编译的索引器时，在 `--` 后直接填写该二进制的启动命令。将 `INDEXER_ROOT` 设为项目目录，将 `BENCHMARK_SCHEMA` 设为本轮测试的部署命名空间。

```sh
python3 parity/simulation/benchmarks/ready.py --port 42079 --timeout 3600 -- \
  ./bin/ponder start --root "$INDEXER_ROOT" --schema "$BENCHMARK_SCHEMA" \
  --hostname 127.0.0.1 --port 42079
```

脚本从启动指定进程开始计时，每次未就绪后等待 50 毫秒再请求 `/ready`。首次收到 HTTP 200 后，脚本停止本轮写入器，向标准输出写入 `secondsToFirstHTTP200`，单位为秒。超时或进程提前退出会使脚本以非零状态退出。索引器日志写到标准错误。

比较预热后的历史回填时，每轮都应给目标部署准备相同的同步缓存，并查验各业务表的行数为零。两端使用相同的区块范围、节点响应和 PostgreSQL 设置。计时后按主键核对各业务表的行数和内容。[Go 缓存预热](#为新部署复用已确认的静态日志缓存) · [两套程序的对照记录](../parity/runs/native-paired-benchmark-startup/RESULT.md)

仓库提供了 rETH 和 Uniswap V4 的 Go 基准程序。先将 `PGDATABASE` 设为专用测试数据库名，通过 libpq 的 `PGHOST`、`PGPORT`、`PGUSER` 和认证设置连接该库，并确保 `psql` 在 `PATH` 中。rETH 从 `PONDER_RPC_URL_1` 读取以太坊历史数据。Uniswap V4 还需要 `PONDER_RPC_URL_130`、`PONDER_RPC_URL_10` 和 `PONDER_RPC_URL_8453`。可使用能返回相应高度日志及完整交易区块的自建节点。下面先用八个真实区块运行 rETH。

```sh
bench=parity/simulation/benchmarks
go build -o bin/benchmark-writer "$bench/writer.go"
python3 "$bench/trial.py" reth --excerpt --writer ./bin/benchmark-writer --port 42079 --timeout 300
```

去掉 `--excerpt` 会运行 rETH 的全部 4,600,001 个区块。把工作负载改为 `uniswap` 会运行四条链的 24,300,004 个区块。按数据量调整 `--timeout`，它只限制计时阶段。程序先在独立部署中预热日志缓存，再把覆盖区间复制给新的目标部署。确认每个回调的缓存覆盖整个区间且所有业务表为空后，才启动计时。逐表对账通过后，输出包含区间、耗时、摘要以及两个部署的命名空间。再次运行时可用 `--donor` 传入上次输出的缓存来源，每轮都会创建新的目标。数据保留在指定的测试库中供复查。[Go 基准程序](../parity/simulation/benchmarks/writer.go) · [运行脚本](../parity/simulation/benchmarks/trial.py)

对于完整的 rETH 和 Uniswap V4 基准，仓库已保存每条链、每张业务表的预期行数和 SHA-256。目标部署跑到结束高度后，把 `PGHOST`、`PGPORT`、`PGDATABASE` 和 `PGUSER` 指向本轮 PostgreSQL 测试库，通过 libpq 配置认证，再执行下面的命令。脚本在同一个只读事务中核对所有业务表，有差异时返回非零退出码并列出对应的链和表。[预期结果与复现方法](../parity/runs/native-benchmark-reference-rows/RESULT.md)

```sh
proof=parity/runs/native-benchmark-reference-rows
python3 "$proof/verify_rows.py" reth "$RETH_SCHEMA"
python3 "$proof/verify_rows.py" uniswap "$UNISWAP_SCHEMA"
```

若要单独核对完整 rETH 归档，可以在一次性 PostgreSQL 数据库中用 Go 解码全部日志并重建业务表。将 `RETH_ARCHIVE` 指向 461 个压缩窗口所在的目录。在仓库根目录执行以下命令。工具会创建 `ponder_go_reth_reference`，同名 schema 已存在时会退出。四张表应共有 696,336 行；逐表摘要能检出行数相同但余额或授权额度错误的情况。[全区间对账记录](../parity/runs/native-benchmark-reference-rows/RESULT.md#full-reth-archive-in-postgresql)

```sh
go run "$proof/load_reth.go" "$RETH_ARCHIVE"
python3 "$proof/verify_rows.py" reth ponder_go_reth_reference
```

要核对 Uniswap V4，请将 `PONDER_TEST_POSTGRES` 设为一次性 PostgreSQL 连接串，将 `UNISWAP_ETHEREUM_ARCHIVE`、`UNISWAP_UNICHAIN_ARCHIVE`、`UNISWAP_OPTIMISM_ARCHIVE` 和 `UNISWAP_BASE_ARCHIVE` 分别指向对应链的压缩归档目录。在仓库根目录执行以下命令，可用同一套 Go 回调字段映射和数据库类型核对全部池记录与兑换记录。输出包含每条链两张表的行数和 SHA-256。每条链使用独立连接的临时表，连接关闭时自动清除。记录完整索引耗时仍需启动写入器并等待 `/ready`。[归档格式与下载方式](../parity/runs/native-uniswap-ethereum-input/RESULT.md#reproduce-the-archive) · [逐链预期值及核对方法](../parity/runs/native-benchmark-reference-rows/RESULT.md#full-uniswap-v4-archive-in-postgresql)

```sh
go test -v -count=1 -timeout=3h -p 1 -tags 'simulation uniswaparchive' \
  -run '^TestUniswapV4BenchmarkBusinessRows$' ./runtime
```

只核对一条链时，例如 Ethereum，可将 `-run` 改为 `'^TestUniswapV4BenchmarkBusinessRows$/^ethereum$'`。此时只需该链的归档目录和数据库连接。复验竞态检测时在 `go test` 后加 `-race`。

### 查看数据库操作

写入进程和独立的 `ponder serve` 进程分别在自己的 `/metrics` 中报告数据库操作。PostgreSQL 和 PGlite 都记录带方法名的操作，包括同步块读写、区间查询、RPC 缓存读写和通过校验后执行的只读 SQL。比如，要查看最近五分钟只读 SQL 的第 95 百分位耗时（毫秒），可在 Prometheus 中查询：

```promql
histogram_quantile(0.95, sum by (le) (rate(ponder_database_method_duration_bucket{method="readonly_query"}[5m])))
```

`ponder_database_method_error_total{method="readonly_query"}` 统计该方法执行失败的次数。每次带标签的尝试各记录一次耗时，包括重试成功前的失败。进入数据库前被 HTTP 校验拒绝的请求不会产生只读 SQL 样本。直接使用 `store.SourceQueryBuilder` 时，可将 `metrics.WithDatabase(ctx, registry)` 传给操作，并为 `Wrap` 或 `Transaction` 选用固定的方法名，避免把 SQL 或业务 ID 用作标签。

PostgreSQL 还提供 `ponder_postgres_query_total{pool="…"}`。单库和独立 `serve` 进程通过 `store.OpenPostgres` 打开的连接池名为 `default`。双库写入进程的业务库和同步库分别为 `user` 和 `sync`，交给查询构造器的外部专用连接为 `dedicated`。例如，`sum by (pool) (rate(ponder_postgres_query_total[5m]))` 给出每秒提交的 SQL 数。一项只读操作可以包含多条 SQL，因为设定只读事务和搜索路径也需要执行语句。计数覆盖通过 Go 存储层显式提交的 `Query` 和 `Exec`，包括执行失败的语句。驱动内部的事务控制、独立通知连接和绕过这些方法的管理操作均不计入。PGlite 只报告数据库方法指标。

### 查看回调 SQL 和缓存耗时

Go 写入进程在 `/metrics` 暴露两个毫秒直方图，适用于单库和双库的 PostgreSQL、PGlite。下面的 PromQL 按业务表和操作查看最近五分钟缓存访问数据库的 P95 耗时。

```promql
histogram_quantile(0.95, sum by (le, table, method) (rate(ponder_indexing_cache_query_duration_bucket[5m])))
```

`find` 对应缓存未命中后完成的一次查库，`load` 对应为一张表预取一批预测行，`flush` 对应一张表的一批插入或更新写入。内存命中、空批次和失败的缓存操作都不产生样本。

`ponder_indexing_store_raw_sql_duration` 记录回调 SQL 进入保存点后执行和清理所用的时间，包括数据库报错后的恢复。SQL 校验和执行前的缓存刷盘另行处理。比如，`increase(ponder_indexing_store_raw_sql_duration_count[5m])` 可估算最近五分钟回调提交了多少条 SQL。两组数据都在进程内累计。自行启动运行器时，传入 `metrics.WithHandlers(ctx, registry)` 即可采集。[执行失败和事务恢复测试](../store/sql_test.go)

### 查看回调查链耗时和请求来源

类型化 Go 处理函数通过 `args.Context.Client` 查链时，写入进程会记录每个高层方法的耗时。下面的 PromQL 按方法显示最近五分钟的第 95 百分位耗时，单位为毫秒。一次 `ReadContract` 包含内部重试和最终结果，成功与失败都产生一个耗时样本。

```promql
histogram_quantile(0.95, sum by (le, action) (rate(ponder_indexing_rpc_action_duration_bucket[5m])))
```

要查看读取结果的来源，可以按链、RPC 方法和来源统计每秒请求数。

```promql
sum by (chain, method, type) (rate(ponder_indexing_rpc_requests_total[5m]))
```

`rpc` 表示前台向节点请求，`database` 表示从持久缓存命中，`prefetch_database` 和 `prefetch_rpc` 表示回调使用了提前查库或向节点请求的结果。重试会产生新的请求。普通 Multicall 按成员记录缓存命中和节点返回的结果。整个批次在传输层失败时，没有可计入的成员结果。原始 `Request` 仅对索引客户端跟踪的 RPC 方法计数。直接使用 `indexing.Client` 时，将 `metrics.WithRPC(ctx, registry)` 传给客户端方法。[请求与缓存用例](../indexing/source_client_requests_test.go) · [预取用例](../indexing/source_prefetch_test.go)

### 查看 RPC 预取次数

Go 索引客户端根据历史回调预测后续的合约读取。`ponder_indexing_rpc_prefetch_total` 按配置的链名、方法 `eth_call` 和预取类型计数。要比较各链最近五分钟的数据库查找量与提前发送给节点的请求量，可以使用下面的 PromQL。

```promql
sum by (chain, type) (increase(ponder_indexing_rpc_prefetch_total{method="eth_call"}[5m]))
```

`type="database"` 计入提交给持久缓存的预测条数，同一批的重复预测只算一次。缓存命中后可以直接使用结果。关闭这条链的缓存时，索引器仍可为更有把握的预测发送 RPC。每次发起请求时，`type="rpc"` 增加一次，包括之后返回错误的请求。普通回调查链或读取已预取的结果都不会增加这个计数。通过 `runtime.LaunchApplication` 启动的写入进程自动接入。直接使用 `indexing.ClientSet` 时，将 `metrics.WithRPC(ctx, registry)` 传给 `Prefetch`。[双后端示例](../indexing/source_prefetch_test.go)

### 查看 RPC 耗时与错误数

从写入进程读取 `/metrics`，用 `chain` 和 `method` 标签筛选链名与 JSON-RPC 方法。下面的 PromQL 查询给出过去 5 分钟内各链、各方法成功请求的 P95 耗时，单位为毫秒。

```promql
histogram_quantile(0.95, sum by (le, chain, method) (rate(ponder_rpc_request_duration_bucket[5m])))
```

`increase(ponder_rpc_request_error_total[5m])` 给出同一时间窗口内失败尝试次数的估算值。例如一次区块请求先失败两次、第三次成功，会增加两个错误和一个耗时样本。耗时从取得请求槽位及端点后开始计算。缓存直接返回结果时没有 RPC 尝试。

`runtime.LaunchApplication` 自动为写入进程接入统计，覆盖历史回填和实时追块。自行启动运行器时，可将 `metrics.WithRPC(ctx, registry)` 传入 `Run` 或 `RunIndexing`。通过来源配置创建的客户端使用配置中的链名。手动创建 `rpc.Client` 时，在发起请求前设置 `ChainName`。[请求与缓存测试](../rpc/custom_transport_test.go) · [运行中采集指标](../runtime/historical_metrics_test.go)

### 查看实时区块延迟

普通 Go 索引器的三种排序，以及双库默认多链和 Isolated 的持续索引作业，都会在写入进程的 `/metrics` 提供两个按链名分组的直方图，单位为毫秒。成功提交一个轮询收到的链头后，`ponder_realtime_block_arrival_latency` 记录区块时间戳到本机收到区块的耗时，`ponder_realtime_latency` 记录接收区块到业务事务提交的耗时。前者受节点和写入主机的时钟偏差影响。每个接受的链头各产生一个样本，轮询重复结果、历史回填和为追上该链头而补读的中间区块均不计数。

使用 `runtime.NewIndexer` 时，首次追平后对新出现的链头开始采样。Omnichain 等待其他链推进期间，重复轮询同一链头会保留第一次接收的时间。如果新的链头在等待期间取代旧链头，后续按高度补读旧区块时不会产生旧链头样本。分叉重放其他链已接受的同一链头也不会重复计数。[普通索引器实测](../parity/runs/native-atomic-head-latency/RESULT.md)

以下 PromQL 查询给出各链过去五分钟从接收到提交的第 95 百分位耗时。

```promql
histogram_quantile(0.95, sum by (chain, le) (rate(ponder_realtime_latency_bucket[5m])))
```

用 `runtime.LaunchApplication` 启动写入进程时会自动接入指标。直接使用普通索引器时，可将 `metrics.WithRealtime(ctx, registry)` 传给 `RunIndexing`；双库运行器也可通过 `Run` 接收同一上下文。若直接消费 `runtime.StreamSourceOmnichain` 的内置轮询流，应用可在处理成功后对带有 `BlockCallback` 的实时事件调用 `BlockCallback(true)`。每个确认函数只处理第一次调用。[实时延迟测试](../parity/runs/native-realtime-head-latency/RESULT.md)

### 查看发生分叉的链

在写入进程的 `/metrics` 中，`ponder_realtime_reorg_total{chain="mainnet"}` 表示这个进程观测到并成功处理的 mainnet 分叉次数。一次分叉即使替换多个区块，或引起其他链的回调重放，也只给发生分叉的链加一。下面的 PromQL 查询估算每条链在过去一小时新增的次数。

```promql
increase(ponder_realtime_reorg_total[1h])
```

一条链首次成功回滚未确认区块时，第一个样本的值为 1。Prometheus 需要同一条链的至少两个样本才能计算 `increase`，刚出现分叉时可以直接查看计数器的当前值。节点暂时离线、相同链头的重复轮询，以及超过最终确认边界而被拒绝的回滚，都没有成功回滚的样本。双库运行器在收到协调回滚的成功结果后计数，有限区间内已经写入的未确认区块同样适用。写入进程如果在结果返回前退出，恢复时可能只能从数据库查到这次回滚。新的指标注册表从空开始。

`runtime.LaunchApplication` 自动接入此指标。直接运行索引器时，把 `metrics.WithReorgs(ctx, registry)` 传给 `RunIndexing` 或双库运行器的 `Run`。[真实节点分叉与 HTTP 指标](../runtime/mixed_source_reorg_test.go) · [双库回滚与恢复](../historical/live_runtime_bounded_reorg_test.go)

## 重开索引或只提供查询

保留运行中的 `start`，在另一个终端配置同一个 `PONDER_LOCAL_DATABASE_URL`。使用相同的业务命名空间，选择另一个 HTTP 端口。查询进程只需要数据库连接，RPC 和合约地址由写入进程使用。

```sh
./bin/ponder db list --database-url "$PONDER_LOCAL_DATABASE_URL"
./bin/ponder serve --root ./examples/erc20 --schema ponder_go_erc20_demo --port 42070
```

在 `http://127.0.0.1:42070` 使用上文的 SQL 和 SSE 接口。`serve` 会核对 `schema.json`、排序模式和当前数据库格式。首次部署请先用 `start` 初始化数据库。使用较早版本启动的同格式索引器时，重启写入进程一次即可安装通知触发器。后续提交和重组回滚都会唤醒独立查询进程。写入进程停止后仍可查询最后一次提交的结果。

查询进程可以使用独立的 PostgreSQL 登录角色。下面的示例假设 `indexer_reader` 已有目标数据库的连接权限。由数据库所有者在写入部署初始化后执行，再把读角色的连接地址设为查询进程的 `PONDER_LOCAL_DATABASE_URL`。新增业务表或视图后要给读角色授予相应的 `SELECT` 权限。

```sql
GRANT USAGE ON SCHEMA ponder_go_erc20_demo, ponder_go_erc20_demo_sync TO indexer_reader;
GRANT SELECT ON ponder_go_erc20_demo.account,
                ponder_go_erc20_demo._ponder_go_meta,
                ponder_go_erc20_demo._ponder_go_progress,
                ponder_go_erc20_demo_sync._ponder_go_meta TO indexer_reader;
```

自行编写入口时，写入端调用 `Store.EnableQueryNotifications`，查询端使用 `store.OpenExisting` 和 `query.NewAtNamespace`。PostgreSQL 的监听连接暂时不可用时，每 250 毫秒重试。恢复后，原 SSE 流重新读取当前结果。断线期间的多次提交可能合并为一次推送。[生成项目与读角色实测](../parity/runs/native-standalone-serve/RESULT.md) · [断线恢复实测](../parity/runs/native-query-reconnect/RESULT.md)

完成后，分别停止查询服务、终端 B 的索引器和终端 A 的 Anvil。若要丢弃本次教程数据，运行 `docker stop ponder-erc20-guide`，并删除终端 B 中 `$demo_dir` 指向的临时目录。

## 开发时自动重载

在原生 Go 项目目录中启动开发模式。它会监视 Go 源码、模块文件、JSON 配置和 SQL 文件，开发服务器会打印实际监听地址和数据所在的 schema。

```sh
ponder dev --hostname 127.0.0.1 --port 42069 --schema ponder_go_demo
```

保存修改且编译成功后，CLI 会停止上一个进程并启动新的索引器。编译失败时，之前成功启动的进程继续运行，下一次编辑会重新构建。开发 schema 的名字由前缀和项目内容的摘要生成，修改处理函数或表定义会选择新的命名空间并重新索引。按 Ctrl+C 退出。

当标准输出和标准错误连接到同一个交互终端时，`ponder dev` 在日志下方显示编译和重载状态。通过 `runtime.LaunchApplication` 启动的应用还会显示实际 HTTP 地址、是否追上链头，以及每条已有 checkpoint 的链最近提交的区块。即使指定 `--port 0`，也可以使用显示的地址查询。重组期间区块号可能回退。自定义 HTTP 入口只显示进程和构建状态。

使用 `runtime.NewIndexer` 时，每条链和每个 Go 回调都有一行统计信息。下例中的 `Transfer` 回调已成功执行 28 次。

```text
local  block 119  RPC 7.5 req/s  backfill 60%  ETA 10s
Token:Transfer  calls 28  avg 0.650 ms
```

- **RPC 速率**按最近最多 100 次终端采样之间的实际请求数计算，包含重试和回调中的查链请求。命中 RPC 缓存时不会发送请求。
- **回填进度**是当前扫描范围内已完成的区块数除以总区块数。范围从最早来源的起始块到最近获取的链头，如有结束块则取较低者。区块号来自已提交的 checkpoint，百分比只计已完成所有回调的区块。重启后计入已完成区间，重组后重新计算。运行器至少采到两段各五秒以上的实际处理进度后，才显示剩余时间估算。
- **回调次数和平均耗时**按回调名汇总。计数来自本次进程成功返回的调用。重组后重新执行的回调会再次计数，热重载后重新开始统计。

需要普通日志时使用 `ponder dev --disable-ui`。管道或文件重定向、`--log-format json`、`--log-level silent` 和 `TERM=dumb` 都会自动关闭进度显示。[终端与双后端测试](../parity/runs/native-dev-progress/RESULT.md)

`--hostname` 和 `--port` 也可用于 `start` 和 `serve`。端口 0 让操作系统分配空闲端口。使用 `runtime.LaunchApplication` 的 Go 应用会读取这两个选项。自行创建 HTTP 服务的应用可从 `PONDER_HOSTNAME`、`PONDER_PORT` 读取对应值。

## 控制 CLI 和 Go 应用日志

```bash
ponder --log-format json start --log-level info
ponder dev -v
ponder serve --log-level warn --log-format=json
```

`--log-level` 支持 `trace`、`debug`、`info`、`warn`、`error`、`fatal` 和 `silent`。默认是 `info`。显式级别优先，其次是 `-vv` 或 `--trace`、`-v` 或 `--debug`，再其次是环境变量 `PONDER_LOG_LEVEL`。`--log-format` 支持 `pretty` 和 `json`，默认 `pretty`。全局选项可以放在子命令前后。

CLI 和生成的 Go 应用将诊断写到标准错误，`--log-format json` 每行输出一条记录，包含毫秒 Unix 时间戳 `time`、数值级别 `level` 和消息 `msg`。例如 `debug` 为 20，`info` 为 30，`error` 为 50。`db list`、checkpoint 编解码等命令继续把结果写到标准输出，脚本可以分别重定向两个流。

`dev`、`start` 和 `serve` 把有效设置通过 `PONDER_LOG_LEVEL` 和 `PONDER_LOG_FORMAT` 传给子进程。自定义 Go 入口可用 `logging.New(os.Stderr, logging.Environment())` 创建同配置的日志器，用 `runtime.Options{Logger: logger}` 接收索引期间的诊断。应用自己直接写入标准输出或标准错误的文本仍由应用控制。[生成项目与测试](../parity/runs/native-cli-logging/RESULT.md)

## 用于自己的项目

在自己的工作目录中安装 CLI、创建索引器并构建。首次使用需要能访问 Go 模块代理或 GitHub。

```sh
go install github.com/ysh0566/ponder-go/cmd/ponder@main
"$(go env GOPATH)/bin/ponder" init my-indexer
cd my-indexer
go mod tidy
go build .
```

使用 PostgreSQL 时，通过数据库 URL 连接服务。使用 PGlite 时，在生成项目中执行 `npm install` 安装固定的数据库驱动。两种方式都用 Go 编写回调。[本地 PGlite](#使用本地-pglite)

如果设置了 `GOBIN`，CLI 位于该目录。要使用自己的仓库地址，可在项目中执行 `go mod edit -module 你的模块路径`。生成的项目包含自己的 `go.mod`、Go 事件处理函数和表定义。沿用上文的数据库、RPC 和合约地址，在项目目录执行 `ponder start --schema ponder_go_my_indexer`，其中 `ponder` 取安装后的实际路径。

- **从 Go 示例开始。** 在生成的项目中修改 `schema.json` 定义表和主键，在 `network.json` 设置链 ID、合约地址和起止区块，在 `handlers.go` 注册事件回调。默认 ERC-20 示例从区块 0 开始，使用已有合约时可将 `startBlock` 设为部署高度。[配置](SOURCE_CONFIGURATION.md) · [示例入口](../examples/erc20/main.go)
- **编写处理函数。** 示例在 `Token:Transfer` 中解码参数，通过事件上下文的 `c.DB` 更新两行。将写入放在回调事务中，以便索引器一起提交业务数据和 checkpoint，并在重组时撤销。[存储操作](DATABASE_ACTIONS.md)
- **生成模型。** 使用 `codegen --schema … --typed` 生成类型化模型。对自己的应用，将 `--out` 指向目标 Go 包目录，并用 `--package` 指定包名。`codegen --abi` 可生成事件和函数类型，`--app-config` 可生成回调名称与链类型。[类型化配置](TYPED_SOURCE_CONFIGURATION.md)
- **提供查询。** 示例用 `query.New` 创建 SQL 服务，通过 `runtime.LaunchApplication` 启动索引和 HTTP 监听，在查询模式下传入 `nil`。需要 GraphQL 时可用 `graphql.New` 创建处理器，通过 `http.ServeMux` 挂到 `/graphql` 并把 mux 赋给 `query.Server.API`。示例默认提供上表中的接口。[示例入口](../examples/erc20/main.go) · [GraphQL 实现](../graphql)

脚手架的 `runtime.Handler` 通过 `c.Client.Call` 发 JSON-RPC 请求。使用生成的回调注册表时，客户端类型是 `*indexing.Client`，可调用 `GetBalance`、`ReadContract` 等方法，也可用 `Request` 传入 RPC 方法和参数。使用原始 RPC 读取历史状态时，请显式传入事件的区块号。使用 `Multicall` 批量读合约时，默认采用链配置登记的 Multicall3 部署及起始高度。自定义链可通过 `MulticallOptions.MulticallAddress` 指定已部署的合约地址。[回调客户端方法](RUNTIME_SUPPORT.md#callback-rpc-methods)

批量模拟可使用 `Account` 指定外层调用的发送地址，使用 `StateOverride` 临时改变账户余额、nonce、代码或存储。下面的 `calls` 是要读取的 `[]indexing.ContractCall`，`slot` 和 `value` 是 32 字节十六进制字符串。

```go
results, err := args.Context.Client.Multicall(ctx, calls, indexing.MulticallOptions{
    Account: sender,
    StateOverride: indexing.StateOverride{
        target: {StateDiff: map[string]string{slot: value}},
    },
})
```

`StateDiff` 只覆盖指定存储槽，`State` 替换整个账户存储。覆盖只在本次批量模拟中生效。[双后端与缓存测试](../parity/runs/native-multicall-options/RESULT.md)

在生成的回调中，`args.Context.Client` 可直接查询交易和回执。按交易哈希查找时会查询节点当前的收录状态。按高度查找时会读取该高度的规范区块，重组后相同高度可能返回另一笔交易。确认数从收录区块到当前链头计算，待打包交易返回零。下例中的 `hash` 是交易哈希。

```go
client := args.Context.Client
receipt, err := client.GetTransactionReceipt(ctx, hash)
if err != nil {
    return err
}
confirmations, err := client.GetTransactionConfirmations(ctx, indexing.ConfirmationOptions{Receipt: receipt})
if err != nil {
    return err
}
log.Printf("transaction %s, block %v, confirmations %s", hash, receipt["blockNumber"], confirmations)
```

`GetTransaction` 和 `GetTransactionReceipt` 保留 JSON-RPC 字段表示，区块号和 gas 等数量是十六进制字符串。`GetTransactionCount` 读取账户 nonce，`GetBlockTransactionCount` 读取区块交易笔数，两者返回 `uint64`，默认读取当前链头。要在事件所在区块读取账户 nonce，可显式传入 `indexing.TransactionBlock{BlockNumber: n}`，其中 `n` 为 `*big.Int`。用 `TransactionLookup{Block: ..., Index: ...}` 可以按区块和交易序号定位交易。缺失的交易或回执默认会重试，可通过 `RetryEmptyResponse` 关闭重试。[回调交易 API 与重组实测](../parity/runs/native-transaction-actions/RESULT.md)

在 Go 回调里，`Call` 读取 EVM 返回的十六进制数据，没有返回数据时得到 `nil`。`EstimateGas` 返回 `*big.Int`。这两个方法接受与 JSON-RPC 相同的交易字段，数量使用十六进制字符串。默认在事件区块执行，可用 `CallOptions.BlockOptions` 指定其他高度。节点需要能够读取对应区块的状态。

```go
client := args.Context.Client
call := indexing.ContractCall{
    ABI: tokenABI, Address: tokenAddress, FunctionName: "transfer",
    Args: []any{recipient, amount},
}
sim, err := client.SimulateContract(ctx, call, indexing.SimulateContractOptions{
    Transaction: indexing.Object{"from": sender},
})
if err != nil {
    return err
}
gas, err := client.EstimateGas(ctx, sim.Request)
if err != nil {
    return err
}
log.Printf("transfer returned %v and would use about %s gas", sim.Result, gas)
```

`sim.Result` 是按 ABI 解码的结果，`sim.Request` 包含已经编码的交易。模拟过程中临时执行的转账和存储写入会随调用结束而丢弃。模拟时可以指定 `StateOverride`、RPC 格式的 `BlockOverrides` 或附加到 ABI 调用数据的 `DataSuffix`。复用交易做估算时，如果需要相同的区块和账户状态，请再次传入对应的 `CallOptions`。EIP-7702 授权列表使用 RPC 字段格式。只提供授权而省略目标地址时，客户端从首条签名推导收权账户，并按授权列表调整 gas 估算。

如需调用尚未部署的合约，可提供 `CallOptions{Deployless: &indexing.DeploylessCall{Code: creationCode}}`。也可指定 `Factory`、`FactoryData` 并在交易中给出预期目标地址。两种方式都由节点临时创建合约并执行调用。[模拟、gas 和重组验证](../parity/runs/native-contract-simulation/RESULT.md)

对于已经按 ENS 规则规范化的名称，可以用 `args.Context.Client.GetEnsResolver(ctx, "alice.eth")` 查询负责这个名称的解析器合约地址。默认读取事件所在区块，可通过 `indexing.ENSResolverOptions` 显式传入其他高度或 Universal Resolver 地址。成功返回零地址表示该次查询没有找到解析器。[ENS 历史查询示例与测试](../parity/runs/native-ens-resolver/RESULT.md)

在 Go 回调中，使用 `GetEnsAddress` 读取钱包地址，使用 `GetEnsText` 读取指定文本记录。两者默认读当前事件的区块；记录缺失时返回 `nil`。如果链上解析器报告缺失也需要中断索引，可以传入 `indexing.ENSNameOptions{Strict: true}`。

```go
wallet, err := client.GetEnsAddress(ctx, "alice.eth")
if err != nil {
    return err
}
url, err := client.GetEnsText(ctx, "alice.eth", "url")
if err != nil {
    return err
}
if wallet != nil && url != nil {
    log.Printf("wallet %s has website %s", *wallet, *url)
}
```

默认返回带校验和的以太坊地址。显式传入 `CoinType: big.NewInt(0)` 等 ENSIP-9 币种编号时，返回该币种的原始地址字节，以十六进制字符串表示。可用 `BlockOptions.BlockNumber` 指定高度，`GatewayURLs` 会传给 Universal Resolver。遇到 EIP-3668 时，客户端还会从合约指定的网关取数并交回合约验证。[双后端与上游验证](../parity/runs/native-ens-records/RESULT.md)

用 `avatar, err := client.GetEnsAvatar(ctx, "alice.eth")` 查询头像。成功时 `*avatar` 是图片 URL 或链上数据 URI，缺少记录或图片不可用时返回 `nil`。客户端在指定的 ENS 区块读取头像记录，与固定上游一致，NFT 合约的 `tokenURI` 或 `uri` 在同一链按 `latest` 读取。链外图片及元数据由查询时的网关提供。

`indexing.ENSAvatarOptions` 可设置 `IPFSGateway` 和 `ArweaveGateway`。默认 HTTP 客户端连接公网，超时 15 秒，远程 NFT 元数据上限为 4 MiB。使用自建内网网关时，可通过 `HTTPClient` 传入限制到该网关的传输配置。图片 URL 需通过 HTTP HEAD 检查。[头像示例与测试](../parity/runs/native-ens-avatar/RESULT.md)

在生成的 Go 回调中，`GetFeeHistory` 默认以事件所在区块作为费用区间的末端。`GetProof` 在同一区块读取账户及指定存储槽的 EIP-1186 证明。费用、余额和存储值使用 `*big.Int`，证明节点保留 RPC 返回的十六进制编码。

```go
history, err := client.GetFeeHistory(ctx, 4, []float64{25, 75})
if err != nil {
    return err
}
proof, err := client.GetProof(ctx, address, nil)
if err != nil {
    return err
}
log.Printf("oldest block %s, account nonce %d, balance %s", history.OldestBlock, proof.Nonce, proof.Balance)
```

传入 `[]string{slot}` 可同时读取存储证明，其中 `slot` 是 32 字节的十六进制存储键。两种方法均可通过 `indexing.BlockOptions{BlockNumber: n}` 指定其他高度。非创世区块在重组后会重新向节点读取。如显式设置 `Cache: "immutable"`，客户端会读取链头并允许复用已缓存的响应。[历史区块与重组验证](../parity/runs/native-state-reads/RESULT.md)

在仓库根目录查看为 `account` 表生成的 Go 模型。

```sh
model_dir=$(mktemp -d)
./bin/ponder codegen --schema examples/erc20/schema.json --typed --out "$model_dir/model.go"
head "$model_dir/model.go"
```

生成的模型用 `[]byte` 表示二进制，`json.RawMessage` 表示 JSON，`[2]float64` 和 `[3]float64` 表示点和线。SQL 数组使用 `[]orm.Nullable[T]`，可通过 `orm.Some(value)` 和 `orm.Null[T]()` 分别写入值和空元素。生成的 ABI 回调保留 tuple 的原始组件名，两个组件转换成相同 Go 名字时会得到不同的字段名。

### 选择 Go 项目模板

`ponder init --template <名称> <新目录>` 会生成 Go 处理函数、表定义及所选示例用到的 ABI。省略 `--template` 或选择 `go`、`erc20` 时生成本地 ERC-20 余额示例。下列模板的 `network.json` 预填了 Ponder 0.18.2 对应示例的链、监听地址和起始区块。

| 模板 | 参考网络与区块 | 可查询的数据 |
| --- | --- | --- |
| `empty` | Ethereum 主网，占位起始区块 1,234,567 | 提供 `example(id, name)` 空表和空 ABI，供项目自行定义事件及 Go 回调。 |
| `blocks` | Ethereum 主网，从 19,750,000 开始，每 5 个区块一次 | 读取 Chainlink 的 `latestAnswer()`，以区块时间戳为主键将报价记录到 `chainlink_price`。 |
| `multichain` | Ethereum、Base、Optimism、Polygon，各自首次启动时的链头（含） | 累计每条链上每个地址收到的 WETH9 `Deposit` 金额，主键为链 ID 和地址。 |
| `friendtech` | Base，从 2,430,440 开始 | 索引 Friendtech Shares V1 的买卖事件、持仓和双方的累计统计。 |
| `uniswap-v3-flash` | Ethereum 主网，从 12,369,621 开始 | 从 Uniswap V3 工厂发现池子，按代币汇总闪电贷事件。 |
| `filter` | Ethereum 主网，从 14,438,081 开始 | 只请求 PrimitiveManager 的 `Swap` 事件，在 `"swapEvent"` 中保存事件 ID、付款方和接收方。 |
| `reference-erc20` | Ethereum 主网，13,142,655 至 13,150,000（含） | 按地址维护余额，保存全部转账和授权事件。GraphQL 可从账户查询收付款记录，也可从转账查到双方账户。 |
| `api-functions` | Ethereum 主网，13,142,655 至 13,150,000（含） | 索引 ERC-20 转账和授权，提供计数、转账排名和 GraphQL 接口。 |
| `read-contract` | Ethereum 主网，从 15,963,553 开始 | 监听 FileStore 的文件创建和删除事件。`file` 保存文件内容、大小、创建时间及可选的元数据。 |
| `call-traces` | Ethereum 主网，从 19,800,000 开始 | 跟踪 Multicall3 的 `aggregate3()` 调用。`multicall` 按实际调用者保存累计 gas、输入计数和子调用成功或失败次数。 |
| `erc721` | Arbitrum One，3,163,146 至 3,200,000 | `token` 保存每个 NFT 的当前所有人，`transfer_event` 保留转手记录。 |
| `erc1155` | Ethereum 主网，从 12,129,118 开始 | `token_balance` 按持有人和代币 ID 记录余额。批量转账的每一项都有独立的 `transfer_event`。 |
| `erc4626` | Ethereum 主网，15,774,471 至 18,712,028 | `account` 和 `allowance` 保存份额余额与授权金额，另有转账、授权、存入和取出事件表。 |
| `factory` | Sepolia，从 4,121,269 开始 | 从 Llama 工厂创建事件中分别发现 Core 和 Policy 地址。运行日志与 `llama_event` 记录对应子合约的 `ActionCreated` 和 `Initialized` 事件。 |
| `accounts` | Ethereum 主网，首次启动时的链头（含） | 按收款地址汇总 BeaverBuilder 发出交易的 wei 总额和最近一次交易的 calldata。转入 BeaverBuilder 的原生币转账会写入应用日志。 |
| `proxy` | Ethereum 主网，从 17,942,156 开始 | 索引 Astaria Router 代理地址上的 `Liquidation` 和 `OwnershipTransferred`，分别记录清算人和新所有人。 |

用 `ponder init --template empty my-indexer` 新建自己的索引器。将 `network.json` 中的零地址和起始高度改为目标合约及部署高度，把事件 ABI 写入 `abi.json`，再在 `handlers.go` 的 `handlers` 中以 `ExampleContract:事件名` 注册回调。`schema.json` 定义回调写入的业务表。

用 `ponder init --template blocks my-prices` 生成区块采样项目。节点须能在来源区间按区块高度执行历史 `eth_call`。回调从起始高度开始每隔 5 块调用一次 `latestAnswer()`，将带符号的结果除以 10⁸。启动后可执行 `SELECT timestamp, price FROM chainlink_price ORDER BY timestamp` 查看报价。使用自己的预言机时，修改 `network.json` 中的 `address`，或设置 `PONDER_LOCAL_CONTRACT`。[本地双后端验证](../parity/runs/native-block-templates/RESULT.md)

上表中除 `api-functions` 外，各模板在 `/` 和 `/graphql` 提供 GraphQL，在 `/sql` 提供 SQL。`api-functions` 在 `/graphql` 提供 GraphQL，并自定义 HTTP 查询。本地余额入门模板（`go`、`erc20`）默认提供 SQL。[GraphQL 路由实现](../cmd/ponder/scaffold/graphql.go.tmpl)

用 `ponder init --template reference-erc20 my-token` 创建主网 ERC-20 项目。按下文设置 Go 模块依赖，将 `PONDER_RPC_URL_1` 指向可读取该区间历史日志的 Ethereum 节点，在项目目录运行 `ponder start`。首次见到付款地址时，回调将其余额记为零；首次见到收款地址时，记入本次收款金额。后续转账按收付方向更新。结果反映该区间内的活动。每次授权都会新增一条 `approval_event`，而 `allowance` 保留每对所有者与被授权地址的最新金额。

```sh
curl -fsS http://127.0.0.1:42069/graphql -H 'Content-Type: application/graphql' \
  --data '{ accounts(limit: 5) { items { address balance transferFromEvents { totalCount } transferToEvents { totalCount } } } }'
```

也可以查询 `{ transferEvents(limit: 5) { items { amount fromAccount { address } toAccount { address } } } }`，或用 SQL 执行 `SELECT owner, spender, amount FROM allowance`。[ERC-20 双后端验证](../parity/runs/native-reference-erc20/RESULT.md)

用 `ponder init --template friendtech my-shares` 新建 Friendtech 索引器，设置 `PONDER_RPC_URL_8453`。有效交易写入 `trade_event`，并更新按 subject 和 trader 组成的主键记录的 `share.amount`。份额为零的事件会被跳过。买入时 `trader_amount` 为 ETH 金额加协议费和 subject 费用，卖出时减去这两项费用。上游示例在 subject 或 trader 首次出现时创建零值汇总行，从该地址的后续交易起更新统计。查询逐笔交易可用 `SELECT trade_type, share_amount, trader_amount FROM trade_event ORDER BY id`。

用 `ponder init --template uniswap-v3-flash my-flash` 新建闪电贷索引器，设置 `PONDER_RPC_URL_1`。`network.json` 的地址指向工厂，Go 回调监听工厂通过 `PoolCreated` 公布的池子。每个池子的 `token0()` 和 `token1()` 用 `latest` 读取并按不可变结果缓存。`token_borrowed.amount` 累加借款额。按上游示例，`token_paid.amount` 首次写入该代币的实付额，之后每次累加该代币的借款额。各代币保留合约原始单位。两个模板均提供 SQL，以及位于 `/` 和 `/graphql` 的 GraphQL。[本地合约与双后端验证](../parity/runs/native-protocol-templates/RESULT.md)

用 `ponder init --template multichain my-weth` 创建多链索引器。将 `PONDER_RPC_URL_1`、`PONDER_RPC_URL_8453`、`PONDER_RPC_URL_10`、`PONDER_RPC_URL_137` 分别设为 Ethereum、Base、Optimism、Polygon 的 RPC 地址。每条链都可以另设 `PONDER_WS_URL_<链 ID>` 接收新区块通知。四条链使用各自的 RPC 和 `network.json` 中各自的合约地址。若只需其中几条链，可在新部署启动前删去其他网络条目。

按下方生成项目的依赖设置步骤准备好项目后，在项目目录运行 `ponder start`。首次启动时分别记录各链的起始高度，之后重启会从同一部署的进度补块。`handlers.go` 把 `Deposit(dst, wad)` 的金额加到 `account`，即从起始区块起的累计存款；转出、取款不参与这一指标。Isolated 排序使每条链独立推进，并在重组时只回滚对应链的写入。可用 SQL 或 GraphQL 按链查询同一地址。

```sql
SELECT chain_id, address, balance FROM account ORDER BY chain_id, address;
```

```sh
curl -fsS http://127.0.0.1:42069/graphql -H 'Content-Type: application/graphql' \
  --data '{ accounts(where: {chainId: 8453}) { items { address balance } } }'
```

状态接口 `/status` 按网络名返回进度。PostgreSQL 支持在相同部署上另开 `ponder serve` 提供查询，该进程只需数据库连接与项目配置。[四链存款与重组验证](../parity/runs/native-multichain-template/RESULT.md)

用 `ponder init --template filter my-swaps` 创建事件过滤项目。`indexer.go` 在合约配置中选定 `Swap`，生成的日志请求携带对应的主题。用 `SELECT id, payer, recipient FROM "swapEvent"` 查询结果。HTTP 服务也在 `/` 和 `/graphql` 提供 GraphQL，可以查询 `{ swapEvents { items { id payer recipient } } }`。

用 `ponder init --template api-functions my-api` 创建带自定义 HTTP 路由的项目。路由定义在 `api.go`，通过只读事务查询当前部署。项目公开三个自定义 GET 接口和 `/graphql`，并保留服务状态接口。此模板通过 `server.DisableSQL = true` 关闭内置 SQL 和 SQL 订阅接口。新地址首次出现时余额从零开始，同一地址再次参与转账时才按收付方向增减。该示例只统计配置区间内的活动。启动项目后，将下面的地址和端口改为应用日志中的实际值。

```sh
base=http://127.0.0.1:42069
curl -fsS "$base/count"
curl -fsS "$base/count/0x0000000000000000000000000000000000000000"
curl -sS "$base/whale-transfers"
curl -fsS "$base/graphql" -H 'Content-Type: application/graphql' --data '{ transferEvents { totalCount } }'
```

两个计数接口分别返回全部转账数和指定地址参与的转账数。自转账计一次。`/whale-transfers` 按发送方当前索引余额降序取最多十笔转账，每条含 `sender`、`senderBalance` 和 `amount`，金额按 18 位小数换算为字符串。空结果沿用上游的 HTTP 500 和 `Not found`。[本地验证](../parity/runs/native-filter-api-templates/RESULT.md)

用 `ponder init --template read-contract my-files` 索引 FileStore。创建事件触发后，Go 回调以交易接收方和文件名为参数，在事件区块调用 FileStoreFrontend 的 `readFile(address,string)`。节点需要能执行该区间的历史 `eth_call`。文件删除后，对应的业务行会一并删除。换用自己的部署时，将 `network.json` 的 `address` 改为事件合约地址，并更新 `handlers.go` 的 `frontendAddress`。查询示例为 `SELECT name, size, contents FROM file ORDER BY name`。

用 `ponder init --template call-traces my-multicalls` 跟踪 Multicall3。节点需为历史区块提供 `callTracer`。运行器先调用 `debug_traceBlockByHash`。若节点返回“方法不存在”（`-32601`），则逐笔调用 `debug_traceTransaction`。通过中间合约调用时，结果归在该中间合约地址下。可用 `SELECT "from", gas_used, bytes, successful_calls, failed_calls FROM multicall` 查询。`bytes` 沿用上游计算方式，每个子调用的输入按 4 字节向上取整为一个计数单位，再累加。[两个模板的验证记录](../parity/runs/native-contract-templates/RESULT.md)

下面的命令使用可读取上述历史区间的 Arbitrum RPC 和 PostgreSQL 启动 ERC-721 项目。

```sh
ponder init --template erc721 my-nfts
cd my-nfts
go mod tidy
export PONDER_RPC_URL_42161="$ARBITRUM_RPC_URL"
export DATABASE_URL="$INDEXER_DATABASE_URL"
ponder start --schema ponder_go_nfts
```

`PONDER_RPC_URL_<链ID>` 指向节点。单链模板还可用 `PONDER_LOCAL_RPC_URL` 和 `PONDER_LOCAL_CONTRACT` 分别覆盖节点和监听地址。切换到自建链时，同时将 `network.json` 中的 `name`、`id`、`startBlock` 和可选的 `endBlock` 改为该链及部署区间。工厂模板的 `address` 填工厂地址，账户模板填被观察的账户，代理模板填代理地址。Go 回调在 `handlers.go` 中，启动和查询服务在 `main.go` 中。使用 PGlite 时执行 `npm install` 安装驱动，再按本地 PGlite 一节启动。[链上事件验证](../parity/runs/native-project-templates/RESULT.md)

账户项目使用支持 `callTracer` 的节点来识别转入的原生币。首次用部署命名空间启动时，`"startBlock": "latest"` 将节点当前高度保存到数据库；同一部署重启时会补齐停机期间的区块。需要从指定高度回填时，在新部署的 `network.json` 填入该高度的整数。可以通过以下 SQL 核对累计金额和最后一次调用数据。

```sql
SELECT "to", value, data FROM transaction_events ORDER BY value DESC;
```

代理模板使用代理和实现合约的事件声明解码代理地址上的日志。查询 `liquidation_event.liquidator` 或 `ownership_transfer_event.new_owner` 可取得事件参数。实现合约被直接调用时从自身地址发出的日志会被地址过滤器排除。[账户和代理验证](../parity/runs/native-account-proxy-templates/RESULT.md)

### 同一条链上记录匹配多个回调

假设合约配置名为 `C`，ABI 同时声明下面两种 `Marked` 事件。它们的第一个 topic 相同，但一个把 `left` 存在 topic 中，另一个把 `right` 存在 topic 中。使用完整事件名注册 Go 处理函数，索引器会用各自的 ABI 声明解码。

```go
handlers := map[string]runtime.Handler{
    "C:Marked(uint256 indexed left, uint256 right)": handleLeftIndexed,
    "C:Marked(uint256 left, uint256 indexed right)": handleRightIndexed,
}
```

例如，日志的索引值为 7、数据值为 11 时，第一个回调会收到 `left=7, right=11`，第二个会收到 `left=11, right=7`。其中一个回调失败后重启，已经提交的回调会被跳过。若两个回调向同一张表各写一行，可用 `c.Event.Name` 和 `c.Event.ID` 作为联合主键，因为同一条链上记录的事件 ID 相同。函数选择器碰撞时，每个已注册的合约 CALL 回调也按自己的 ABI 解码；需在合约配置中启用 `IncludeCallTraces`。

两条链可以用同一组合约名和 ABI 注册这些回调。在默认多链或 Omnichain 模式下，如果链 A 切换到分叉节点，链 B 即使区块哈希不变，依赖 A 的回调也会重放。例子中 B 读取 A 的第二个 `Marked` 回调，分叉前读到 `11/7`，恢复后读到 `13/7`。同一检查点上的两个 CALL 回调也可分别恢复。[两条链的回放与重启](../parity/runs/native-cross-chain-abi-replay/RESULT.md)

如果此前运行的部署包含这种共享 topic 的事件声明，请使用新命名空间从合约起始块重新索引，以补齐旧索引遗漏的回调。[测试与重放示例](../parity/runs/native-callback-overlap/RESULT.md)

单库 Go 索引器也会分别记录同一笔带原生币的 CALL 命中的两个回调。例如，交易既调用了工厂子合约的 `Child.run()`，又触发账户来源的 `Wallet:transfer:to`，两个回调会共享同一个链上检查点。如果 CALL 的业务写入已经提交，而数据库在转账写入提交前中断，重新打开同一个部署后，索引器会保留 CALL 的写入并重试转账。默认多链、Isolated 和 Omnichain 均已在两种数据库上验证。[逐个回调的恢复结果](../parity/runs/native-mixed-callback-restart/RESULT.md)

### 合约的 EIP-3668 链下读取

`Call`、`ReadContract`、`SimulateContract` 和 ENS 查询遇到 `OffchainLookup` 时自动检查返回的 sender 是否为目标合约。客户端按合约提供的 URL 顺序尝试网关，然后使用回调选择器将响应和原始附加数据交给合约验证。初次调用使用所选区块，验证回调与固定上游一致，使用同一条链的 `latest`。Universal Resolver 的本地批量请求可以嵌套，同批中某条查询失败时，其余结果仍会交给合约。

默认网关使用公网 HTTP 客户端。接入自建网关时，可通过 `CCIPReadOptions.HTTPClient` 配置受控传输。若处理函数需要记录节点返回的原始回滚，按次关闭自动解析即可。

```go
result, err := client.ReadContract(ctx, call, indexing.ReadContractOptions{
    CCIPRead: indexing.CCIPReadOptions{Disabled: true},
})
```

原始 `client.Request(ctx, "eth_call", params)` 直接返回节点结果。自动查询单次最多执行 8 层合约回调、8 层批量查询、64 次 HTTP 尝试和 64 个批量成员，网关响应正文累计上限为 4 MiB。调用方取消上下文会中断请求。[链下读取实测](../parity/runs/native-ccip-read/RESULT.md)

## 在双库 Go 索引器中挂载 GraphQL

在索引进程中，先用 `runner.QueryServer(ctx)` 取得业务库的查询服务。独立 PostgreSQL 进程用 `query.OpenManaged` 取得同一类型的服务。两者都可以在启动 HTTP 监听前把 GraphQL 挂到 Go 路由上。以下代码中的 `routes` 是打开的 `*query.Server`。

```go
graph, err := graphql.NewReader(routes.QueryReader(), graphql.Options{})
if err != nil {
    return err
}
mux := http.NewServeMux()
mux.Handle("/graphql", graph)
routes.API = mux
```

已有 `http.ServeMux` 的项目可直接在原路由上调用 `Handle`。处理器默认查询业务命名空间，独立服务使用其 PostgreSQL 账号的读取权限。HTTP 服务停止后再关闭查询服务和数据库。单库项目也可用 `graphql.New(db, opts)` 从 `*store.Store` 创建处理器。[完整 Go 示例](../examples/managed-multichain/main.go)

运行 `managed-multichain` 示例后，以下请求返回被索引的区块和已提交的链进度。若更改了监听端口，请替换 URL 中的端口。

```sh
curl -sS http://127.0.0.1:42069/graphql \
  -H 'Content-Type: application/json' \
  -d '{"query":"{ indexed_blocks(limit: 5) { items { id chain } } _meta { status } }"}'
```

## 列类型与 GraphQL 表示

### 声明字符长度、数值精度和时区

在 `schema.json` 的列定义中使用 `length`、`precision`、`scale` 和 `withTimezone`。例如，下面是一张报价表的四列。

```json
[
  {"name": "id", "type": "integer", "primary": true},
  {"name": "amount", "type": "numeric", "precision": 12, "scale": 4},
  {"name": "symbol", "type": "varchar", "length": 32},
  {"name": "seen", "type": "timestamp", "precision": 3, "withTimezone": true}
]
```

用 Go 构造同一列时可写 `schema.Column{Name: "amount", Type: "numeric", Precision: &precision, Scale: &scale}`，其中 `precision, scale := 12, 4`。在回调里用字符串写入精确十进制数。上述定义将 `"12.34567"` 存为 `12.3457`；超出精度范围的数或超过长度的字符串会使数据库写入失败。GraphQL 的比较值保留传入精度，例如 `amount_gt: "12.34569"` 能匹配这一行。

`length` 适用于 `char` 和 `varchar`。`numeric` 的 `precision` 为 1 至 1000，省略 `scale` 时小数位数为零。负数或大于精度的 `scale` 需要 PostgreSQL 15 或更新的引擎。`timestamp`、`time` 和 `interval` 的 `precision` 为 0 至 6；`timestamp` 和 `time` 还可以设置 `withTimezone`。在数组列上，这些选项作用于元素。改变已部署列的选项后，需要在新的业务命名空间重建索引。[两种数据库的写入、查询和回滚验证](../parity/runs/native-column-options/RESULT.md)

对于 `interval`，可以用 `fields` 限定保存到哪一位。例如，`{"name":"elapsed","type":"interval","fields":"day to second","precision":3}` 会将 `2 days 04:05:06.1236` 存为 `2 days 04:05:06.124`。`fields: "day"` 则将 `2 days 04:05:06` 存为 `2 days`。同样的选项适用于一维 `interval[]` 的元素。指定小数秒精度时，范围须以 `second` 结束，或省略 `fields`。[字段范围和查询验证](../parity/runs/native-interval-fields/RESULT.md)

### 为一维数组设置默认值

在 Go 表定义中声明 `schema.Column{Name: "samples", Type: "integer[]", Default: []int{1, 2}}`，或在 `schema.json` 中写入下面的列。

```json
{"name":"samples","type":"integer[]","default":[1,2]}
```

回调用 `w.Indexing().InsertOne(ctx, "sample", store.Row{"id": 1}, store.Conflict{})` 插入时，`samples` 会保存为 `[1,2]`。直接执行 `INSERT INTO sample (id) VALUES (1)` 也会使用这个默认值。对可空列，显式传入 `nil` 会写入 SQL `NULL`。如果希望省略时写入空数组，把默认值设为 `[]int{}`，或在 JSON 中写 `"default":[]`。

文本数组中的 `"NULL"` 会保留为字符串，JSON 的 `null` 表示空元素。用 Go 定义 `bigint[]`、`timestamp[]`、`bytes[]` 时，可分别传 `[]*big.Int`、`[]*time.Time` 和 `[][]byte`。在 JSON 列定义中，时间用 RFC 3339，字节用 base64。[两种数据库的回滚与重开验证](../parity/runs/native-array-defaults/RESULT.md)

### 读写多维数组

每一对 `[]` 表示一个维度。例如，下面的 Go 列定义会创建一个二维整数数组。直接执行 SQL 或在 Go 回调中省略该列时，数据库和回调都会使用相同的默认值。

```go
schema.Column{Name: "samples", Type: "integer[][]", Default: [][]int{{1, 2}, {3, 4}}}
```

在回调中可以直接传入嵌套切片。下面给 `reading` 表的第 1 行写入两行两列的数据。

```go
_, err := w.Indexing().InsertOne(ctx, "reading", store.Row{
    "id":      1,
    "samples": [][]int{{5, 6}, {7, 8}},
}, store.Conflict{})
```

Go 支持 PostgreSQL 的一至六维数组。每一层的子数组须等长，可以写空的顶层数组，也可以在标量位置写入 SQL `NULL`。例如，`[][]any{{1,nil},{3,4}}` 保留两行两列。子数组本身须有元素。金额等需要精确表示的整数、时间、字节及枚举，在数组中沿用各自的列类型。GraphQL 查询会返回嵌套列表，`samples_has: 7` 会匹配包含 7 的记录。GraphQL 模型将列表元素声明为非空。需要从 GraphQL 返回整列时，每个元素都应有值。[数组及主键的存储验证](../parity/runs/native-multidimensional-arrays/RESULT.md)

### 只对部分行建立索引

在表的 `indexes` 列表中声明列名，可按需指定索引名称和 PostgreSQL 条件表达式。下面的索引只要求 `id > 10` 的行具有互不相同的 `label`。

```json
{"name":"reading_positive","columns":["label"],"unique":true,"where":"id > 10"}
```

用 Go 构建同一索引可写 `schema.Index{Name: "reading_positive", Columns: []string{"label"}, Unique: true, Where: "id > 10"}`。省略 `unique` 可建普通的条件索引，省略 `where` 会索引全表。表达式使用数据库列名。部署后改变条件，需要用新业务命名空间重新索引。[两种数据库的写入、回滚与重开](../parity/runs/native-partial-indexes/RESULT.md)

### 声明索引方法、排序和表达式

在表的 `Indexes` 中使用 `Columns` 声明普通列索引。需要指定排序或使用 SQL 表达式时，改用按顺序排列的 `Keys`。下面为 `reading` 表声明三个索引。

```go
indexes := []schema.Index{
	{Name: "reading_hash", Method: "hash", Columns: []string{"label"}},
	{
		Keys: []schema.IndexKey{
			{Column: "amount", Order: "desc", Nulls: "last"},
			{Column: "label", Order: "asc", Nulls: "first"},
		},
		With: schema.IndexStorage{"fillfactor": "75", "deduplicate_items": "off"},
	},
	{
		Name: "reading_lower", Unique: true, Where: "id > 10",
		Keys: []schema.IndexKey{{Expression: "lower(label)"}},
	},
}
```

第一个索引使用哈希方法支持 `label` 的等值查找。第二个是复合 B-tree 索引，先按 `amount` 降序排列，空值在末尾，再按 `label` 升序排列，空值在开头。第三个允许第 1 行保存 `ALPHA`、第 11 行保存 `alpha`。此时第 12 行再写入 `ALPHA` 会违反唯一约束。撤销第 11 行后，第 12 行可以写入。

在 `schema.json` 中，同一表达式索引可写成下面的声明。

```json
{"name":"reading_lower","keys":[{"expression":"lower(label)"}],"unique":true,"where":"id > 10"}
```

省略 `method` 时使用 `btree`。每个键可选 `order`（`asc` 或 `desc`）和 `nulls`（`first` 或 `last`）。未指定时按数据库默认顺序排列。Go 的 `With` 接受字符串值，JSON 的 `with` 也接受数字和布尔值。可用的方法、列类型和存储参数组合由数据库引擎决定。[原版与两个 Go 后端的对照](../parity/runs/native-index-options/RESULT.md)

### 自动命名数据库索引

省略 `Name` 时，名称由数据库表名、按声明顺序排列的数据库列名和后缀 `_index` 组成。例如，在 `reading` 表上用 Go 声明下列唯一索引，会得到 `reading_observed_at_height_market_code_index`。

```go
schema.Index{Columns: []string{"observed_at_height", "market_code"}, Unique: true}
```

等价的 JSON 声明是 `{"columns":["observed_at_height","market_code"],"unique":true}`。如果回调使用属性名 `marketCode`，声明中仍使用数据库列名 `market_code`。PostgreSQL 和 PGlite 在目录中最多保留名称的前 63 个字节。如果两个索引在截断后同名，Go 会在建表前报告冲突。此时给其中一个索引设置较短的 `Name` 即可。[建表、唯一约束和重开验证](../parity/runs/native-index-names/RESULT.md)

### 在 Go 模型中使用数据库枚举

例如，在 `schema.json` 中声明 `trade_type`，让交易表的 `kind` 列使用它。

```json
{
  "enums": [{"name": "trade_type", "values": ["BUY", "SELL"]}],
  "tables": [{"name": "trade", "columns": [
    {"name": "id", "type": "text", "primary": true},
    {"name": "kind", "type": "trade_type", "notNull": true}
  ]}]
}
```

运行 `ponder codegen --typed --schema schema.json --package models --out models/models.go` 前，先创建 `models` 目录。在 Go 回调里，已知的标签可直接使用生成的函数。

```go
input := models.NewTradeInsert("tx-1", models.TradeTypeBuy())
_, err := models.Trade.Bind(c.DB.Indexing()).Insert(ctx, input)
return err
```

从配置或外部请求读取标签时，调用 `models.ParseTradeType(label)` 并检查错误。解析区分大小写，`String()` 和 JSON 保留数据库中的原始标签。`TradeType` 的零值是声明的第一个标签，这里为 `BUY`。可空列使用 `orm.Nullable[models.TradeType]`，数组元素各自保留 SQL NULL。普通结构体生成和 `--typed --callback-db` 也提供同一组枚举取值。[可编译示例与数据库读写测试](../orm/enum_models_test.go)

### 在 Go 回调中连接两张表

以 `erc721` 模板为例，`token.owner` 和 `account.address` 都保存地址。进入项目目录，运行下面两条命令生成带列名和 Go 类型的模型。[ERC-721 表定义](../cmd/ponder/scaffold/erc721/schema.json)

```sh
mkdir -p models
ponder codegen --typed --schema schema.json --package models --out models/models.go
```

在回调所在文件中导入项目的 `models` 包，以及 `github.com/ysh0566/ponder-go/orm` 和 `github.com/ysh0566/ponder-go/runtime`。下面的函数返回每个有匹配账户的代币及其持有者。查询可以读到当前回调刚写入的两张表。

```go
func tokenOwners(ctx context.Context, c *runtime.Context) ([]orm.Joined[models.TokenRow, models.AccountRow], error) {
    owner := orm.Equal(models.TokenColumns.Owner, models.AccountColumns.Address)
    return orm.InnerJoin(ctx, c.DB.Indexing(), owner)
}
```

使用 `orm.LeftJoin` 可以保留尚无匹配账户的代币，此时返回类型为 `[]orm.Joined[models.TokenRow, *models.AccountRow]`，可检查 `pair.Right == nil`。复合键可传入多个 `orm.Equal(...)`，每个条件都必须满足。在 Isolated 模式下，两侧的数据都限定到本次事件的链。

在 `indexing.Handler` 中传入 `args.Context.DB`。使用 `--typed --callback-db` 的回调也可以传入已绑定的左表，如 `db.Token`。列使用相同的 Go 值类型，数据库还需支持两种存储类型之间的等值比较。这两个直接执行的函数返回匹配结果。需要对结果筛选、排序或分页时，使用下面的查询构造器。[双后端与类型检查用例](../orm/join_test.go)

### 按发送方余额分页查询转账

`api-functions` 模板包含账户余额和转账事件。在该项目中运行上一节的 `ponder codegen --typed` 命令。下面的 Go 回调查询从 `since` 开始发生的转账，按发送方余额降序排列。余额相同时，用转账 ID 保持分页顺序稳定。

```go
func rankedTransfers(ctx context.Context, c *runtime.Context, since int64, offset int) ([]orm.Joined[models.TransferEventRow, models.AccountRow], error) {
    transfers, accounts := models.TransferEventColumns, models.AccountColumns
    sender := orm.Equal(transfers.From, accounts.Address)
    q := orm.QueryInnerJoin(c.DB.Indexing(), sender)
    at := orm.JoinColumn(q.Left, transfers.Timestamp)
    id := orm.JoinColumn(q.Left, transfers.Id)
    balance := orm.JoinColumn(q.Right, accounts.Balance)
    return q.Where(at.Gte(since)).
        OrderBy(balance.Desc(), id.Asc()).
        Limit(10).Offset(offset).
        All(ctx)
}
```

`orm.JoinColumn` 把生成的列绑定到连接的一侧。自连接时，同一列分别绑定到 `q.Left` 和 `q.Right` 即可区分两侧。使用 `orm.And` 和 `orm.Or` 可以组合来自两侧的条件。所有 `Where` 条件都作用于连接后的行。

需要保留找不到账户的转账时，使用 `orm.QueryLeftJoin`，结果的 `Right` 为可空指针。对绑定到右侧的账户主键调用 `IsNull()` 可以只选出这些转账。Isolated 会在筛选和分页之前限定两侧的链。[连接与分页测试](../orm/join_test.go)

### 查询授权事件的所有者和当前额度

`api-functions` 模板提供授权事件、账户和额度三张表。下面的查询返回指定时间以来发生的授权事件、所有者账户，以及查询时该所有者对同一 spender 的额度。一个所有者可以授权多个 spender，匹配额度时需要同时比较两列。

```go
type approvalWithOwner = orm.Joined[models.ApprovalEventRow, models.AccountRow]

func approvalPage(ctx context.Context, c *runtime.Context, since int64, offset int) ([]orm.Joined[approvalWithOwner, *models.AllowanceRow], error) {
    events, accounts, allowances := models.ApprovalEventColumns, models.AccountColumns, models.AllowanceColumns
    pair := orm.QueryInnerJoin(c.DB.Indexing(), orm.Equal(events.Owner, accounts.Address))
    owner := orm.JoinColumn(pair.Right, accounts.Address)
    spender := orm.JoinColumn(pair.Left, events.Spender)
    q := orm.ThenLeftJoin(pair, orm.Equal(owner, allowances.Owner), orm.Equal(spender, allowances.Spender))
    at := orm.JoinColumn(q.Left, orm.JoinColumn(pair.Left, events.Timestamp))
    id := orm.JoinColumn(q.Left, orm.JoinColumn(pair.Left, events.Id))
    return q.Where(at.Gte(since)).OrderBy(at.Desc(), id.Asc()).Limit(3).Offset(offset).All(ctx)
}
```

第一步内联接只保留已有所有者账户的事件。`row.Left.Left` 是授权事件，`row.Left.Right` 是账户。没有对应额度记录时，`row.Right` 为 `nil`。继续追加表时，把当前查询交给 `orm.ThenInnerJoin` 或 `orm.ThenLeftJoin`，用 `orm.JoinColumn` 从已有结果选取联接列。所有联接建好后再筛选、排序和分页。调用 `All` 后，数据库在回调事务中用同一条 SELECT 完成联接和分页。Isolated 下每个表都按事件所属链限定。[验证记录](../parity/runs/native-chained-joins/RESULT.md)

### 在 Go 回调中过滤和分页

在上面的 ERC-721 项目中，用当前版本的 `ponder codegen --typed` 重新生成模型，以便比较值使用列的编码器。查询某个地址持有的代币时，可以按代币 ID 排序并只读取当前页。

```go
func tokensByOwner(ctx context.Context, c *runtime.Context, address string, offset int) ([]models.TokenRow, error) {
    col := models.TokenColumns
    return models.Token.Bind(c.DB.Indexing()).Query().
        Where(col.Owner.Eq(address)).
        OrderBy(col.Id.Asc()).
        Limit(20).Offset(offset).
        All(ctx)
}
```

每个比较值使用该列的 Go 类型。例如代币 ID 列接受 `big.Int`，地址列接受 `string`。列提供 `Eq`、`Ne`、`Lt`、`Lte`、`Gt`、`Gte` 和 SQL NULL 检查 `IsNull`、`IsNotNull`。比较和排序遵循 PostgreSQL 列类型的运算规则，包括枚举和自定义编解码器的存储类型。多个 `Where` 条件按 AND 组合。

`OrderBy` 按参数顺序应用 `Asc()` 或 `Desc()`。分页时把主键加入排序条件，可稳定区分其他列值相同的行。`Limit(0)` 返回空结果，省略 `Limit` 可读取所有匹配行。页大小和偏移量须为非负数。更改查询条件会得到一个新查询，可以从同一个基础查询取不同页。

`All(ctx)` 在当前回调的业务事务中执行，能读到已缓冲的写入。Isolated 查询自动限制到本次事件的链。在生成的 `--typed --callback-db` 回调中可以直接从绑定的表调用 `db.Token.Query()`。使用生成的列查询三张或更多表时，可用 `orm.ThenInnerJoin` 或 `orm.ThenLeftJoin` 继续添加表。[三表授权查询](#查询授权事件的所有者和当前额度) · [模型查询测试](../orm/query_test.go)

### 查询地址转入或转出的记录

在 ERC-721 模型中，可以用 `orm.Or` 匹配转出方或接收方，再用 `orm.And` 限定事件的时间范围。导入 `github.com/ysh0566/ponder-go/orm` 后，下面的函数查询指定地址在半开时间区间内参与的转账。同一笔转账的双方都是该地址时，结果只包含一行。

```go
func walletTransfers(ctx context.Context, c *runtime.Context, address string, start, end int64) ([]models.TransferEventRow, error) {
    col := models.TransferEventColumns
    wallet := orm.Or(col.From.Eq(address), col.To.Eq(address))
    window := orm.And(col.Timestamp.Gte(start), col.Timestamp.Lt(end))
    return models.TransferEvent.Bind(c.DB.Indexing()).Query().
        Where(wallet, window).
        OrderBy(col.Timestamp.Asc(), col.Id.Asc()).
        All(ctx)
}
```

`orm.And` 和 `orm.Or` 接受同一张表的一个或多个条件，也可以嵌套。多次调用 `Where` 会继续用 AND 限定结果。Isolated 模式会对整个条件组应用当前链限制。[组合条件与分页测试](../orm/query_test.go) · [链隔离测试](../orm/join_test.go)

### 为数据库列绑定自定义 Go 类型

例如，索引器可以在 Go 回调中使用 `time.Duration`，并在数据库中以 `text` 保存 `"1.5s"`。在 `schema.json` 的列上设置 `goCodec`。`type` 指定已有的存储类型，`goCodec.type` 和 `goCodec.name` 分别指向生成包中的 Go 类型和编解码器变量。两者均使用导出的 Go 标识符。

```json
{"tables":[{"name":"job","columns":[
  {"name":"id","type":"text","primary":true},
  {"name":"elapsed","type":"text","notNull":true,"goCodec":{"type":"Duration","name":"DurationCodec"}}
]}]}
```

在项目的 `models/duration.go` 中定义转换。解码函数接收存储层按列类型读出的 Go 值，例如 `text` 对应 `string`，`bytes` 对应 `[]byte`。可用类型别名引用其他包定义的类型。

```go
package models

import (
    "time"

    "github.com/ysh0566/ponder-go/orm"
)

type Duration = time.Duration

var DurationCodec = orm.ColumnCodec[Duration]{
    Encode: func(v Duration) (any, error) { return v.String(), nil },
    Decode: func(raw any) (Duration, error) {
        text, err := orm.DecodeString(raw)
        if err != nil {
            return 0, err
        }
        return time.ParseDuration(text)
    },
}
```

运行 `ponder codegen --schema schema.json --typed --package models --out models/models.go`。在回调中调用 `models.NewJobInsert("job-1", 1500*time.Millisecond)` 即可创建写入参数，读回的 `JobRow.Elapsed` 为 `time.Duration`。普通结构体模式也会生成对应的 Go 字段。生成模型的 JSON 使用该 Go 类型的 JSON 表示。

同一编解码器也可绑定到主键，或绑定到 `text[]` 以逐个转换非空元素。类型化数组使用 `[]orm.Nullable[T]`，可空列使用 `orm.Nullable[T]`。构建参数时会保存编码结果；执行写入时会先检查转换错误，批量写入中有一项编码失败，整批都不会提交。[可编译示例](../orm/testdata/custom/codec.go) · [双库读写测试](../orm/custom_codec_test.go)

### 网络类型与几何类型

在 `schema.json` 的 `columns` 中可以声明 `{"name":"subnet","type":"cidr"}`。同样可用 `inet`、`interval`、`macaddr`、`macaddr8` 和 `time`，数组类型在名称后加 `[]`。生成的 Go 模型以字符串保存这六类标量。数据库校验输入并返回规范形式，例如写入 `2001:0db8:0:0::1` 后可读到 `2001:db8::1`。

`point` 和 `line` 在 Go 模型中分别接受两个坐标和三个直线系数。GraphQL 以 PostgreSQL 文本表示这些值，例如点 `"(1,2)"` 和直线 `"{1,0,-1}"`。通过 `orderBy` 对几何列排序和翻页时，按规范文本的字典序排列。下面的查询适用于含有 `origin point` 和 `axis line` 两列的 `drawing` 表。[双后端读写与查询用例](../graphql/native_column_types_test.go)

```graphql
{ drawings(where: {origin: "(1,2)"}, orderBy: "origin") { items { id origin axis } } }
```

## 用 WebSocket 通知追块

在单库 Go 索引器的 `config.Chain` 中设置 `WS`，收到 `newHeads` 通知后，运行器会查询 RPC，从持久化进度补齐新区块。Isolated 各链独立轮询。默认多链和 Omnichain 共享一个轮询器，任一参与链的通知均可唤醒它，定时检查采用参与链中最短的轮询间隔。[多链调度实现](../runtime/ordered_indexer.go)

```go
chain := config.Chain{
    Name: "local",
    ID:   31337,
    RPC:  []string{"http://127.0.0.1:8545"},
    WS:   "ws://127.0.0.1:8545",
    PollingIntervalMS: 1000,
}
```

`PollingIntervalMS` 控制定时检查的间隔。订阅断线或网关拒绝订阅时，定时检查仍会追块。使用普通 HTTP 轮询的项目可以省略 `WS`。同一项目只更换通知地址时会沿用已有索引区间。[通知、断线与重连实测](../parity/runs/native-head-notifications/RESULT.md)

使用独立业务库和同步库时，默认多链和 Isolated 都按 Go 来源配置中每条链的 `ws` 订阅新区块，并按该链的 `pollingInterval` 定时查询 RPC。省略 `ws` 后只轮询，省略 `pollingInterval` 时默认一秒。收到通知后，运行器从该链配置的 RPC 读取规范区块。订阅丢失期间，定时检查会从已提交位置补齐新区块。双库多链 Omnichain 则在任一参与链通知到达或最短轮询间隔到期后，核对各链的进度。临时 RPC 错误的重试间隔仍由 `RetryInterval` 单独控制。[双库追块与断线验证](../parity/runs/native-managed-head-notifications/RESULT.md)

将 `options.Live` 设为 `&historical.RuntimeLiveOptions{}` 即可使用逐链配置。要让所有参与链每 250 毫秒检查一次链头，可以显式设置作业级间隔。各链的 WebSocket 通知仍然生效。

```go
options.Live = &historical.RuntimeLiveOptions{PollingInterval: 250 * time.Millisecond}
```

## 从同一个 Go 项目索引多条链

需要各链独立写入时，将 `store.New` 和 `config.Config.Ordering` 都设置为 `schema.Isolated`。每张业务表要有 SQL 列 `chain_id`、Go 模型属性 `chainId`，并将该列包含在主键中。在 `cfg.Chains` 配置各链的名称、ID 和 RPC，在每个来源的 `Chain` 指定所属链。多条链可以使用同一个来源名称和处理函数。回调从 `c.Chain.ID` 获取当前链 ID。

```go
worker, err := runtime.NewIndexer(cfg, db, handlers)
if err != nil {
    return err
}
routes := query.New(db)
for _, chain := range cfg.Chains {
    routes.ChainNames[chain.ID] = chain.Name
}
app, err := runtime.LaunchApplication(ctx, worker, routes, "127.0.0.1", 42069)
if err != nil {
    return err
}
return app.Wait()
```

原子存储的单链和独立多链索引器会根据每条链的 `ReorgWindow`（单位为秒，默认 180）推进最终确认位置。即使持续索引且没有设置 `EndBlock`，较早区块的撤销日志也会清理。窗口内的写入保留撤销记录，发生重组时索引器会回到共同祖先并重放新区块。将窗口设为 0 会立即确认已索引区块。[两个后端的重组验证](../parity/runs/native-continuous-finality/RESULT.md)

一条链的 RPC 临时不可用时，其他链继续追块，`/ready` 等待所有参与索引的链完成追赶。某条链所有来源均指定 `EndBlock` 时，该链处理到最后一个结束区块，等它达到配置的最终性后停止轮询。所有链结束后 HTTP 查询继续可用。

## 使用默认多链排序

要让多条链的 Go 回调更新同一张业务表，并允许较快的链先提交，在 `cfg.Chains` 中配置各链，在每个来源的 `Chain` 字段指定链名。下面沿用前例的 `cfg`、`handlers` 和存储后端。

```go
db, err := store.New(ctx, backend, model, namespace, schema.Multichain)
if err != nil {
    return err
}
cfg.Ordering = schema.Multichain // 新建配置也可省略 Ordering
worker, err := runtime.NewIndexer(cfg, db, handlers)
if err != nil {
    return err
}
```

将 `worker` 传给 `runtime.LaunchApplication`。同一轮可用的区块按 checkpoint 处理，单条链可以先于其他链提交。若链 A 重组，运行器从 A 上第一个失效回调起撤销其后的写入，并重放其他链受影响的回调。即使失效回调没有写行也会触发重放。单纯替换空块会保留其他链已提交的回调结果。检测到跨链回滚且有 RPC 离线时，运行器保留恢复标记，等各链可读取后再重放。这个标记可跨进程重启保留。[重组与恢复测试](../runtime/default_indexer_test.go)

默认排序的原子存储当前使用 `json-v4` 回执格式，包括只配置一条链的应用。如果显式指定的部署命名空间使用旧格式，换一个新的命名空间重新索引。使用独立业务库和同步库的部署可通过 `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` 创建托管运行器，其支持的来源与启动选项见运行矩阵。[运行模式矩阵](RUNTIME_SUPPORT.md)

### 用编译后的 Go 来源配置启动多链

如果项目用来源配置声明链、合约或区块，可将声明与 Go 回调一起交给单库索引器。下面的 `sourceConfig` 由 `config.ParseSourceConfiguration` 返回，`Head` 是在多条链上声明的区块来源。`db` 是按相同排序打开的 `*store.Store`，`onHead` 是 Go 函数 `func(context.Context, *runtime.Context) error`。

```go
functions := []config.SourceIndexingFunction{
    {Name: "Head:block", Fn: runtime.Handler(onHead)},
}
worker, err := runtime.NewSourceIndexer(ctx, sourceConfig, config.SourceBuildOptions{}, functions, db, runtime.Options{})
if err != nil {
    return err
}
```

如果还需要每条参与链的最终确认区块，可显式生成完整构建结果。此过程要访问所有配置链。独立业务库和同步库也使用这种构建结果。[来源构建](../config/source_indexing.go)

```go
base, err := config.BuildSourceConfig(sourceConfig, config.SourceBuildOptions{})
if err != nil {
    return err
}
build, err := config.BuildSourceIndexing(ctx, sourceConfig, base, functions)
if err != nil {
    return err
}
worker, err := runtime.NewIndexerFromSource(build, db, runtime.Options{})
if err != nil {
    return err
}
```

将 `worker` 交给 `runtime.LaunchApplication`，或直接调用 `RunIndexing`。排序来自来源配置，每条参与链保留自己的 RPC 和缓存策略。只有注册了回调的来源决定索引范围。仅注册 `合约名:setup` 的合约在其起始区块执行一次。某条链还有持续事件来源时，该链会继续追块。[运行模式](RUNTIME_SUPPORT.md) · [双后端验收](../parity/runs/native-compiled-indexer/RESULT.md)

区块来源的 `interval` 可以是正整数或负整数。从起始块开始，按间隔的绝对值向前采样。例如 `startBlock: 2, interval: -3` 和 `interval: 3` 都会在第 2、5、8 块触发。直接构造 Go 的 `config.BlockSource` 时可写 `Interval: config.BlockPeriod(-3)`。[Go 配置转换](../config/source_native.go) · [实际出块和重启测试](../parity/runs/native-signed-block-intervals/RESULT.md)

### 为单条链配置 Go RPC 传输

在 `config.SourceBuildOptions.RPCTransports` 中使用来源配置的链名作为键。该链可以省略 `rpc` 地址。如果同时配置了地址，编译后的客户端使用传入的函数。其他链各自使用配置的节点池。下例将 `archive` 链的请求交给项目自己的客户端，适用于需要请求签名或使用非 HTTP 通道的索引器。

```go
// backend 实现 rpc.Requester 的 Call 方法。
options := config.SourceBuildOptions{
    RPCTransports: map[string]rpc.TransportFunc{
        "archive": func(ctx context.Context, method string, params any) (json.RawMessage, error) {
            var result json.RawMessage
            err := backend.Call(ctx, method, params, &result)
            return result, err
        },
    },
}
base, err := config.BuildSourceConfig(sourceConfig, options)
```

函数返回 JSON-RPC 响应中 `result` 的完整 JSON 值。例如，区块高度应编码为 `"0x10"`，空结果应编码为 `null`。协议错误可返回 `*rpc.Error`。函数需要支持并发调用并遵守传入的 `ctx`。每次调用执行一次请求，来源客户端负责排队和重试，每次尝试的超时上限是 10 秒。在 `runtime.NewIndexerFromSource` 中，历史取数与回调读取会使用同一条链的传输；缓存命中可直接返回持久化的结果。订阅新区块仍可单独配置 `ws` 地址。[传输与双后端验证](../parity/runs/native-custom-transport/RESULT.md)

### 原生多链索引器在数据库中断后恢复

数据库在处理链重组时退出后，重新启动原 PostgreSQL 实例，或重新打开原 PGlite 数据目录。用相同的命名空间、模型、配置和处理函数重新创建 `store.Store` 和 `runtime.NewIndexer`。数据库会丢弃未提交的回调事务。索引器会重新处理受影响的区块，并按当前链上的区块哈希更新进度。普通多链和 Omnichain 均覆盖一条链被替换、另一条链保持不变时的恢复。[双后端恢复测试](../parity/runs/native-multichain-engine-recovery/RESULT.md)

普通 Go 索引器按事件提交回调。一笔交易同时触发账户交易、合约日志、合约 CALL 和转账时，如果数据库在 CALL 回调写入后、提交前退出，重启会保留已提交的交易和日志，从 CALL 继续。在默认多链和 Omnichain 下，另一条链的日志回调若读取了旧分支的数据，也会用新分支的数据重新执行。Isolated 会保留另一条链的结果。[双链混合来源的中断位置与恢复结果](../parity/runs/native-mixed-engine-recovery/RESULT.md)

双库实时索引器可以把账户来源的地址设为工厂发现的子地址，再注册 `Wallet:transaction:to`，同时监听工厂日志和子合约 CALL。数据库在重放这笔账户交易的写入期间退出后，使用原业务库、同步库和相同的来源配置重新打开运行器。第一次重新打开时，未提交的交易行应当不存在。运行器会重新交付该回调。Isolated 保留健康链已确认的进度，Omnichain 会按全局顺序重放受分叉影响的另一条链。这里的账户回调监听转入该地址的交易，包括金额为零的交易。[来源声明与回调](../historical/mixed_engine_recovery_test.go) · [三种排序的故障恢复实测](../parity/runs/native-mixed-account-engine/RESULT.md)

要按原生币的流入和流出记账，可在这个账户来源上注册 `Wallet:transfer:to` 和 `Wallet:transfer:from`，将回调的 `transfer.value` 按 wei 加到或减去该子地址的累计净额。内部调用也可能产生转账。同一地址转给自己时会触发两个方向的回调。以逐笔记录记账时，键中需要包含回调方向和事件检查点。业务写入应在回调事务内完成。分叉重放期间数据库退出后，沿用原业务库、同步库和 `BuildID`，使用新的 `OpenID` 重新打开运行器，再调用 `Run`。[双链转账、余额和重启验证](../parity/runs/native-factory-transfer-engine/RESULT.md)

### 用 CLI 启动独立存储的多链索引器

仓库中的 Go 示例监听两条链。每条链从区块 1 开始，每个区块向业务表 `indexed_block` 插入一行。同步缓存使用单独的存储。回调和 HTTP 服务在同一个 Go 进程中运行。[示例代码](../examples/managed-multichain/main.go) · [链配置](../examples/managed-multichain/ponder.json)

示例先用 `config.BuildRuntimeSourceIndexing` 编译 Go 回调。对于固定或省略的区块边界，编译期间可以离线。双库打开时再向有回调的链核验最新块和最终区块。每个执行阶段按参与链的顺序从配置重新建立 RPC 客户端。若项目需要自行设置 HTTP 客户端或按阶段更换节点，可用 `RuntimeOptions.Requesters` 提供自己的工厂。显式的 `"latest"` 边界（包括工厂地址的边界）在编译时需要读取相应链的最新块。[编译与重启验证](../parity/runs/native-managed-source-build/RESULT.md)

在两个终端各启动一个本地节点，并保持运行。

```sh
# 终端 A
anvil --chain-id 1 --port 8545 --no-mining
# 终端 B
anvil --chain-id 2 --port 8546 --no-mining
```

在仓库根目录用第三个终端给每条链各出两个区块，然后启动索引器。以下命令使用本地 PGlite。要使用 PostgreSQL，在启动前设置 `DATABASE_URL`，或设置优先级更高的 `DATABASE_PRIVATE_URL`。

```sh
for port in 8545 8546; do
  curl -fsS "http://127.0.0.1:$port" -H 'Content-Type: application/json' \
    -d '{"jsonrpc":"2.0","id":1,"method":"anvil_mine","params":["0x2"]}'
done
npm install --prefix examples/managed-multichain
go build -o bin/ponder ./cmd/ponder
./bin/ponder start --root examples/managed-multichain \
  --schema ponder_go_blocks --hostname 127.0.0.1 --port 42069 --shutdown-timeout 30s
```

在第四个终端查询进度和已提交的区块数。若使用了其他监听端口，将 `base` 改成启动日志中的地址。

```sh
base=http://127.0.0.1:42069
curl -sS -o /dev/null -w '%{http_code}\n' "$base/ready"
curl -fsS "$base/status" | jq .
sql='{"json":{"sql":"SELECT chain, count(*)::text AS n FROM indexed_block GROUP BY chain ORDER BY chain","params":[]}}'
curl -fsSG "$base/sql/db" --data-urlencode "sql=$sql" | jq .rows
curl -NsSG "$base/sql/live" --data-urlencode "sql=$sql"
```

在全新的节点上，回填期间 `/health` 返回 200，`/ready` 和实时订阅返回 503。就绪后，`/status` 显示 `one` 和 `two` 的高度均为 2，SQL 显示每条链各两行。保持订阅打开，向任一节点再发一次 `anvil_mine`，该链的计数随提交更新。

用 Ctrl-C 停止索引器，保留两个节点。`start` 默认给子进程 5 秒完成退出，示例用 `--shutdown-timeout 30s` 为两个 PGlite 引擎完成事务和关闭留出时间。停机期间出块后，重新执行同一条 `ponder start` 即可补块。PGlite 将两个目录保存在示例的 `.ponder/ponder_go_blocks/` 下。PostgreSQL 使用 `ponder_go_blocks` 和 `ponder_go_blocks_cache` 两个命名空间。自己的 Go 应用可以调用 `runner.QueryServer(ctx)` 创建查询服务，再将 `runner` 和该服务传给 `runtime.LaunchApplication`。修改处理函数逻辑后，用新的 `BuildID` 和命名空间启动新部署。退出时等待应用停止，依次关闭查询服务和运行器。[端到端测试](../cmd/ponder/managed_start_test.go)

### 双库 Go 项目的热重载

启动上一节的两条 Anvil 链，在仓库根目录运行以下命令。用 PostgreSQL 时设置 `DATABASE_PRIVATE_URL` 或 `DATABASE_URL`。用 PGlite 时按上一节安装驱动，并将这两个环境变量留空。

```sh
./bin/ponder dev --root examples/managed-multichain \
  --schema ponder_go_blocks_dev --hostname 127.0.0.1 --port 42070 \
  --shutdown-timeout 30s
```

编辑 `examples/managed-multichain/main.go` 中的 `recordBlock` 并保存。例如，将写入的 `"chain": chain` 改为 `"chain": chain + "-v2"`。编译成功后，CLI 关闭旧进程，用当前修订的业务库和同步缓存重新索引。在上节的查询命令中设 `base=http://127.0.0.1:42070`，即可看到已索引区块也带上新的链名后缀。编译失败时，原进程继续追块并响应查询。恢复原项目内容会重新打开该修订的存储并补齐缺少的区块。

CLI 将完整修订哈希传给子进程的 `PONDER_DEV_REVISION`，将对应业务命名空间传给 `DATABASE_SCHEMA`。示例把修订号用作 `BuildID`，并设置 `RuntimeOptions.Development`。PostgreSQL 为每个修订使用各自的业务和缓存命名空间。PGlite 将每个修订的两个目录保存在 `.ponder/<业务命名空间>/`。开发模式的查询走当前进程的 HTTP 地址，生产部署的公共视图由 `start` 管理。[双后端热重载测试](../parity/runs/native-managed-cli-dev/RESULT.md)

### 双库 PostgreSQL 的独立查询进程

用 PostgreSQL 运行上一节的 `ponder start`，等写入进程建立业务命名空间后，可以在另一终端运行以下命令。将 `READER_DATABASE_URL` 设为同一数据库的只读账号连接串，`--schema` 填写入进程的业务命名空间。查询进程从业务库读取链名、检查点和就绪标记，运行时只需项目的 Go 代码和数据库连接。[Go 示例入口](../examples/managed-multichain/main.go)

```sh
DATABASE_PRIVATE_URL="$READER_DATABASE_URL" ./bin/ponder serve \
  --root examples/managed-multichain --schema ponder_go_blocks \
  --hostname 127.0.0.1 --port 42070
curl -s http://127.0.0.1:42070/status
```

以业务表所有者身份给现有的 PostgreSQL 登录角色授权。下面的角色名、业务命名空间及表名对应这个示例。账号还需具备该数据库的 `CONNECT` 权限。

```sql
GRANT USAGE ON SCHEMA ponder_go_blocks TO query_reader;
GRANT SELECT ON ponder_go_blocks.indexed_block,
                ponder_go_blocks._ponder_go_meta,
                ponder_go_blocks._ponder_go_app,
                ponder_go_blocks._ponder_go_chains,
                ponder_go_blocks._ponder_go_progress TO query_reader;
```

历史回填期间，`/health` 可用，`/ready` 和新建的 `/sql/live` 请求返回 503。写入进程发布就绪状态后，查询端能按链名返回区块高度，已有 SSE 连接也能接收写入进程重启后补入的数据。查询角色只需读取业务命名空间。独立查询部署使用 PostgreSQL。使用 PGlite 时可访问 `start` 自带的 HTTP 服务。

自己的 Go 应用可以调用 `query.OpenManaged(ctx, backend, model, namespace, ordering)`，再将返回值传给 `runtime.LaunchApplication(ctx, nil, routes, host, port)`。退出时先停止 HTTP 服务，再关闭查询服务和 PostgreSQL 连接。[运行和重启测试](../parity/runs/native-managed-cli-serve/RESULT.md)

### 独立存储的有限区间索引

Go 应用通过 `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` 管理独立的业务数据与同步数据时，可以在默认多链排序下将 `RuntimeOptions.Live` 留空，并给每个事件来源设置 `endBlock`。打开时各链都必须已经到达配置的结束高度。要包含创世区块，请为来源设置 `startBlock: 0` 并将 `RuntimeOptions.SourceCheckpoints` 设为 `true`。此时初始 checkpoint 标记区块的起点，回调会收到区块 0。只需索引创世区块时可设置 `endBlock: 0`。新建部署时选择 checkpoint 模式，重开原存储时沿用相同设置。不启用该选项时，有限区间从区块 1 或更高处开始。调用 `Run` 后，索引器处理到各链的结束高度并返回 `Completed`。[来源 checkpoint 验证](../parity/runs/native-bounded-source-checkpoints/RESULT.md)

默认多链将 `Live` 留空时，所有结束高度都需要在打开作业时已经存在。若未确认的区块发生分叉，运行器会暂停就绪状态，协调业务库和同步缓存回滚，并重新执行受影响的跨链回调。追平回滚前各链的进度后恢复就绪。返回 `Completed` 前还会按高度核对各链未确认的结束区块，因此已经先跑完的链也能发现同高度替换。如果分叉穿过本次打开时的最终确认边界，`Run` 会返回错误。[双库有限区间分叉测试](../parity/runs/native-bounded-reorg/RESULT.md)

`RuntimeOptions.Historical.MaxQueryParameters` 控制同步库单条批量 INSERT 可使用的绑定参数数量，适用于区块、日志、交易、回执、调用轨迹、同步区间和工厂子地址。默认值为 16000。运行器按每行需要的参数个数拆批。例如，每条日志需要 12 个参数，设置为 25 时，每条 INSERT 最多写入两条日志。预算容不下一行时，错误会指出数据表和所需的参数数量。可保留原 `BuildID` 和两个存储位置，使用新的 `OpenID` 和更大的预算重启，继续已提交的进度。该设置适用于两种后端和当前支持的排序模式。[批量写入与恢复测试](../parity/runs/native-runtime-query-budget/RESULT.md)

`RuntimeOptions.Historical.QuerySize` 控制历史事件 SQL 查询的初始行数。取值为 1 到 12000，传 0 使用默认预算 12000。默认多链和 Omnichain 按参与链数分摊预算。Isolated 先将预算按链数整除，再由单链回填器计算查询行数。例如，两条链共用预算 12 时，默认多链每次从 10 行开始，Isolated 从 9 行开始。若一个区块的事件填满查询结果，同步库会扩大查询，直到能完整读取该区块。关闭 RPC 缓存的链直接从内存解码。这个设置也适用于默认多链和 Isolated 持续运行时的历史回填及最终确认区块的缓存读取。[小预算回填与中断恢复](../parity/runs/native-historical-query-size/RESULT.md)

关闭某条链的 `cacheRpcRequests` 后，使用内存历史回填时，同一链的来源可以覆盖相隔很远的区间。扫描器会直接跳到下一个来源区间，批次进度仍覆盖中间的空档。两个区块回调在同一高度命中时，区块只读取一次，两个回调都会执行。[不连续区间与结束位置验证](../parity/runs/native-sparse-history-scan/RESULT.md)

要让默认多链等待尚未出现的结束区块，给每个来源设置有限的 `endBlock`，并设置 `RuntimeOptions.Live = &historical.RuntimeLiveOptions{}`。提前启动后，运行器先处理现有区块，再轮询各链，所有链都达到各自的结束高度时返回 `Completed`。到达结束高度时仍在重组窗口内的区块，重启后可能从安全检查点重新执行。[双链未来结束高度与重放测试](../historical/live_runtime_continuous_test.go)

可在同一个构建中注册合约的 `合约名:setup` 回调，并逐链配置 `cacheRpcRequests`。setup 在首个事件前提交。第二条链的 setup 失败时，两条链的初始化写入会一起回滚。用相同的 `BuildID`、存储位置和新的 `OpenID` 重试后可重新执行初始化。对关闭缓存的链，回调通过 RPC 读取区块状态，已有的 RPC 缓存记录会保留。独立存储的 Omnichain 有自己的来源与最终确认要求。[双后端测试](../parity/runs/native-bounded-setup-cache/RESULT.md) · [运行模式矩阵](RUNTIME_SUPPORT.md)

在默认多链排序下使用工厂合约发现子地址时，将 `RuntimeOptions.FactorySources` 和 `SourceCheckpoints` 都设为 `true`。将 `Live` 留空即可在固定高度结束。工厂地址配置里的 `startBlock` 和 `endBlock` 决定扫描创建事件的范围，子合约或账户配置的区间决定向 Go 回调投递哪些事件。例如，工厂在区块 1 创建的子合约，即使其日志回调从区块 3 才开始，仍可在区块 3 收到事件。重开同一部署时，运行器按区块哈希恢复子地址，RPC 节点需能返回创建区间的区块和日志。未最终确认的区块被替换后，回放会使用新分支创建的子地址。[有限区间工厂测试](../parity/runs/native-bounded-factory/RESULT.md)

独立存储的 Omnichain 会自动启用来源 checkpoint。可以注册一个或多个区块回调，各自选择采样间隔，也可以只订阅合约日志、合约 CALL 或账户事件。在一次回填完整区间时，每个来源都要声明结束高度。分次回填和单链实时模式允许省略结束高度。将来源的 `startBlock` 和 `endBlock` 都设为 `0` 可以只处理创世区块。区块回调会收到区块 0，日志回调会收到区块 0 内匹配的日志。执行完整区间的最终确认回填时，各链的结束区块须在本链最终确认。[Omnichain 创世区块测试](../parity/runs/native-omnichain-genesis/RESULT.md)

#### 订阅双库索引器的事件组提交

在 `historical.RuntimeOptions` 上设置 `OnCommitted`，可以在业务事务提交后收到每条链的事件组进度。三种排序均支持回填、实时追块和重放。多条链按 Omnichain 持续追块时，每个区块按全局顺序单独提交。

```go
opts.OnCommitted = func(ctx context.Context, c historical.RuntimeCommit) error {
    log.Printf("operation=%s chain=%d block=%s checkpoint=%s events=%d historical=%t safe=%t",
        c.OperationID, c.ChainID, c.Head.Hash, c.Checkpoint, c.Events, c.Historical, c.Safe)
    return nil
}
```

`Checkpoint` 是本组的来源位置，`Head` 是提交后该链实际扫描到的区块头。一个区块没有匹配到事件时，提交仍能推进扫描位置，通知中的 `Events` 为 0。Omnichain 的一笔事务可以同时提交多条链的事件组，这些通知共享 `OperationID`。回调里可以通过运行器的 `Control(ctx)` 读取已提交的进度。

`Historical` 表示该组使用了历史回填处理逻辑。`Safe` 表示**通知发生时**，持久化的安全检查点已覆盖本组。默认多链会单独推进安全检查点，因此已经写入业务库的历史组也可能收到 `Safe == false`。如果之后发生分叉或重启，同一高度的重放会有新的提交编号，替换分支还可能带来新的区块哈希。

回调返回错误时，运行器会发完这笔事务中其余组的通知，随后从 `Run` 返回错误。进程若在提交后、回调前退出，应用可能收不到该次通知。只关注有限 Isolated 或 Omnichain 的安全回填进度时，还可以使用下面的历史回调。两者同时设置时，每组先调用历史回调，再调用运行器回调。[提交与重放测试](../parity/runs/native-runtime-commit-notifications/RESULT.md)

#### 接收双库回填的提交通知

使用有限区间的 Isolated 或 Omnichain 索引器时，把下面的函数设置在传给 `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` 的选项上。每个 `GroupResult` 对应一条链，包含已提交的来源 checkpoint、区块范围和事件数。Isolated 每次提交一个区块。Omnichain 的一笔事务可以同时提交多条链的事件组。

```go
opts.Historical.OnCommitted = func(ctx context.Context, group historical.GroupResult) error {
    log.Printf("chain=%d checkpoint=%s range=%v events=%d attempts=%d",
        group.ChainID, group.Checkpoint, group.BlockRange, group.Events, group.Attempts)
    return nil
}
```

收到通知时，业务数据与安全检查点已经提交，函数中可以调用运行器的 `Control(ctx)` 读取进度。`Attempts` 是该批次尝试执行的次数，包括补取事件输入后的重试。若数据库提交应答丢失、运行器通过数据库中的提交记录确认成功，`Reconciled` 为真。

通知函数返回错误时，运行器会发完同一笔事务内其他链的通知，随后从 `Run` 返回错误。重新打开同一部署会从安全检查点继续。若进程在提交后、调用通知函数前退出，重启会跳过已经提交的事件组。初始化和就绪分别使用 `OnSetupCommitted` 和 `OnActivated`。

Omnichain 的 `opts.Historical.Clock` 同时用于回填协调器的链头刷新计时与本地同步的区间大小估算。默认使用系统时间。传入自定义函数时，它需要支持多个链并发调用。链上区块时间和 checkpoint 仍由 RPC 区块头确定。[提交、报错与恢复测试](../parity/runs/native-historical-commit-observers/RESULT.md)

#### 双库 PostgreSQL 回填的事务重试

`historical.OpenRuntimePostgres` 在初始化和历史回填的业务事务遇到 PostgreSQL 死锁（`40P01`）或序列化冲突（`40001`）时重试。默认从 125 毫秒开始等待，每次翻倍，最多重试 9 次。若 PostgreSQL 在提交时报告冲突，运行器先重新核对所有权、操作记录和提交前的进度，再决定能否重跑同一批。重试可能再次调用同一个 Go 处理函数，业务结果应写入该回调的数据库事务。

应用可设置 `opts.Historical.RetryWait` 记录等待，或在自己的时间预算用尽时返回错误。下面的例子将单次等待限制为两秒，关闭运行器或取消作业会中断等待。

```go
opts.Historical.RetryWait = func(ctx context.Context, delay time.Duration) error {
    timer := time.NewTimer(min(delay, 2*time.Second))
    defer timer.Stop()
    select {
    case <-ctx.Done():
        return ctx.Err()
    case <-timer.C:
        return nil
    }
}
```

PGlite 对每笔事务执行一次。实时轮询、Go 处理函数的业务错误和失去数据库连接都有各自的退出或恢复流程。提交结果无法确认时，本次运行返回错误，应用应关闭运行器并使用同一部署、全新的 `OpenID` 重新打开。[事务冲突与重启验证](../parity/runs/native-historical-retry-wait/RESULT.md)

#### 等待双库 Omnichain 的区间最终确认

在 Omnichain 回填模式下，两个构造函数都支持 `RuntimeOptions.OmnichainFinalityPollInterval`。零值表示在打开时检查一次。正值表示按指定间隔重新读取各链的最新区块，再按各自的重组窗口计算最终确认位置。作业等到每条链自己的结束区块都已最终确认。若有 `setup`，其起始位置和配置的读取高度还须处于各链共同确认的位置以内。

例如，A 和 B 都以第 3 块为结束高度，B 的结束块时间为 130，A 的为 140。两块都已在本链最终确认时，作业先提交共同确认位置以前的回调，再按 checkpoint 提交余下的 A 链回调。即使 B 停在第 3 块，作业也能就绪。如果 A 的最后一个区块中有回调失败，该块的业务写入和检查点一起回滚。使用相同的存储、配置和 `BuildID`，换一个 `OpenID` 重启后，会重新执行该块。[回调失败、空区块和重启验证](../parity/runs/native-omnichain-finalized-tail/RESULT.md)

下面的 `opts` 是已配置好存储、来源和 Go 回调的 `historical.RuntimeOptions`。示例为等待和回填合计预留十分钟，作业结束后释放上下文。

```go
opts.OmnichainFinalityPollInterval = 3 * time.Second
jobCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
defer cancel()
runner, err := historical.OpenRuntimePostgres(jobCtx, opts)
if err != nil {
    return err
}
defer runner.Close(context.Background())
_, err = runner.Run(jobCtx)
return err
```

等待期间，运行器只读取链数据。即使链 A 的结束区块尚未最终确认，本轮仍会核验链 B 已确认的结束区块，以及已经可以读取的 `setup` 区块。如果节点返回错误或区块高度不符，构造函数会在本轮返回错误。所有链满足条件后才打开业务库和同步库，随后由 `Run` 执行回调。取消等待或达到超时会结束这次打开。使用 PGlite 时将构造函数换成 `historical.OpenRuntimePGlite`。[双后端回填与取消测试](../parity/runs/native-omnichain-finality-wait/RESULT.md) · [双链错误用例](../parity/runs/native-omnichain-peer-finality-check/RESULT.md)

#### 双库 Omnichain 在一条链上持续追块

Go 来源配置使用 `ordering: "omnichain"`，且编译结果只有一条参与链时，在首次打开运行器前设置 `options.Live`。运行器先回填已最终确认的历史，再处理该链尚未最终确认的区块。没有 `setup` 回调的项目也可以提前启动，从未来的区块高度开始。使用 `setup` 时，它读取的区块须已最终确认。来源可以省略 `endBlock`。设置结束高度时，运行器处理到该高度后返回。

```go
options.Live = &historical.RuntimeLiveOptions{PollingInterval: time.Second}
runner, err := historical.OpenRuntimePostgres(ctx, options)
if err != nil {
    return err
}
defer runner.Close(context.Background())
_, err = runner.Run(ctx)
return err
```

使用 PGlite 时调用 `historical.OpenRuntimePGlite`。保留业务库、同步库和 `BuildID`，给重启后的运行器分配新的 `OpenID`，并沿用相同的实时配置。分叉期间可通过 `Ready` 观察暂停与恢复，未最终确认的回调可能再次执行。[两种后端的分叉和恢复测试](../historical/omnichain_live_single_test.go)

#### 双库 Omnichain 在多条链上持续追块

在 Go 来源配置中设置 `ordering: "omnichain"`，给每条参与链注册回调。业务数据和同步缓存使用两个 PostgreSQL 命名空间或两个 PGlite 目录。沿用上节的打开与关闭代码，在首次打开前设置实时选项。

```go
options.Live = &historical.RuntimeLiveOptions{
    PollingInterval: time.Second,
    RetryInterval:   2 * time.Second,
}
```

运行器先读取各链链头，再提交各链共同进度以内最早的完整区块。区块时间相同时，按链 ID、区块高度排序。例如 A 的节点到达第 4 块、B 才到第 2 块时，A 上时间晚于 B 链头的回调会等待。需要长期跟链的来源可以省略 `endBlock`。如果各链都设置了结束高度，已最终确认结束区块的链会解除对其他链的进度限制，全部结束区块都已确认和处理后，`Run` 返回 `Completed=true`。

查询 `runner.Control(ctx)` 可获得最近提交的全局检查点 `OrderedCheckpoint` 和已不可撤销的 `OrderedSafeCheckpoint`。运行中遇到分叉时，运行器会暂停就绪状态，撤销受影响的业务写入，并按新的跨链顺序重放回调。即使分叉链的回调还在等待，另一条链也可能已经提交了需要重放的写入。重启时保留两库、配置和 `BuildID`，换用新的 `OpenID`。回调可能再次执行，需要随分叉撤销的变更应写入业务事务。[两链回调和恢复测试](../historical/omnichain_live_multichain_test.go) · [运行记录](../parity/runs/native-omnichain-live-scheduler/RESULT.md)

两条链都只订阅工厂子合约日志时，打开选项需要同时设置 `FactorySources: true` 和 `SourceCheckpoints: true`。同一份配置里可以让一条链缓存 RPC，另一条链关闭缓存。运行中若旧区块已被节点丢弃，运行器会按已提交游标的高度核对当前区块。确认发生分叉后，它从共同祖先恢复工厂注册，撤销失效子合约的业务写入，并按全局顺序重放受影响的日志。另一条链上仍然有效的日志也可能再次进入回调。[两条 Anvil 链的可复现用例](../parity/runs/native-omnichain-factory-log-fork/RESULT.md)

两条链在同一次轮询前都发生分叉时，运行器会按各链新分支的工厂日志恢复子地址。业务处理函数通过回调事务写入共享数据即可。测试中两条链从同一祖先高度分叉，新分支分别在第 3 块和第 2 块注册子地址。两种数据库都按链与区块的实际交易回执重建了共享业务行。[双链同时分叉与冷重启](../parity/runs/native-simultaneous-factory-forks/RESULT.md)

如果数据库在两条新分支的工厂日志重放期间退出，恢复原有业务库与同步库，沿用 `BuildID` 并使用新的 `OpenID`。数据库刚恢复时能读到的日志，可能仍在两条链共同的安全检查点之后。实测中，链 202 的第一条新日志已提交，链 101 的下一条日志仍在事务内。重新打开索引器时，运行器撤销了第一条日志的写入，随后按顺序重放全部五条新日志。对外提供查询前，等待 `Ready` 返回 `true`。[三个数据库中断位置与两次重启](../parity/runs/native-simultaneous-factory-forks/RESULT.md#database-exit-during-log-replay)

#### 自行提交多链 Omnichain 实时区块

自行管理事件流的 Go 应用可以使用 `store.OpenManagedLiveRuntimePostgres` 或 `store.OpenManagedLiveRuntimePGlite`，将存储排序设为 `schema.Omnichain`，并启用 `Continuous` 与 `SourceCheckpoints`。调用方需要取得每条参与链的进度，确定哪些完整区块可以按全局检查点提交。存储层会在执行回调前拒绝乱序批次和迟到的区块。

`Control` 返回的 `OrderedCheckpoint` 指向最近提交的区块，`OrderedSafeCheckpoint` 指向可以清理撤销记录的最后一个区块。分叉时通过 `CoordinateReorg` 提交共同祖先和孤块。恢复后根据各链的 `Cursors` 重新取得替换及重放区块，按全局顺序提交，直到 `ReplayTargets` 清空。使用高层运行器时，这些步骤由 `Run` 自动执行。[两条链写同一业务行、中断和两次重启的完整示例](../store/managed_live_omnichain_continuous_test.go)

#### 为新部署复用已确认的静态日志缓存

改写 Go 回调后，可以复用旧部署已经同步的静态合约日志，让新回调从空业务表开始执行。双库的默认多链、Isolated 和 Omnichain 均可使用这个入口。在两套配置中为要复用的链启用缓存。一次性的历史回填可把 `RuntimeOptions.Live` 留空。需要持续跟链时，给新部署设置 `RuntimeOptions.Live` 并省略来源的 `endBlock`。进入实时阶段后，运行器从节点获取尚未确认的事件，遇到分叉会撤销旧分支的业务写入，再处理替换分支。[持续追块与分叉用例](../historical/finalized_log_cache_live_test.go)

先停止旧写入进程，用旧部署原有的配置、`BuildID` 和一枚新的 `OpenID` 重开旧库。新部署使用自己的业务和同步命名空间。在 PGlite 上，每个部署还需要自己的一对数据目录。以下函数接收已通过 `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` 打开的两个运行器，调用方负责关闭它们。

```go
func rebuild(ctx context.Context, previous, next *historical.RuntimeRunner, chainID uint64) error {
    if err := next.SeedFinalizedLogs(ctx, previous, chainID); err != nil {
        return err
    }
    _, err := next.Run(ctx)
    return err
}
```

要预热多条链，在第一次调用 `Run` 前对每个链 ID 调用一次 `SeedFinalizedLogs`。复制时两个运行器都应空闲。请选择由自己管理、链数据来源可信的旧部署。新部署通过自己的 RPC 核对旧部署首次打开时记录的最终确认区块，只复用该高度以内、两套区间重叠且匹配过滤条件的缓存。例如，旧部署在链 A 同步了高度 1 至 3，在链 B 只同步了高度 1。新部署在两条链上都回填 1 至 3 时，链 A 的静态日志直接从库中读取，链 B 还会通过 RPC 获取高度 2 和 3 的日志。运行器仍会核验规范链的区块头，区块回调也会照常执行。若旧库只保留了日志行，缺少可证明查询完整的覆盖区间，目标会向 RPC 重新获取该段日志。工厂地址发现与事件源的调用轨迹沿用各自的获取流程。回调查链结果可以单独预热。旧部署的业务行、进度和恢复记录均保存在原库。日志数据与覆盖区间在目标同步库的同一事务中提交，重复预热同一区间是安全的。[默认多链和 Isolated 实测](../parity/runs/native-bounded-log-cache/RESULT.md) · [Omnichain 双库测试](../historical/finalized_log_cache_test.go)

预热静态日志后，默认多链运行器仍会向节点读取历史区块和完整交易。rETH 的一次 PostgreSQL 实测覆盖连续 8 个区块，其中 6 个没有匹配事件。新部署从缓存读取了全部 5 条日志，仍发出 35 次按高度读块请求，其中 18 次要求返回完整交易。为这类回填准备 RPC 时，需要节点同时提供历史区块和交易。[逐高度实测](../parity/runs/native-reth-warm-block-reads/RESULT.md)

#### 为新部署复用已确认的调用轨迹

改写合约函数或账户转账的 Go 回调后，可以让新部署用旧部署已经取得的调用轨迹重建业务表。双库运行器的默认多链、Isolated 和 Omnichain 都支持这个入口，适用于静态地址和工厂发现的子地址。

```go
func rebuildWithTraces(ctx context.Context, previous, next *historical.RuntimeRunner, chainIDs []uint64) error {
    for _, id := range chainIDs {
        if err := next.SeedFinalizedTraces(ctx, previous, id); err != nil {
            return err
        }
    }
    _, err := next.Run(ctx)
    return err
}
```

按上一节的方式打开两个空闲的运行器，为要复用的链启用缓存，并在新部署第一次调用 `Run` 前按链导入。新部署用自己的节点核对旧部署首次打开时的最终确认区块。只有两个部署的高度范围重叠、且缓存能够满足过滤条件和交易回执要求时，回填才会跳过该区块的 `debug_traceBlockByNumber`。已确认的空结果同样有效。缺失的区间、需要更完整回执的来源及实时新区块仍向节点取数。区块头仍由新部署核验。

导入的轨迹、关联交易和回执、覆盖区间以及适用的工厂注册记录在同一事务中提交。重复导入相同数据是安全的，发现同一主键的数据冲突时会回滚本次导入。新部署执行自己的 Go 回调，重新生成业务表。回调自身发出的 RPC 请求可使用下一节的入口单独预热。[双链与冲突回滚测试](../historical/finalized_trace_cache_test.go)

#### 为新部署复用已确认的回调 RPC 结果

双库 Go 索引器的处理函数通过 `args.Context.Client.GetBalance` 或 `ReadContract` 读取事件所在区块时，新部署可以从旧部署复制已缓存的响应，然后用自己的处理函数重建业务表。只有区块回调的项目也可以使用这个入口。

```go
func rebuildWithRPC(ctx context.Context, previous, next *historical.RuntimeRunner, chainID uint64) error {
    if err := next.SeedFinalizedRPCResults(ctx, previous, chainID); err != nil {
        return err
    }
    _, err := next.Run(ctx)
    return err
}
```

在新部署第一次调用 `Run` 之前，按需为每条链调用一次。从自己管理、链数据可信的旧部署导入。两个运行器都须空闲，并为该链启用 RPC 缓存。新部署用自己的节点核验旧部署首次打开时记录的最终确认区块。复制范围按 RPC 请求自身记录的区块号计算。只有正区块号且不超过该确认高度的响应才会复制。创世块（高度 0）的响应在同步库中没有记录高度，也会重新查询。`latest`、缺少高度的记录及更高区块的读请求会在新部署首次使用时走原有查询流程。例如，旧部署打开时已确认到高度 2，新部署可复用高度 1 和 2 的余额，并向节点读取高度 3 的余额。

同一条链可以在 `Run` 前分别调用 `SeedFinalizedLogs` 和 `SeedFinalizedRPCResults`。两次调用各自提交。重复导入相同响应是安全的。目标已有同一请求的不同结果时，本次 RPC 导入会回滚并返回错误。[区块回调与双链验证](../historical/finalized_rpc_cache_test.go) · [分叉余额验证](../historical/finalized_log_cache_live_test.go)

<a id="为已确认的-omnichain-回填复用工厂子地址"></a>

#### 为已确认的历史回填复用工厂子地址

默认多链、Isolated 和 Omnichain 的双库索引器都可以在第一次 `Run` 前，从已扫描同一工厂的旧部署导入已确认的子地址及其首次注册高度。两个运行器都须空闲，并为这条链启用 RPC 缓存。接收方须启用 `FactorySources` 和 `SourceCheckpoints`。按前一节的方式用各部署自己的配置打开两个运行器。

```go
if err := next.SeedFinalizedFactoryDiscovery(ctx, previous, chainID); err != nil {
    return err
}
_, err := next.Run(ctx)
return err
```

工厂的链、父地址、事件签名、子地址字段位置和发现区间共同决定哪些记录可复用。新部署会用自己的节点核验旧部署首次打开时的最终确认区块。从工厂配置的起始高度开始，只导入有连续扫描记录的部分，最远到该确认高度和工厂结束高度中的较低者。例如，旧库记录了高度 1、2、4、5 的扫描结果。由于缺少高度 3，新部署只导入高度 1 和 2 的注册，再向节点查询后续发现区间。

默认多链和 Isolated 的逐块回填会取所有父地址都已扫描的连续区间。例如，两个父地址分别扫到第 3 块和第 2 块，回填会复用前两块，并向节点查询第 3 块。在第 2 块注册的子地址从第 2 块开始参与事件匹配。对于需要新扫描的区块，返回的工厂日志须属于选定的区块号和哈希，并且仍在规范链上。关闭缓存的链仍向节点查询。[双链回填及重启测试](../historical/finalized_factory_bounded_test.go)

导入会同时提交子地址和扫描区间。如果两套库对已扫描区间内的注册记录有分歧，本次导入会回滚。例如，目标库已完整扫过高度 2，却没有记录旧库在高度 2 发现的子地址，这次导入也会报错。成功导入后可以重复调用，也可以关闭新部署，在下次打开时回填。运行器仍会按当前来源配置获取子合约事件并执行 Go 回调。从已有业务游标恢复时，运行器会按区块哈希重建游标之前的注册记录。实时追块或分叉后重建时，也会向节点核对当前分支。[两条 Anvil 链上的回填验证](../parity/runs/native-finalized-factory-discovery/RESULT.md)

#### 恢复时复用按区块哈希查询的工厂日志

从已有游标重启，或在实时追块中重建分支时，双库索引器会逐块核对区块哈希、父哈希和交易。启用该链的 RPC 缓存后，运行器会保存恢复过程中验证过的工厂 `eth_getLogs` 响应。同一条链、同一区块哈希、相同地址和主题的请求可以复用，包括没有注册事件的空结果。分叉产生的新哈希、过滤条件变化以及缺少可用缓存的区块都需要向节点取数。关闭 RPC 缓存的链继续逐次查询。

要让新部署使用旧部署已经查询过的这些日志，在新部署第一次 `Run` 前调用 `next.SeedFinalizedRPCResults(ctx, previous, chainID)`。可同时按前一节调用 `SeedFinalizedFactoryDiscovery`，为历史回填导入工厂扫描区间和子地址的注册高度。两次导入各自提交。跨部署复制按旧部署首次打开时的最终确认高度截断，仅包含记录了正区块号的响应。只进行过区间扫描的旧库，在首次恢复时需要按哈希读取日志。[双链重启与分叉验证](../parity/runs/native-factory-branch-cache/RESULT.md)

#### 分次回填双库 Omnichain

区间较长时，可让一次运行提交各链共同确认的部分。等每条链的起点在本链最终确认后，设置 `OmnichainFinalizedPrefix`。需要长期索引的来源可以省略 `endBlock`，同一个项目可以保留其他来源的结束高度。配置了 `setup` 的作业还须等它使用的区块落在各链共同确认的位置以内。各链区块时间相同时，运行器按链 ID 排序。

下面的函数返回本次运行后部署是否就绪。调用方每次传入新的 `openID`，保留原有存储、配置和 `BuildID`。使用 PGlite 时将构造函数换成 `historical.OpenRuntimePGlite`。

```go
func backfillPrefix(ctx context.Context, opts historical.RuntimeOptions, openID string) (bool, error) {
    opts.OpenID = openID
    opts.OmnichainFinalizedPrefix = true
    runner, err := historical.OpenRuntimePostgres(ctx, opts)
    if err != nil {
        return false, err
    }
    result, runErr := runner.Run(ctx)
    return result.Ready, errors.Join(runErr, runner.Close(context.Background()))
}
```

此模式保留 `Live` 和 `OmnichainFinalityPollInterval` 的零值。只要有事件源省略了 `endBlock`，每次调用只回填本次打开时各链共同确认的区块，随后返回 `Ready=false`、`Completed=false`。例如，A 链长期监听区块、B 链长期监听合约日志时，B 的节点落后会暂缓 A 上较晚的回调。用新的 `OpenID` 重开同一部署，B 追上后，两链可按 checkpoint 顺序继续写入。要跟上后续已确认区块，由调用方再次调用上面的函数。[双链验证](../parity/runs/native-open-ended-finalized-prefix/RESULT.md)

如果所有来源都设有结束高度，且仍有链的结束块待确认，`Run` 正常返回，`Ready` 和 `Completed` 都为 `false`。已提交的业务写入和检查点保存在数据库中。使用相同的链头重开不会重复入账。所有结束块在本链最终确认后，运行器按全局顺序补齐剩余回调，再发布部署并报告就绪。[双后端回填与中断恢复](../parity/runs/native-omnichain-finalized-prefix/RESULT.md)

通过 `runtime.LaunchApplication` 启动这个作业时，部分回填结束后 HTTP 继续监听。`/health` 返回 200，`/ready` 保持 503。要继续回填，先正常停止这个进程以释放两库，再使用新的 `OpenID` 启动同一部署。各链的结束区块都达到最终性并处理完毕后，`/ready` 返回 200。使用 `runtime.PublishViewsOnReady` 时，部分回填结束后查询视图仍指向原部署。[HTTP 就绪与视图切换验证](../parity/runs/native-prefix-application-readiness/RESULT.md)

若自行封装索引器，`runtime.ApplicationIndexerWithResult` 的 `RunIndexingWithResult` 方法可以返回本次运行结束时的就绪值。包装器应将这个值传给调用方。只有 `RunIndexing` 方法的有限作业仍可通过返回 `nil` 告知应用索引已完成。

#### 配置双库 Omnichain 的区块回调

例如，在 Go 来源配置的 `blocks` 字段中加入以下两个来源，然后向 `config.BuildSourceIndexing` 注册 `Sample:block` 和 `Audit:block`。采样从各自的 `startBlock` 开始，两个端点都包含在内。

```go
blocks := map[string]any{
    "Sample": map[string]any{"chain": "mainnet", "startBlock": 1, "endBlock": 8, "interval": 5},
    "Audit":  map[string]any{"chain": "mainnet", "startBlock": 2, "endBlock": 7, "interval": 2},
}
```

区块采样以间隔的绝对值为步长。`interval: -5` 和 `interval: 5` 在同一起始高度会匹配相同的区块。来源回调描述保留配置中的符号。用 `runtime.NewIndexer` 直接构造区块来源时，字段保存步长，例如 `config.BlockSource{Name: "Sample", Chain: "mainnet", StartBlock: 1, Interval: config.BlockPeriod(-5)}`。显式配置为零会在启动前报错。双库 Omnichain 要求步长不超过 `2^53 - 1`。默认模式要求来源结束区块已最终确认。[采样和冷重启验证](../parity/runs/native-signed-block-intervals/RESULT.md)

`Sample` 在第 1、6 块触发，`Audit` 在第 2、4、6 块触发。第 6 块按注册顺序执行两个回调。如果第二个回调失败，重启后会一起重放这个未提交的批次。第 7、8 块均无匹配时，运行器仍会验证扫描已到达结束高度。相同配置可配合每条链各自的 RPC 缓存设置。[双链采样与恢复测试](../historical/omnichain_block_intervals_test.go)


在双库 Omnichain 中，可以只订阅静态或工厂子合约的 CALL。在来源配置中启用 `includeCallTraces` 并提供函数 ABI（使用 `config.SourceTypedContract` 时设为 `IncludeCallTraces: config.SourceSome(true)`），然后注册函数回调，例如 `config.SourceIndexingFunction{Name: "Child.record()", Fn: record}`。每条链可独立设置 `cacheRpcRequests`。关闭缓存的链需要能按已最终确认的区块哈希返回历史调用树、交易和回执。回调失败后，用相同的 `BuildID`、原数据库和新的 `OpenID` 重启即可从已提交位置继续。[双链与双后端验证](../parity/runs/native-omnichain-sparse-contract-calls/RESULT.md)

要按工厂发现的地址订阅合约日志、CALL 或账户事件，请将下面的 `children` 赋给合约或账户声明的 `Address`，然后编译配置。示例用工厂的 `Created(address indexed child)` 事件发现子地址。

```go
created := abi.Event{Type: "event", Name: "Created", Inputs: []abi.Parameter{
    {Name: "child", Type: "address", Indexed: true},
}}
children, err := config.FactoryByParameter(created, config.DynamicFactoryParameter("child"),
    config.FactoryOptions{Address: factoryAddress, StartBlock: 100, EndBlock: 199})
if err != nil {
    return err
}
```

打开运行器时同时设置 `RuntimeOptions.FactorySources = true` 和 `SourceCheckpoints = true`，并将 `Live` 留空。子地址从发现它的区块起生效，同一区块内的匹配事件也会投递。每条链独立记录发现结果。开启缓存的链会持久化子地址及其首次出现的高度。关闭缓存的链会在重启时重新读取工厂发现区间，所以节点需要保留该区间的历史日志。[发现、回滚与重启测试](../parity/runs/native-omnichain-factory/RESULT.md)

例如，工厂在区块 100 至 199 登记子合约，子合约可以监听到区块 250。在一个没有业务事件的区间恢复时，关闭缓存的链还会读取此前的创建日志，以确定哪些地址当时已登记。合约在登记高度之前发出的日志会被排除。[两条链上的纯日志工厂示例和恢复验证](../parity/runs/native-omnichain-log-factory/RESULT.md)

同一条链上的两个静态日志来源可以有不同的起止区块，端点都包含在内。下面的 Go 配置将两个合约放在 `mainnet` 上。假设两者都声明了 `Transfer` 事件，区块 150 到 199 内两者的回调都可能收到事件，区块 200 到 299 内只有 `Late:Transfer` 能收到事件。`transferABI` 是包含该事件的 `[]abi.Event`，两个地址分别指向对应合约。

```go
contracts := map[string]config.ContractDeclaration[[]abi.Event, string, any]{
    "Early": {ABI: transferABI, Chain: "mainnet", Address: earlyAddress, StartBlock: 100, EndBlock: 199},
    "Late":  {ABI: transferABI, Chain: "mainnet", Address: lateAddress, StartBlock: 150, EndBlock: 299},
}
```

也可以为两个来源设置不相交的区间。重启时，运行器分别核对各来源在其有效区间里的扫描记录。同步库中即使已经存有其他高度的同签名日志，也只会派发声明范围内的事件。[区间、缓存与重放测试](../parity/runs/native-omnichain-log-ranges/RESULT.md)

纯静态日志索引会用每个匹配回调的 ABI 检查日志。例如，合约发出的日志缺少 `uint256` 参数时，无法解码它的回调会跳过。即使一条链的剩余日志全部被跳过，只要运行器能核对所有来源已扫描到各自的结束高度，索引器仍可就绪。扫描结束高度和最后提交的业务检查点可能不同。用同一配置重启后，已提交的回调不会重复执行。[区间末尾与重启测试](../parity/runs/native-omnichain-abi-tail/RESULT.md)

#### 在不同链上使用不同的回调

双库 Omnichain 支持直接回填账户事件。给账户来源设置有限的 `startBlock` 和 `endBlock`，再注册需要的 Go 回调。例如，一个收款账户可注册下面两项。

```go
handlers := []config.SourceIndexingFunction{
    {Name: "Wallet:transaction:to", Fn: recordIncomingTransaction},
    {Name: "Wallet:transfer:to", Fn: recordIncomingTransfer},
}
```

`recordIncomingTransaction` 和 `recordIncomingTransfer` 是项目自己的 `indexing.Handler`。每条链的结束区块须在本链最终确认。启用缓存时，运行器会在同步库中核对区间覆盖、交易回执和转账 trace。最后一次回调可能早于扫描结束高度。重启时沿用原来的配置、存储和 `BuildID`，并使用新的 `OpenID`。[两条本地链的恢复验证](../parity/runs/native-omnichain-sparse-accounts/RESULT.md)

将某条链的 `cacheRpcRequests` 设为 `false` 时，运行器会直接向该链节点复核账户来源覆盖的每个区块，包括重启时需要重新核对的历史区间。节点须能按哈希返回完整区块和交易数（`eth_getBlockByHash`、`eth_getBlockTransactionCountByHash`），并提供整块或逐笔交易回执。订阅原生币转账还需要 `debug_traceBlockByHash` 的 `callTracer`。节点缺少数据时，本次扫描会返回错误，进度保留在已提交的回调组。[关闭缓存的双链验证](../parity/runs/native-omnichain-uncached-accounts/RESULT.md)

例如，若要在 `mainnet` 同时索引账户交易和合约日志，在 `base` 只索引工厂子合约的日志，可将逐块来源（`interval: 1`、`offset: 0`）和账户来源的 `chain` 都设为 `mainnet`，在两条链上分别注册合约日志来源。每个来源可以指定自己的起止高度。各来源的结束高度须在对应链最终确认。

运行器按同一跨链顺序提交两类回调。逐块链执行到结束区块。纯日志链的最后一个事件可以早于结束区块，运行器会核对两者之间的扫描记录。使用相同的配置、数据库和 `BuildID` 重启后，已提交的回调不会重复执行。[可运行的 Go 配置和恢复测试](../historical/omnichain_factory_test.go) · [双后端验证](../parity/runs/native-omnichain-mixed/RESULT.md)

可以逐链设置 RPC 缓存。下面的配置让该链在内存中处理历史事件，回调直接从节点读取链上状态。其他链可保留默认设置。关闭缓存的链仍然保存业务数据和检查点。重启时使用相同的缓存设置和存储位置。[逐块回调缓存测试](../parity/runs/native-omnichain-cache-policy/RESULT.md)

```go
cache := false
chain := config.ChainDeclaration[uint64, string]{
    ID: 1, RPC: rpcURL, CacheRPCRequests: &cache,
}
```

在纯静态日志模式下，关闭缓存的链需要 RPC 端点能够持续提供所配置区间的历史日志和区块头。处理事件之间的空区间时，运行器会再次分页调用 `eth_getLogs`，并在发布就绪状态前按来源复查完整区间。关闭缓存可省去持久化原始日志和缓存区间的空间，代价是额外的 RPC 请求。复查失败时本次运行无法就绪，已提交的回调可以在重启后接续。[无缓存扫描与重启测试](../parity/runs/native-omnichain-uncached-logs/RESULT.md)

默认多链与 Omnichain 的已确认区间都可以在 `config.BuildSourceIndexing` 的处理函数列表中注册初始化回调。例如，配置中已有名为 `Token` 的合约，下面这项会在收到首个来源事件前运行。示例中的 `account` 表需要文本列 `id`（主键）和 `value`。

```go
functions = append(functions, config.SourceIndexingFunction{
    Name: "Token:setup",
    Fn: indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
        _, err := a.Context.DB.InsertOne(ctx, "account", store.Row{
            "id": fmt.Sprintf("initial-%v", a.Context.Chain["id"]), "value": "ready",
        }, store.Conflict{})
        return err
    }),
})
```

对每条参与链，`setup` 使用该合约在链上配置的 `startBlock` 作为默认 RPC 读取高度，省略时为 0。只用于初始化的合约也可以选择晚于事件区间的高度，但该高度必须已经在本链及跨链的最终确认范围内。所有链的初始化写入和初始 checkpoint 一起提交。若任一回调失败，使用相同配置、存储和 `BuildID`，换一个新的 `OpenID` 重试，会重新执行整组初始化。若初始化已提交，重启会继续索引事件，已提交的初始化只执行一次。[PostgreSQL 与 PGlite 回滚和重启测试](../parity/runs/native-omnichain-setup/RESULT.md)

要同时处理账户和合约调用，可在同一条链注册相应的账户与合约回调。如果还需要按区块更新业务表，可添加区块来源，并注册其 `名称:block` 回调。静态账户可注册 `Wallet:transaction:from`、`Wallet:transaction:to`、`Wallet:transfer:from` 和 `Wallet:transfer:to`。对静态合约启用 `includeCallTraces`，再按 ABI 注册函数回调，例如 `Worker.record()`。需要读取回执时，在相应来源配置中启用 `includeTransactionReceipts`。同一笔有金额的合约调用可同时触发交易、函数和转账回调，最后执行该块的区块回调。[两条 Anvil 链上的运行与重启用例](../historical/omnichain_account_events_test.go)

若索引进程在已确认区间的区块或静态日志回调中突然退出，用原来的业务库和同步库、同一份来源配置和相同的 `BuildID` 重新打开，并为这次打开分配新的 `OpenID`。运行器从已提交的跨链回调组继续。若进程在运行器进入就绪状态后退出，已经完成的回调不会再次执行。PostgreSQL 使用原来的数据库及命名空间，PGlite 使用原来的两个目录。[应用进程退出验证](../parity/runs/native-omnichain-app-recovery/RESULT.md)

若数据库引擎在静态日志回调里退出，先关闭失败的运行器。PostgreSQL 使用原有数据卷重启服务。PGlite 重新打开原有业务和同步目录。沿用同一来源配置与 `BuildID`，用新的 `OpenID` 启动。已提交的跨链事件组会保留，中断的事务会回滚，其回调在恢复时重新执行。带逐块回调和纯日志这两种已确认区间模式都覆盖了这个场景。[引擎中断与恢复测试](../parity/runs/native-omnichain-engine-recovery/RESULT.md)

双库 Omnichain 会把所有链的 `setup` 业务写入与初始检查点一起提交。若数据库引擎在初始化期间退出，先关闭失败的运行器。恢复原 PostgreSQL 数据目录，或重新打开原有的两个 PGlite 目录，保留相同的配置、业务命名空间与 `BuildID`，并使用新的 `OpenID`。事务提交前中断时，两条链的初始化回调会一起重跑。事务已提交时，回填从首个尚未处理的事件继续。[初始化事务与恢复测试](../parity/runs/native-omnichain-setup-engine/RESULT.md)

### 在主机重启前后核对双链恢复

这个验收用例使用两个本地 Anvil 节点，让两条链同时分叉。当第二个替换日志已写入业务事务、尚未提交时，写入器向标准输出打印 `PONDER_POWER_HELD` 并等待。中断由独立观察机记录。要测试真实掉电，写入进程、数据库和待验收的持久卷须位于本次实验用的物理主机上。保存观察机上的输出和对应的电源控制器记录。

从同一份仓库检出编译前后两次运行共用的程序。使用 Linux、Go 1.25 和 PATH 上的 Anvil 1.8.5。测试 PGlite 时，先在仓库根目录执行 `npm install --no-save --package-lock=false @electric-sql/pglite@0.2.13` 安装 Node.js 驱动。下例中 `/mnt/ponder-trials` 是已存在的测试卷目录。记录生成的路径，重启后沿用它。

```sh
go test -c -tags='simulation hostrecovery' -o ./power-recovery.test ./historical
trial_id=$(openssl rand -hex 8)
export PONDER_POWER_ROOT="/mnt/ponder-trials/ponder-power-$trial_id"
export PONDER_POWER_BACKEND=pglite
PONDER_POWER_PHASE=hold ./power-recovery.test -test.v -test.run='^TestFactoryLogHostRecovery$'
```

实验目录由写入器独占创建，PGlite 的业务库和同步库分别位于其中的 `business` 和 `sync`。验证 PostgreSQL 时，另取新的试验编号，设置 `PONDER_POWER_BACKEND=postgres`，在测试集群创建名为 `ponder_power_$trial_id` 的专用数据库，用 `PONDER_TEST_POSTGRES` 指定连接串。写入器会检查实际事务的 `fsync` 和 `synchronous_commit` 均为 `on`。

观察机收到 `PONDER_POWER_HELD` 后，记下其后的完整值，在五分钟的用例时限内实施计划好的中断。恢复同一数据卷和数据库后，设置原来的环境变量，在仓库目录启动验证程序。把下面的占位内容换成观察机记录的值。

```sh
export PONDER_POWER_WITNESS='<试验编号/数据库类型/写入时的内核启动编号>'
PONDER_POWER_PHASE=verify ./power-recovery.test -test.v -test.run='^TestFactoryLogHostRecovery$'
```

`verify` 核对持久卷上的试验标记与观察记录，并要求主机启动编号已改变。供电中断的依据是观察机的电源记录。演练进程中断时，PostgreSQL 用例立即停止专用实例和写入器，再从原数据目录启动数据库。PGlite 用例同时结束写入器及其业务、同步引擎进程。用 `PONDER_POWER_PHASE=rehearse` 启动验证。恢复程序会先用独立连接读取上次提交的业务行、两条链的检查点、块哈希和父哈希，再打开写入器。第一次打开应回到共同安全点，按顺序重放五条日志。第二次打开应执行零次回调。成功恢复会推进原库，所以每次独立实验都要使用新编号。[恢复断言](../historical/omnichain_factory_log_engine_test.go) · [跨进程用例](../historical/factory_log_power_test.go)

### 双库 Isolated 按链回填

需要将业务数据与同步缓存分开保存，并让各链独立维护记录时，在 Go 来源配置里将 `ordering` 设为 `string(schema.Isolated)`（配置值为 `experimental_isolated`）。为每个来源指定有限的结束高度。每张链上业务表都要把整数列 `chain_id`（Go 属性 `chainId`）放入主键。例如，两个网络可各自保存同一高度的记录。

```go
seen := schema.Table{
    Name: "seen", PrimaryKey: []string{"chain_id", "height"},
    Columns: []schema.Column{
        {Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true},
        {Name: "height", Type: "bigint", NotNull: true},
    },
}
opts.Historical.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{seen}}
opts.Historical.Owned.Storage.Ordering = schema.Isolated
opts.Live = nil
```

用 `config.BuildRuntimeSourceIndexing` 注册 `indexing.Handler`，将编译结果赋给 `opts.Historical.Build`。准备好业务和同步存储、`BuildID` 与 `OpenID` 后，用 `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` 打开并调用 `Run`。启动时需要连通所有参与链，各来源的结束区块必须已在本链最终确认。每条链可从区块 0 开始，无需对齐各链的区块高度或时间戳。

回调通过 `a.Context.DB` 写入本链的 `chainId`。每个区块的业务变更与该链的安全进度一起提交。若回调失败，本次运行返回错误。关闭后沿用两个存储位置、配置和 `BuildID`，换一个新的 `OpenID` 即可继续。各链已成功提交的回调都会保留。如需处理尚未最终确认的区块，可启用实时轮询。[双库 Isolated 实时追块](#双库-isolated-实时追块) · [完整的双链 Go 示例和恢复断言](../historical/isolated_finalized_test.go) · [运行模式矩阵](RUNTIME_SUPPORT.md)

要在回填前为各链写入初始业务数据，请在 Go 配置里声明合约（例如 `Token`），并通过 `config.BuildSourceIndexing` 注册 `Token:setup`。合约的逐链 `startBlock` 决定该链初始化时的默认 RPC 读取高度，省略时从 0 读取。该高度必须已在本链最终确认。下面的回调适用于上方的 `seen` 表。

```go
initToken := config.SourceIndexingFunction{
    Name: "Token:setup",
    Fn: indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
        _, err := a.Context.DB.InsertOne(ctx, "seen", store.Row{
            "chainId": a.Context.Chain["id"], "height": 0,
        }, store.Conflict{})
        return err
    }),
}
```

每条链的全部初始化回调与该链的初始检查点在同一笔业务事务中提交。只订阅事件的链也会记录自己的初始检查点。某条链的初始化失败时，运行器仍会尝试其余链，然后返回错误。用原存储与 `BuildID`、新的 `OpenID` 重启，仅重试尚未提交的链。所有链完成初始化后才开始投递区块和事件。[三链初始化与重启测试](../historical/isolated_setup_test.go)

### 双库 Isolated 实时追块

来源配置使用 `"ordering": "experimental_isolated"`，业务表继续用 `chain_id` 作为主键的一部分。在上一节的 `historical.RuntimeOptions` 上启用轮询，再打开运行器。需要一直运行时省略来源的 `endBlock`。各链均设置了结束高度时，运行器可追到该高度后退出。

```go
opts.Live = &historical.RuntimeLiveOptions{PollingInterval: time.Second}
runner, err := historical.OpenRuntimePostgres(ctx, opts)
if err != nil {
    return err
}
defer runner.Close(context.Background())
_, err = runner.Run(ctx)
return err
```

PGlite 可使用 `historical.OpenRuntimePGlite`。双库 Isolated 实时部署的存储格式为 `managed-live-isolated-continuous-v1`。首次启用时，请选择新的业务和同步命名空间或两个新的数据目录。重启同一实时部署时，沿用其存储位置和 `BuildID`，并分配新的 `OpenID`。

运行中若 A 链分叉，回滚和重放只涉及 A 链的孤块。B 链可以独立推进安全检查点。整个进程重启时，各链从自己的安全检查点恢复，其后的未确认回调可能再次执行。业务库或同步库进程退出后，沿用两个存储位置和 `BuildID`，为新运行器分配新的 `OpenID`。将需要随区块回滚的状态写入回调的业务事务。[工厂子合约分叉、中断与两次重启](../parity/runs/native-isolated-mixed-engine/RESULT.md) · [分叉与重启测试](../historical/isolated_live_test.go)

进入实时阶段后，如果 A 链的节点持续返回 HTTP 503，或能返回最新高度却无法读取缺失的区块或区块日志，整个部署的 `Ready` 变为 false。B 链仍会执行回调并提交业务数据和检查点。运行器按 `Live.RetryInterval` 从 A 链的已提交位置重试下一步取数，默认间隔为一秒。使用 `Live.OnProgress` 时，`fetch-retry` 通知的 `ChainID` 标识故障链。取数成功后，A 链恢复索引。如果节点换了分支，运行器会撤销 A 链的孤块，再执行替换分支的回调。各链达到可服务条件后，整个部署恢复就绪。[持续 503 与恢复](../parity/runs/native-isolated-rpc-outage/RESULT.md) · [缺失区块和日志故障](../parity/runs/native-isolated-partial-rpc/RESULT.md)

**首次启动时节点离线。** 使用固定或省略的区块边界。若链 A 返回 HTTP 503，链 B 可以完成自己的 `setup`、处理区块并提交。此时 A 没有业务检查点，部署保持未就绪。如果所有参与链都离线，运行器会等待节点恢复。A 首次取得最终确认区块后，会核验自己的起始区块、提交初始化，并按来源配置追块。起始区块包含第 0 块时也会执行对应回调。[双库首启、分叉与冷重启验收](../parity/runs/native-isolated-deferred-bootstrap/RESULT.md)

**冷重启时节点离线。** 沿用业务库、同步库、命名空间和 `BuildID`，分配新的 `OpenID`。运行器先核验两库的恢复记录。已经提交的 `setup` 会保留。某链的初始化曾回滚时，节点在线即可重试，节点暂时离线则延迟到重新连接。其他链可以继续提交。[部分初始化与恢复测试](../historical/isolated_live_outage_test.go)

已提交检查点的离线链恢复响应后，运行器从节点重新取得最终确认区块，沿父区块哈希核对到安全检查点。核验成功后才允许该链重放回调。如果已确认的区块发生变化，运行器停止并返回错误。部署在各链追平前保持未就绪。节点响应超时取决于项目的 RPC 超时和重试配置。若省略 `RuntimeOptions.Live` 执行已确认的有限区间回填，每次打开时都需要所有参与链在线。[两种数据库的冷重启和分叉测试](../parity/runs/native-isolated-offline-reopen/RESULT.md)


### 检查 Base 节点能否返回历史日志

把 `PONDER_RPC_URL_8453` 设为自己的 Base 节点地址，在 Bash 中运行下面的命令。它请求第 26,500,540 块的 Uniswap V4 Swap 日志，并核对其中一条的交易哈希、区块哈希和日志序号。节点能返回这条记录时，`jq` 会打印 `true` 并以状态码 0 退出。

```bash
set -o pipefail
curl --fail-with-body -sS --max-time 25 "$PONDER_RPC_URL_8453" --json '{
  "jsonrpc": "2.0", "id": 1, "method": "eth_getLogs",
  "params": [{
    "fromBlock": "0x1945dbc", "toBlock": "0x1945dbc",
    "address": "0x498581ff718922c3f8e6a244956af099b2652b2b",
    "topics": ["0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f"]
  }]
}' | jq -e 'any(.result[];
  .transactionHash == "0x9a5735e171d9fe522db667abd43b15cb5c2fa23a7e9c2bf9511095304b6d5094"
  and .blockHash == "0x9dcd76594fd20e698a8876d6341b0e451b5809a1247189c30c1fc244e6bbb194"
  and .logIndex == "0x1b")'
```

选择回填节点时，可用同样的方法检查自己计划索引的高度。此次实测中，两个公开 Base 节点都返回了正确的链 ID 和区块头，但这笔交易的回执为 `null`，上述单区块检查也返回了 `false`。两个归档来源在第 26,500,000–26,500,999 块逐字段核对了 602 条匹配日志。[归档数据与节点结果](../parity/runs/native-benchmark-input-coverage/RESULT.md#base-historical-node-control)

使用自动日志分页时，Go 客户端能读取 dRPC 和 Tatum 在 Base 上返回的区块数量上限。例如网关给出 100 个区块的上限时，256 个连续区块将分成 100、100、56 三页。同一个客户端后续查询会复用这个上限。显式设置固定分页大小时，客户端按配置请求。[分页回归用例](../rpc/provider_errors_test.go)

### 为同一条链配置多个 RPC 节点

在 Go 配置中将同一条链的 RPC 地址放入 `config.Chain.RPC`。下面的 `firstURL` 和 `secondURL` 指向链 ID 均为 101、创世区块相同的两个节点。

```go
chain := config.Chain{
    Name: "A",
    ID:   101,
    RPC:  []string{firstURL, secondURL},
}
```

原生客户端会在这些地址之间分配请求，遇到临时错误会重试。若一条链的两个节点分别返回 HTTP 503 和 429，`/ready` 返回 503，已提交的业务数据和进度保留。若恢复的节点返回重组窗口内的新分支，索引器会找到共同祖先，撤销旧分支发现的工厂子地址，再按新分支处理日志、合约 CALL、交易和转账。

- 使用 Isolated 时，重组只影响发生分叉的链。其他链保留已提交的数据和进度，已处理的回调不会重复触发。
- 使用默认多链或 Omnichain 时，运行器会重新执行受影响的跨链回调。例如链 B 的日志处理函数读取了链 A 的数值，链 A 分叉后，链 B 的处理函数会在重放时读到更新后的数值。

完成重放后可以重启应用，沿用相同配置和数据库即可续接已提交的进度。原节点同步到新分支后也可以重新接手。[混合来源与双后端验证](../parity/runs/native-mixed-source-reorg/RESULT.md) · [原节点恢复测试](../parity/runs/native-rpc-pool-reorg/RESULT.md)

## 按全局顺序索引多条链

要让多条链的回调共同维护一张表，例如所有链的总余额，创建存储和运行器时都使用 `schema.Omnichain`。沿用独立多链示例中的 `cfg.Chains`、事件来源和处理函数，即可把运行器交给同一个 HTTP 应用。

```go
db, err := store.New(ctx, backend, model, namespace, schema.Omnichain)
if err != nil {
    return err
}
cfg.Ordering = schema.Omnichain
worker, err := runtime.NewIndexer(cfg, db, handlers)
if err != nil {
    return err
}
```

运行器按区块时间、链 ID、区块高度和区块内事件位置排序。只有各参与链的进度足以确定顺序，才会执行对应回调。某条链的 RPC 暂时不可用时，各链等待它恢复；网络较慢的链也会限制整体进度。所有来源都设置 `EndBlock` 的链抵达最终确认高度后，会释放对其他链排序进度的限制。所有链都完成后，查询服务继续提供数据。

每次回调的数据库写入与事件检查点一起提交。重组会从共同祖先撤销共享状态中受影响的写入，再按规范链重放。超出已确认边界的重组会停止运行，需要使用新命名空间重新索引。需要关闭 RPC 缓存时，使用 `runtime.NewIndexerWithOptions(cfg, db, handlers, runtime.Options{DisableCache: true})`。[跨链排序和恢复实测](../parity/runs/native-ordered-indexing/RESULT.md)

## 使用本地 PGlite

准备好 Go、C 编译器、Node.js 和 npm。以下命令在新目录中生成索引器。先按上文设置 `PONDER_LOCAL_RPC_URL` 和 `PONDER_LOCAL_CONTRACT`，指向链 ID 为 1 的本地 Anvil 及其 ERC-20 合约。

```sh
ponder init local-indexer
cd local-indexer
go mod tidy
npm install
env -u PONDER_LOCAL_DATABASE_URL -u DATABASE_PRIVATE_URL -u DATABASE_URL -u PONDER_PGLITE_DIR \
  ponder start --schema ponder_go_token
```

生成的 `package.json` 固定了 PGlite 0.2.13。Go 进程在同一应用中提供索引和 HTTP 查询。数据默认写入项目的 `.ponder/pglite`。重启时使用同一目录和 schema 即可恢复已提交进度。开发时改用 `ponder dev --schema ponder_go_token`，CLI 会显示实际使用的开发 schema。应用运行期间可按前文的 `/status` 和 `/sql/db` 示例查询。

PGlite 每个实例有一个 SQL 连接。一个事务占用连接时，排队的 `Query`、`Exec`、`Begin` 和 `store.Listen` 会在各自的 Go `context` 取消或超时时返回，调用方可用 `errors.Is` 判断 `context.Canceled` 或 `context.DeadlineExceeded`。排队请求的取消不影响占用连接的事务。同一事务内并发提交的语句逐条发送，等待中的语句也可取消。

驱动在参数编码完成后、写入引擎前会再次检查取消状态。如果显式事务的 `Query` 或 `Exec` 已经发出、调用方还在等待结果，取消该语句的上下文会让调用返回 `context.Canceled` 或 `context.DeadlineExceeded`。后台接收这条语句的结果，随后回滚整笔事务，包括此前成功的写入。此时用新的上下文调用 `Commit` 仍会收到原取消错误。需要确认清理完成时可调用 `Rollback`。如果引擎无法确认回滚，驱动会关闭这条 SQL 通道。[事务取消和连接复用测试](../parity/runs/native-pglite-submitted-cancel/RESULT.md)

通过 `QueryReadOnlyInNamespace` 发出的只读查询可以在取消后直接返回。对 PGlite 0.2.13，后台 SQL 仍会继续计算，期间其他请求要等连接可用。直接在 `Backend` 上执行的自动提交 SQL 会返回引擎的实际结果。调用 `Transaction.Commit` 时若上下文已取消，驱动会回滚。提交命令发出后则以数据库返回的结果为准。[PGlite 信号实现](https://github.com/electric-sql/pglite/blob/c747bcffca8e67cdc4baf1fd7fd6034c1473804a/patches/postgresql-wasm-16.4/src-backend-storage-ipc-signalfuncs.c.diff) · [驱动实现](../store/backend.go)

如果需要数据库在时限到达时中止 CPU 密集语句，可以使用 PostgreSQL 的 `statement_timeout`。在一次对 300 万个整数求和并写入结果的测试中，PostgreSQL 14.24 在 25 毫秒时返回 `57014`。Go 和上游的 PGlite 0.2.13 都能读回同一个超时设置，但这条写入仍执行完毕。两端在显式回滚到保存点后都只保留了原先的数据。[超时配置](#限制-postgresql-语句执行时间) · [测试 SQL 与结果](../parity/runs/native-engine-timeout/RESULT.md)

生成项目优先使用 `PONDER_LOCAL_DATABASE_URL` 指定的 PostgreSQL，其次使用 `PONDER_PGLITE_DIR` 指定的目录。两者均未设置时，依次检查 `DATABASE_PRIVATE_URL`、`DATABASE_URL`，最后使用默认 PGlite 目录。相对路径从 Go 项目目录解析。需要稳定的视图名称时，`start --views-schema` 会在首次追上链头后发布视图。独立的 `ponder serve` 使用 PostgreSQL。[上游独立查询范围](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/bin/commands/serve.ts#L102-L109)

按 Ctrl+C 停止索引器后，在安装驱动的项目目录中管理本地部署。将下面的 schema 名替换为你的实际部署名称。

```sh
ponder db list --pglite-dir .ponder/pglite
ponder db create-views --pglite-dir .ponder/pglite --schema ponder_go_token --views-schema token_live
ponder db prune --pglite-dir .ponder/pglite --schema ponder_go_old
```

`--pglite-dir` 读取已经由本版 Go 后端打开过的 PGlite 目录。`prune` 会删除指定部署的业务数据和配对的同步数据；正在发布的部署返回 `published`。目录正由 Go 引擎占用时，管理命令会报错。路径不存在时会报错且保留原状。[索引、重开与目录管理实测](../parity/runs/native-local-pglite/RESULT.md)

## 发布查询视图与清理部署

以下命令使用 PostgreSQL。先在索引项目中用当前版本打开部署，让框架登记业务表和配对的同步 schema。下面用 `ponder_go_blue`、`ponder_go_green` 表示两次部署，`indexer_api` 是查询方固定使用的专用 schema。

```sh
ponder db list --database-url "$PONDER_LOCAL_DATABASE_URL"
ponder db create-views --database-url "$PONDER_LOCAL_DATABASE_URL" --schema ponder_go_blue --views-schema indexer_api
```

查询方可以从 `indexer_api` 读取业务表、已声明的视图以及 `_ponder_checkpoint`。等新部署追上进度，再运行同一条命令把 `--schema` 改为 `ponder_go_green`，即可在一个事务中切换所有查询视图。外部查询依赖旧列类型时，数据库会拒绝不兼容的切换，原视图和数据继续可用。发布目标应使用新的专用 schema，或此前由该命令或生命周期管理器创建的视图 schema。

也可以在启动新部署时指定同一个稳定视图命名空间，让 Go 项目在首次追上链头后自动切换。

```sh
./bin/ponder start --root ./examples/erc20 --schema ponder_go_green --views-schema indexer_api --port 42071
```

新部署回填期间，`indexer_api` 继续返回旧部署的数据，新进程的 `/ready` 返回 503。追上链头并提交视图切换事务后，`/ready` 返回 200。监听稳定视图的 SQL/SSE 查询会重新读取已提交的结果，已有数据可以立即展示。若数据库拒绝切换，新进程返回错误，原视图仍指向旧部署。同一进程只自动发布一次，短暂落后后再次追平会保留此后手动指定的部署。自行编写 Go 入口时，可在调用 `runtime.LaunchApplication` 前用 `runtime.PublishViewsOnReady` 包装索引器。[实测记录](../parity/runs/native-ready-view-publication/RESULT.md)

停掉旧索引器、关闭其数据库连接，然后清理旧部署。该操作会删除登记的业务数据、撤销日志、checkpoint 和配对的同步数据。

```sh
ponder db prune --database-url "$PONDER_LOCAL_DATABASE_URL" --schema ponder_go_blue
```

返回的 JSON 数组逐项给出 schema 和处理结果。`pruned` 表示已清理，`active` 表示仍有索引器连接或有效租约，`busy` 表示另一个操作正在使用该部署。`published` 表示仍在为查询视图提供数据，`unregistered` 表示缺少当前部署登记，`absent` 表示已不存在。外部依赖或其他未登记对象会让该部署的清理事务回滚。数据库级的独立 RPC 缓存会保留。

省略 `--schema` 会检查连接所指数据库中的所有候选部署，每个部署单独提交。命令遇错时会输出已经处理的结果；再次运行可以继续。使用独立双库运行器的部署有自己的存储所有权和恢复流程。

## PostgreSQL 写入与部署管理账号

原生 Go 项目可以由两个 PostgreSQL 登录账号运行。部署管理账号创建并拥有业务、同步和缓存 schema，负责发布视图和清理旧部署。写入账号重开已准备好的部署，处理回调、提交 checkpoint 和撤销重组。独立查询服务还可以使用单独的只读账号。[只读查询验证](../parity/runs/native-standalone-serve/RESULT.md)

下面以**新的专用数据库** `indexer` 为例，登录角色 `deploy_manager` 和 `index_writer` 已由管理员创建。两者都使用普通登录权限。先连接 `indexer`，由数据库管理员设置该库的初始权限。

```sql
REVOKE ALL ON DATABASE indexer FROM PUBLIC;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT CONNECT, CREATE ON DATABASE indexer TO deploy_manager;
GRANT CONNECT ON DATABASE indexer TO index_writer;
```

1. 用 `deploy_manager` 的连接设置 `PONDER_LOCAL_DATABASE_URL`，运行 `ponder start --schema ponder_go_live`。设置 RPC 和合约地址的方法见前文。首次启动会创建业务对象、通知触发器和原生 RPC 缓存。在 `/ready` 返回 200 后停止进程。自定义 Go 入口也可调用 `store.New`、`EnableQueryNotifications` 和 `EnableProtocolCache` 完成准备。
2. 以 `deploy_manager` 登录，为新部署执行下方链接里的 SQL，例如 `psql "$MANAGER_URL" -X -v ON_ERROR_STOP=1 -f docs/examples/postgres-writer.sql`。示例适用于 ERC-20 项目的 `account` 表。使用其他部署名称或业务表时，替换 SQL 中的名称，并给回调实际读写的业务表授予对应权限。默认多链模式在回放时还会写入 `multichain_replay` 元数据；脚本用 PostgreSQL 行级安全策略将元数据写入限于这一行。[部署写入授权 SQL](examples/postgres-writer.sql)
3. 使用下列命令切换到写入账号。`PONDER_DATABASE_MODE=existing` 让 `ponder init` 生成的 Go 入口校验并打开指定部署。首次创建仍使用默认的 `create` 模式。自定义 Go 入口可直接调用 `store.OpenExisting`。

```sh
PONDER_LOCAL_DATABASE_URL="$WRITER_URL" PONDER_DATABASE_MODE=existing \
  ponder start --schema ponder_go_live
```

视图发布由 `deploy_manager` 运行 `ponder db create-views`，写入进程使用普通的 `start`。部署和首次发布所需的 schema 均已创建后，管理员可执行 `REVOKE CREATE ON DATABASE indexer FROM deploy_manager`。该账号仍能把已有视图切换到已准备好的下一部署，或清理已停用、未发布的旧部署。要创建新的部署或新的视图 schema，再授予数据库级 `CREATE`。

测试使用独立登录账号和真实 Anvil 交易，覆盖 ERC-20 回调、重启后的重组、跨链回放标记、发布切换和定向清理。双库运行器的授权步骤见下一节。[受限账号验证](../parity/runs/native-deployment-roles/RESULT.md)

### 双库 PostgreSQL 的写入与管理权限

`historical.OpenRuntimePostgres` 通过同一个登录账号建立业务和同步连接池。业务端重启或进入就绪状态时会重建本部署的索引、触发器和通知函数，因此写入账号保留业务表及这些对象的所有权。同步端会在两个存储都已初始化并绑定后核对台账、标记和缓存结构，然后用数据权限重开。管理账号可以回收 schema 的所有权，控制谁能使用或修改缓存。[运行时验证](../parity/runs/native-managed-postgres-roles/RESULT.md)

以下配置适用于专用数据库 `indexer`。示例使用管理登录账号 `deploy_manager`、本部署专用的写入登录账号 `index_writer` 和持有缓存对象的角色 `index_cache_owner`。两个登录账号均为普通账号，管理账号使用 `INHERIT`。在新的专用数据库中，以数据库管理员身份执行以下准备。

```sql
CREATE ROLE index_cache_owner NOLOGIN;
GRANT index_writer, index_cache_owner TO deploy_manager;
REVOKE ALL ON DATABASE indexer FROM PUBLIC;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
GRANT CONNECT, CREATE ON DATABASE indexer TO deploy_manager;
GRANT CONNECT, CREATE, TEMPORARY ON DATABASE indexer TO index_writer;
```

1. **准备部署。** 由部署人员使用 `index_writer` 的凭据首次打开项目，以便新业务对象从一开始就属于该账号。使用示例的 `--schema ponder_go_blocks` 和同步根 `ponder_go_blocks_cache`。若需要发布视图，首次启动前设 `DATABASE_VIEWS_SCHEMA=ponder_go_blocks_views`，等 `/ready` 返回 200 后停止进程并关闭连接。对未配置发布视图的自定义入口，调用 `OpenRuntimePostgres` 后直接 `Close` 即可先准备两库，业务回调可以等交接后再执行。[示例启动命令](#用-cli-启动独立存储的多链索引器)
2. **移交权限。** 在写入进程已停止时，由数据库管理员执行 `REVOKE CREATE ON DATABASE indexer FROM index_writer`。再由管理账号执行下方 SQL 脚本。它在一个事务内移交当前版本的缓存表、函数和命名空间，只允许写入账号向台账追加记录、更新头记录的序号和哈希，并读写同步所需的缓存数据。业务 schema 和配置的发布视图 schema 保留对象创建权限，业务镜像和缓存 schema 只授予使用权限。部署名称不同的项目需要同步替换脚本中列出的 schema 名称。[双库授权 SQL](examples/postgres-managed-writer.sql)
3. **使用受限账号启动。** 继续使用相同的 `BuildID`、业务和同步命名空间，保持 `DATABASE_PRIVATE_URL` 指向 `index_writer`，按原命令启动。事务内的通知需要数据库级 `TEMPORARY`。本次部署交接完成后，数据库管理员也可以撤销 `deploy_manager` 的数据库级 `CREATE`。管理账号仍可维护已有 schema 的授权。

从仓库根目录执行交接脚本。

```sh
psql "$MANAGER_URL" -X -v ON_ERROR_STOP=1 -f docs/examples/postgres-managed-writer.sql
```

写入账号可以修改其拥有的业务表及触发器，运维时应把它作为该部署的可信账号。上述配置保留了数据库级、命名空间级和同步台账的权限边界。缺少台账读取权限会在恢复应用回调之前返回 PostgreSQL 的 `42501`。修复授权后可以使用新的 `OpenID` 重开原部署。

## 独立业务库与同步库的中断恢复

使用 `historical.OpenRuntimePostgres` 或 `historical.OpenRuntimePGlite` 的默认多链持续索引器发生中断时，保留原业务库、同步库和 `BuildID`。PostgreSQL 恢复原数据库实例后使用原命名空间，PGlite 重新打开原来的两个目录。为新运行实例设置新的 `OpenID`，调用 `Run`，并用 `Ready` 检查是否已完成重放。业务库已经提交重组回滚、而同步库尚未确认时，运行器会核对并完成这次操作。[恢复测试](../parity/runs/native-coordinated-engine-recovery/RESULT.md)

默认多链把各链的 `setup` 写入和起始检查点一起提交。若 Go 进程在第二条链的 `setup` 中退出，重启时两条链都会重新执行 `setup`，此时没有已提交的业务批次，`RuntimeResult.Recovered` 为 `false`。若进程在事务提交后、首个区块回调前退出，重启会保留初始化数据，直接处理首批区块。两种情况下都可用 `Ready` 判断何时对外提供查询。[提交前后的冷启动实测](../parity/runs/native-multichain-setup-exit/RESULT.md)

双库 Isolated 在一条链分叉时也能从应用异常退出中恢复。保留两个存储与原 `BuildID`，用新的 `OpenID` 重开同一部署并运行到就绪。运行器会核对同步库的重组记录和业务库的提交结果。健康链从自己的安全检查点继续；已确认的回调和已提交的 `setup` 无需手动重跑。[三个中断时机与两次重启](../parity/runs/native-isolated-app-exit/RESULT.md)

双库 Omnichain 实时追块时，如果数据库在分叉重放期间退出，先关闭出错的运行器。恢复 PostgreSQL 实例或两个 PGlite 目录后，保留原来的业务库、同步库、命名空间和 `BuildID`，用新的 `OpenID` 打开运行器并调用 `Run`。运行器会从已保存的检查点按全局顺序重放受影响的回调，包括另一条链上已执行过的 CALL。工厂在新分支发现的子合约及其交易回执也会随同步缓存恢复。在 `ready, err := runner.Ready(ctx)` 返回 `true, nil` 后对外提供查询。[两条链的中断与重启实测](../parity/runs/native-omnichain-mixed-engine/RESULT.md)

双库 Omnichain 完成已确认区块的回填后，运行器会在业务库的同一笔事务里建立查询索引并记录就绪状态。如果业务库在提交前停止，两条链已提交的数据和检查点仍然保留。若仅 PGlite 同步库停止，业务库可能已经提交就绪记录，但运行器的 `Ready()` 会返回 `false`。恢复两个存储后，保留原部署配置并使用新的 `OpenID` 重开。等新运行器的 `Ready()` 返回 `true` 后再对外报告就绪。[就绪事务中断实测](../parity/runs/native-omnichain-activation-engine/RESULT.md)

仅监听日志时，最后一条日志和扫描终点可能相隔很多块。就绪事务会把扫描过的区块头分页、扫描终点和就绪记录一起写入业务库。业务库在写入第一页后或在提交前停止时，重启会从已提交的事件检查点复核剩余区间，再发布就绪状态。应用应使用运行器的 `Ready()` 判断能否提供服务。若仅 PGlite 同步库停止，即使业务库已经保存完整分页，也需恢复两个库才能就绪。[两条链的分页恢复实测](../parity/runs/native-omnichain-scan-activation/RESULT.md)

尚未最终确认的区块可能再次触发回调。需要随重组撤销的业务状态应通过回调的数据库事务写入。重复投递到外部系统的处理由应用负责。

### 复现双库 Omnichain 日志回调中断

仅监听合约日志的双链作业可以从两组不同的持久化状态恢复。两条链都有日志时，测试让写入进程在第 27 个回调中退出。重新打开磁盘 PGlite 后，业务行保留先前已提交的 24 个回调。另一条链没有匹配日志时，进程在第 11 个回调中退出，业务行保留 8 个。两种情况下，第一次重启都重放最后一组 8 个回调，第二次重启均无需再执行回调。

测试需要 Go、Node.js 和 PGlite 0.2.13。在新的仓库检出目录中，可执行 `npm install --no-save --package-lock=false @electric-sql/pglite@0.2.13` 安装驱动。随后在仓库根目录运行以下命令，临时目录会保存业务库、同步库和子进程记录。每个场景也会在写入器提交激活事务后退出一次，以核对冷启动时的完整业务行。[参考数据和恢复断言](../parity/runs/native-pglite-logonly-exit/RESULT.md)

```sh
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -count=1 -timeout=40m -run '^TestRuntimeOmnichainLogOnlyApplicationExit$/^pglite$/^(default_late_failure|empty_chain_failure)$' ./historical
```

### 复现稀疏日志在回填中断后的恢复

这个用例为两条链各提供 13,000 个区块，只有高度 1 和 12,020 有匹配日志。两种事件查询批大小都会让进程在第 27 个回调退出。批大小为 6 时，高度 1 的 16 条写入已经提交，重启后补上余下 16 条。批大小为 12,000 时，全部 32 条写入属于同一批，重启会重放整批。测试在恢复前逐项核对两条链的 safe、latest 和 finalized 检查点，再检查重放顺序及全部 32 行。

在仓库根目录运行以下命令，使用上一节安装的磁盘 PGlite 驱动。用例还会在激活事务提交后终止进程，重启会核对全部 32 行和两条链的结束位置。[区块和回调的预期顺序](../parity/runs/omnichain-long-sparse-v17/RESULT.md#sparse-application-exits-on-both-databases)

```sh
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -count=1 -timeout=1h -run '^TestRuntimeOmnichainSparseApplicationExit$/^pglite$' ./historical
```

也可以单独运行激活提交后的竞态检查。这个命令会创建新的数据库目录并核对冷启动时的行和检查点。

```sh
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -race -count=1 -timeout=30m -run '^TestRuntimeOmnichainSparseApplicationExit$/^pglite$/^12000$/^activated$' ./historical
```

## 常见问题

| 现象 | 检查方法 |
| --- | --- |
| 启动时要求设置 `PONDER_LOCAL_…` | 索引时需要 RPC URL 和合约地址。使用 PostgreSQL 时再提供数据库 URL；本地 PGlite 需要先安装其驱动。独立 `serve` 使用 PostgreSQL URL 和已有部署。 |
| SQL 返回空数组 | 对照 `deploy.json` 里的 `deployedTo`、当前 Anvil 地址和 `/status`。确认索引已读到部署区块，且请求的是启动日志中的 HTTP 地址。 |
| 打开已有命名空间失败 | 检查是否复用了不同 schema 定义、旧存储格式或由其他应用创建的命名空间。保留原库，在新的命名空间重新索引。 |

## 复现三链 WETH 历史对账

`feature-multichain` 模拟应用用地址作为 `account` 表的主键，同一地址在不同链上的 WETH 存款会累加。固定的三段历史数据随仓库提供。将 `PONDER_TEST_POSTGRES` 指向专用测试库，并按本指南配置 PGlite 后，在仓库根目录运行以下命令。Go 的回放使用本地归档，不需要公网 RPC。

```sh
go test -tags simulation -count=1 -timeout=1h -v -run '^TestSimulationFeatureMultichain$' ./runtime
```

测试在 PostgreSQL 和 PGlite 上分别创建业务表，检查三条链交付的事件数、全局顺序和全部地址的余额。参考表由固定上游版本的 WETH 回调生成。种子、归档来源、复算参考表和更新历史数据的命令见[验收记录](../parity/runs/native-seeded-multichain/RESULT.md)。

要检查三链实时追块期间中断后的结果，执行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -timeout=1h -v -run '^TestSimulationFeatureMultichainLiveRestart$' ./runtime
```

测试先让 Ethereum 和 Base 的链头前进，核对 Optimism 落后时可提交的 1,913 笔存款。随后三条链都追上来，在 Optimism 的一个回调内触发 SQL 错误。重启后，测试先核对当时已提交的 79 个账户余额，再验证索引器从失败的存款恢复、接着处理相同时间戳的 Base 存款。最终检查覆盖全部 11,756 笔存款的跨链顺序和 332 个地址的余额。[故障设置与上游对照](../parity/runs/native-weth-live-restart/RESULT.md)

要复现 Base 分叉，使用相同的 PostgreSQL 和 PGlite 测试环境，运行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -timeout=1h -v -run '^TestSimulationFeatureMultichainLiveFork$' ./runtime
```

测试先公布三条链的主链头，再让 Base 回退到 30,618,078 号区块的空分支。Ethereum 和 Optimism 保持原链头。索引器撤销共同祖先之后的写入，并按顺序重放同一时间戳的 7 笔其他链存款。在空分支上关闭并重新打开数据库后，测试核对三条链的区块哈希、进度和当时的 86 个余额，再恢复 Base 主链，最终逐地址核对 332 个余额。[上游参考值与回放步骤](../parity/runs/native-weth-live-fork/RESULT.md)

同一条命令还会在再次切换到 Base 空分支时，先重放 6 笔 Ethereum 存款，再在第 7 笔 Optimism 存款写入余额后让 SQL 失败。重新打开同一部署时，测试核对已提交的 85 个账户和三条链的持久化检查点。恢复后只执行失败的那笔存款，账户数回到 86。恢复主链并追到终点后，332 个地址的余额均须与参考表一致。要用 Go 竞态检测重复此场景，在命令中加上 `-race`。[故障位置与各链检查点](../parity/runs/native-weth-live-fork/RESULT.md#interrupted-optimism-replay)

## 复现 ERC-20 历史对账

`reference-erc20` 模拟应用索引 Adventure Gold 在 Ethereum 主网第 13,145,000 至 13,147,000 块的转账和授权事件。运行前配置测试专用的 `PONDER_TEST_POSTGRES` 和 PGlite。Go 回放读取随仓库提供的区块和日志。

```sh
go test -tags simulation -count=1 -timeout=1h -v -run '^TestSimulationReferenceERC20$' ./runtime
```

测试按种子在 39 个区块高度首次读取时返回错误。索引器完成重试和回填后，测试按主键比较每个账户余额、每个地址组合的授权额度，以及每条事件的 ID、金额、时间和参与地址。该模拟应用按上游回调规则将新账户的首笔余额写为零，后续转账再增减。参考数据的生成命令和四张表的行数见[验收记录](../parity/runs/native-seeded-erc20/RESULT.md)。

要单独检查 Go 客户端的历史日志分页，可用仓库自带的归档运行以下命令。这条用例只需 Go 工具链。

```sh
go test -tags simulation -count=1 -run '^TestSimulationERC20LogPages$' ./runtime
```

每个种子使用一个新的客户端，先查询全部匹配事件，再在同一客户端上查询 `Approval` 和 `Transfer`。测试检查每次请求和重试的区块范围，以及三个查询各自返回的有序日志。如果要对照实际服务商的网关行为，可另行运行在线用例。[8 个种子的结果](../parity/runs/native-erc20-seeded-log-pages/RESULT.md) · [在线 RPC 用例](HISTORICAL_LOG_RPC.md)

要复现实时追块中断后的恢复，使用同一套数据库和归档，执行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -v -timeout=1h -run '^TestSimulationReferenceERC20LiveRestart$' ./runtime
```

测试先让索引器追上高度 13,145,019，再发布新的链头。高度 13,145,021 的第一次 RPC 读取失败并重试。区块 13,145,159 包含三个事件，第二个回调写入业务数据后触发 SQL 错误。重启时已保存该区块的头，而业务检查点停在第一个事件。新的索引器从第二个事件继续，追到 13,147,000 后逐行核对全部四张表。[实时恢复验收](../parity/runs/native-erc20-live-restart/RESULT.md)

要检查同一高度连续两次 RPC 失败后，Go 回调又遇到数据库错误时从哪里恢复，可以使用随仓库提供的 99 个主网区块。沿用上方的测试库配置，从仓库根目录执行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -v -timeout=10m -run '^TestSimulationERC20RepeatedRPCRestart$' ./runtime
```

在第 13,145,958 块，Go 写完第二条转账，随后一条授权回调触发 SQL 错误。重新打开数据库时可查到已提交的 98 条转账和 19 条授权记录。重启后索引器从授权回调继续，追至第 13,145,975 块后，四张表的全部 192 行与参考数据一致。[各表行数与故障高度](../parity/runs/native-erc20-repeated-rpc/RESULT.md)

要复现 ERC-20 实时分叉，运行下面的用例。它使用上游公开种子选出的两个主网高度，配套归档随仓库提供。

```sh
go test -tags simulation -p 1 -count=1 -v -timeout=1h -run '^TestSimulationReferenceERC20LiveForks$' ./runtime
```

测试先索引主链的转账和授权，再让节点在相同高度给出一个没有日志的区块。回滚后，余额、授权和两张事件表都应恢复到该区块之前的状态。第二次回滚后测试会关闭并重开数据库，读取保存的区块哈希和业务表，再恢复主链。最后以归档区间之后的真实区块头确认结束高度，并核对全部 6,925 行。[分叉高度、快照和复现记录](../parity/runs/native-erc20-live-forks/RESULT.md)

### 复现八个种子下的区块重读

这组测试让两个使用同一 RPC 节点的 Go 部署各自从空业务表索引主网第 13,145,877 至 13,145,975 块。缓存开启的配置会写入完整区块。在仓库根目录运行采集脚本，默认从 Tenderly 的公开节点下载。使用自建 Ethereum 归档节点时，将其 URL 设为环境变量 `PONDER_RPC_URL_1`。采集器会校验并复用已有文件。回放前将 `PONDER_TEST_POSTGRES` 指向测试专用的 PostgreSQL 数据库，并安装 PGlite 驱动。

```sh
export PONDER_ERC20_BLOCK_READ_ARCHIVE="$(mktemp -d)"
python3 parity/simulation/reference-erc20/capture_live.py "$PONDER_ERC20_BLOCK_READ_ARCHIVE" --window block-reads
go test -tags 'simulation erc20blockarchive' -count=1 -timeout=1h -v -run '^TestSimulationERC20SeededBlockRereads$' ./runtime
```

每次部署结束时，四张业务表应分别有 46 个账户、16 条授权额度、108 条转账记录和 22 条授权事件。测试还会核对逐表摘要、结束区块和逐个高度的读块重试。[种子、区块和对账结果](../parity/runs/native-erc20-seeded-block-reads/RESULT.md)

### 复现 ERC-20 五块回滚与冷重启

从仓库根目录运行以下命令。先将 `PONDER_TEST_POSTGRES` 指向允许创建测试命名空间的独立 PostgreSQL 测试库，并安装 PGlite 驱动。

这条用例保留相同的 Go 来源配置和数据库命名空间。第一轮用已记录的事件从应用起点回填到第 13,146,900 块，暂时关闭 RPC 缓存写入。重新打开部署后，运行器启用该种子的缓存配置。它用真实完整区块处理回滚前后的交易和日志。采集需要支持历史 `eth_getBlockByNumber` 的 Ethereum 节点，可以用 `PONDER_RPC_URL_1` 指定地址。

```sh
export PONDER_ERC20_FORK_RPC_ARCHIVE="$(mktemp -d)"
python3 parity/simulation/reference-erc20/capture_live.py "$PONDER_ERC20_FORK_RPC_ARCHIVE"
go test -tags 'simulation erc20forkarchive' -p 1 -count=1 -timeout=40m -v -run '^TestSimulationReferenceERC20DeepFork$' ./runtime
```

主链到达第 13,146,906 块后，节点发布第 13,146,902 块的空分支。测试检查第 13,146,901 块之后五个区块的业务写入已撤销，在空分支上关闭并重开数据库，再恢复主链。检查对象包括四张业务表、已保存的区块头和同步缓存里的交易及日志。相同的采集目录可重复用于普通测试和 `go test -race`。[上游发布的链头和业务快照](../parity/simulation/reference-erc20/deep-fork.json)

## 复现 Uniswap V4 历史对账

此用例用 Go 处理 Ethereum、Optimism 和 Base 上 `PoolManager` 的 `Initialize` 与 `Swap` 事件。每条链读取 251 个已记录的连续区块。设置测试专用 PostgreSQL 连接 `PONDER_TEST_POSTGRES` 并安装 PGlite 驱动，然后在仓库根目录运行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationUniswapV4$' ./runtime
```

测试在两个数据库上分别核对 `pool` 的 3 行和 `swap` 的 1,016 行，覆盖池子与链的复合主键、兑换事件 ID、带符号的代币数量、价格和流动性。参考表由固定版上游应用写入独立 PostgreSQL 数据库生成。[区块范围、数据来源和复算命令](../parity/runs/native-uniswap-v4-history/RESULT.md)

### 复现 Uniswap V4 三链分叉与重启

沿用上面的 PostgreSQL 和 PGlite 配置。在仓库根目录运行以下命令即可用归档重放这个场景，无需外部 RPC。

```sh
go test -tags simulation -p 1 -count=1 -timeout=10m -v -run '^TestSimulationUniswapV4LiveFork$' ./runtime
```

测试先处理三条链上的事件，直到 Base 第 30,750,908 块。随后本地节点将链头换为第 30,750,902 块的空分支，并让第一次读取这个链头失败。重试成功后，Go 索引器撤销受影响的跨链写入。此时关闭并重开数据库，应该读到 0 个池、17 条兑换及三条链各自的检查点。恢复原分支后，索引器会按原顺序重放 16 次回调，最终得到 1 个池和 40 条兑换。分叉用例覆盖 54 个业务区块，上一节的完整历史对账覆盖 753 个。[区间、各阶段行数和参考数据](../parity/runs/native-uniswap-v4-live-fork/RESULT.md)

要验证恢复原分支时发生写入错误的情况，可运行以下用例。

```sh
go test -tags simulation -p 1 -count=1 -timeout=10m -v -run '^TestSimulationUniswapV4ReplayWriteFailure$' ./runtime
```

Base 第 30,750,902 块先发生一笔兑换，随后创建一个池。测试在写入同一区块的第二笔兑换后，令该回调的数据库事务失败。重新打开数据库时，先前创建的池和 18 笔已提交的兑换都能读到，Base 检查点指向建池事件。重新启动索引器后，它从失败的兑换继续，按上游事件顺序重放剩余的 14 个回调。三条链跑到结束高度后，两个数据库都保存了 1 个池和 40 笔兑换。[检查点和逐表对账](../parity/runs/native-uniswap-v4-live-fork/RESULT.md#interrupted-swap-replay)

## 复现 assessment 历史对账

`assessment` 在 Ethereum、Optimism 和 Base 各回放 251 个连续区块。日志回调记下本链最后一条 WETH 转账的位置，`transfer()` 调用回调再读取这一行，核对它所属的区块和交易。设置测试专用的 `PONDER_TEST_POSTGRES` 并安装 PGlite 驱动后，在仓库根目录运行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationAssessment$' ./runtime
```

Go 测试离线读取随仓库提供的日志和调用记录，在两个数据库上分别核对三行状态的全部字段，以及每条链回调的数量和顺序。相同交易中的不同调用按调用路径区分。[区块范围与参考结果](../parity/runs/native-assessment-history/RESULT.md)

要验证双库索引器从 HTTP RPC 到写表的完整路径，可以回放这三条链各自的首个区块。测试会在本机启动 RPC 服务，返回随仓库保存的原始区块、交易、WETH 转账日志和调用树。两个数据库都要核对 266 次回调、三条链的持久化检查点和最后写入的三行状态。[RPC 数据与预期结果](../parity/runs/native-assessment-rpc/RESULT.md)

沿用上面的测试专用 PostgreSQL 和 PGlite 驱动配置。在仓库根目录创建临时目录，存放本次运行的 PGlite 数据。

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=10m -v -run '^TestSimulationAssessmentRPC$' ./historical
```

要对账完整的 753 个区块，先用 Python 3 将原始 RPC 响应保存到测试目录。采集器读取每段区间的前一个区块头，以及区间内的完整交易、调用树和 WETH 转账日志。本次采集目录约占 168 MiB，数据库另占空间。再次运行同一命令可以复用已有文件。使用自己的节点时，用 `PONDER_RPC_URL_1`、`PONDER_RPC_URL_10`、`PONDER_RPC_URL_8453` 指定 Ethereum、Optimism 和 Base 的归档 RPC。如需单独指定支持 `debug_traceBlockByNumber` 的节点，使用对应的 `PONDER_TRACE_RPC_URL_<链 ID>`。

```sh
export PONDER_ASSESSMENT_RPC_ARCHIVE="$(mktemp -d)"
python3 parity/simulation/assessment/capture_rpc.py "$PONDER_ASSESSMENT_RPC_ARCHIVE"
go test -tags 'simulation assessmentarchive' -p 1 -count=1 -timeout=2h -v -run '^TestSimulationAssessmentRPCRange$' ./historical
```

完整区间测试使用双库的已最终确认历史回填入口，从本地 HTTP 服务读取保存的响应。PostgreSQL 和 PGlite 分别使用新建的命名空间。测试核对每条链在 RPC 上的结束区块哈希、回调数量和顺序、关闭数据库后重新读取的扫描检查点，以及业务表的全部字段。Optimism 最后一条匹配日志位于 136,213,549 块，运行器处理到 136,213,550 块。已写入的业务行和扫描结束位置分别核对。[固定参考结果](../parity/simulation/assessment/reference.json)

### 复现 assessment 的 Optimism 分叉与重启

沿用上面的测试数据库和 PGlite 驱动设置，从仓库根目录运行。三条链所需的 RPC 响应都在仓库里，测试通过本地 HTTP 服务回放。

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=12m -v -run '^TestSimulationAssessmentLiveFork$' ./historical
```

测试将 Optimism 第 136,213,301 块替换为空块，第一次读取新链头时返回 HTTP 503。重试成功后，`state` 中的最后一条转账应退回 136,213,300 块，持久化扫描检查点应指向 136,213,301 块的替换哈希。测试关闭写入器，用新连接读取两者，再打开同一部署恢复原分支。最后会核对三条链的检查点、业务表的全部字段，以及重启后 Optimism 的 6 条日志和 5 次 `transfer()` 调用顺序。[分叉记录与上游参考值](../parity/runs/native-assessment-live-fork/RESULT.md)

同一份录制也可以验证重放到一半时的事务回滚。运行以下用例，索引器会在 Optimism 恢复原链时先处理一条 WETH `Transfer` 日志，再处理对应的 `transfer()` 调用轨迹。测试在第二个回调末尾执行一条会失败的 SQL。

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationAssessmentInterruptedForkReplay$' ./historical
```

关闭写入器后，用新连接读取 Optimism 的扫描检查点和业务行。两者都应回到共同父块 136,213,300。Ethereum 和 Base 应保留原检查点及业务行。再次启动后，Optimism 应按原顺序处理第 136,213,301 块的全部六个回调，再推进到 136,213,302。[故障点与核对结果](../parity/runs/native-assessment-interrupted-replay/RESULT.md)

## 复现 Uniswap V3 Flash 历史对账

从仓库根目录运行下列命令。需要 Go 1.25 或以上版本、已安装的 PGlite 驱动，以及指向测试专用 PostgreSQL 数据库的 `PONDER_TEST_POSTGRES`。Go 测试从 CLI 生成 `uniswap-v3-flash` 项目，使用仓库内的历史记录，可以离线回放链上事件。

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationUniswapV3Flash$' ./cmd/ponder
```

核对区间是 Ethereum 主网第 20,000,000 至 20,372,000 块，包含两端。测试根据官方工厂的 `PoolCreated` 记录筛出 40 个池，按链上顺序将 318 条 `Flash` 交给 Go 回调。两个数据库都要核对事件顺序，以及 `token_borrowed` 和 `token_paid` 中每个代币的金额。上游在代币首次入表时用 `paid0/paid1` 初始化 `token_paid`，后续事件按借出量 `amount0/amount1` 累加。[来源、金额规则和参考结果](../parity/runs/native-uniswap-v3-flash-history/RESULT.md)

### 验证 Flash 池的分叉与重启

准备同一套测试数据库和本地 Anvil 1.8.5，然后从仓库根目录运行以下命令。

```sh
go test -tags simulation -p 1 -count=1 -timeout=12m -v -run '^TestSimulationUniswapV3FlashLiveFork$' ./cmd/ponder
```

测试启动生成的 Go 项目，用两个主网池的原始事件参数在本地节点制造两块分叉。被替换的分支创建过第二个池。新区块在重新创建该池前就发出一条 Flash，索引器应忽略它，并从两张累计金额表中撤销旧分支的记录。测试还会让替换高度的一次 RPC 读取失败，在该分支停止并重新启动写入进程，再核对该池重新创建后的借出和支付金额。[分叉过程与四份快照](../parity/runs/native-uniswap-v3-flash-live-fork/RESULT.md)

要检查替换分支上的还款写入失败时是否留下部分借款记录，执行以下命令。测试使用同一个生成的 Go 项目，在专用数据库上临时加一条只拒绝本次累计还款金额的约束。

```sh
go test -tags simulation -p 1 -count=1 -timeout=12m -v -run '^TestSimulationUniswapV3FlashReplayWriteFailure$' ./cmd/ponder
```

索引进程退出后，测试重新打开同一部署，逐行核对两张表和共同祖先的检查点。移除测试约束后再启动，索引器应补上替换分支的借款和还款，并在工厂重新发现第二个池后继续处理它的事件。[分叉高度与逐表结果](../parity/runs/native-uniswap-v3-flash-live-fork/RESULT.md#interrupted-replacement-payment)

## 复现 super-assessment 历史对账

从仓库根目录运行下列命令。准备好 PGlite 驱动，并将 `PONDER_TEST_POSTGRES` 指向专用的测试数据库。Go 回放读取仓库内的链上记录。

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationSuperAssessment$' ./runtime
```

该种子选中七个回调。测试读取 Ethereum、Optimism 和 Base 的 1,104 个区块，核对各链回调的来源过滤条件和执行顺序，再逐行比较检查点、区块、交易、回执、调用轨迹及日志六张业务表。区块表为每个已执行回调写一行，同一区块可以出现多次。交易回执表仅在回调带有回执时写入。本次历史中有 10,841 行交易记录，其中 13 行回调带有回执。[种子、区间和六表行数](../parity/runs/native-super-assessment-history/RESULT.md)

要从节点响应开始重放，先用 Python 3 把完整区块、所需的调用轨迹、日志和回执保存到本地目录。可以用 `PONDER_RPC_URL_1`、`PONDER_RPC_URL_10` 和 `PONDER_RPC_URL_8453` 指定 Ethereum、Optimism 和 Base 的归档节点，用 `PONDER_TRACE_RPC_URL_1` 单独指定支持历史 `debug_traceBlockByNumber` 的 Ethereum 节点。重新运行采集命令会核验并复用已有文件。

```sh
export PONDER_SUPER_ASSESSMENT_RPC_ARCHIVE="$(mktemp -d)"
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
python3 parity/simulation/super-assessment/capture_rpc.py "$PONDER_SUPER_ASSESSMENT_RPC_ARCHIVE"
go test -tags 'simulation superassessmentarchive' -p 1 -count=1 -timeout=2h -v -run '^TestSimulationSuperAssessmentRPC$' ./historical
```

采集完成后，Go 测试只访问本机的 HTTP 回放服务和测试数据库。它检查三条链的扫描结束位置，然后重新打开业务库，逐行核对六张表。

### 复现 super-assessment 的三链分叉与重启

在仓库根目录使用专用 PostgreSQL 测试库和本地 PGlite 驱动。用例读取仓库内的三链归档，可以离线运行。

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationSuperAssessment(LiveFork|ReplayWriteFailure)$' ./historical
```

Base 第 10,500,062 块中有一条符合种子过滤条件的铸造日志。Ethereum 对照块触发三次合约调用，Optimism 对照块没有匹配事件。测试让第一次获取 Base 替换链头返回 HTTP 503。重试后，空分支会撤销 Base 的业务检查点、区块、交易、回执和日志各一行。此时另开数据库连接，仍应读到 Ethereum 的三条调用轨迹。

恢复原链并重启索引器后，Base 铸造回调只重放一次，六张表从 10 行恢复到 15 行。最后一个 Base 空块把扫描位置推进到 10,500,063。测试分别检查三个扫描位置及各链的业务检查点。[链上输入、六表结果与复现命令](../parity/runs/native-super-assessment-live-fork/RESULT.md)

`ReplayWriteFailure` 还会在恢复主链时，让 Base 回调在同一事务里读回刚写入的五行，然后触发 SQL 错误。关闭索引器后从新连接查询，六张表应合计 10 行，Base 扫描位置应停在父块 10,500,061。再次打开同一部署，只有 Base 铸造回调需要重试，六张表应恢复到 15 行。[写入中断后的逐表检查](../parity/runs/native-super-assessment-live-fork/RESULT.md#interrupted-mint-replay)

## 复现 The Compact 历史对账

在仓库根目录安装 PGlite 驱动，并通过 `PONDER_TEST_POSTGRES` 指定专用 PostgreSQL 测试库。回放直接读取仓库内的四链日志和历史合约调用结果。

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationTheCompact$' ./runtime
```

两种数据库都要复现 951 次回调的链内顺序和事件 ID，并逐列核对 12 张业务表中的 1,215 行。这包括转入和转出明细、按账户和资源锁计算的余额，以及首次遇到代币时查询的名称、符号和精度。自行编写 Go 索引器时，可在 JSON 表声明中使用十进制字符串为 `bigint` 列指定默认值，例如 `"default": "0"`。回调省略该列时，读取到的值为 `*big.Int`。[区间、数据来源与参考结果](../parity/runs/native-the-compact-history/RESULT.md)

### 复现 The Compact 的存款分叉与重启

该用例使用仓库内的归档数据在本机提供四条链的 HTTP RPC。准备好 PGlite 驱动并用 `PONDER_TEST_POSTGRES` 指向专用 PostgreSQL 测试库后，在仓库根目录执行以下命令。

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=15m -v -run '^TestSimulationTheCompactLiveFork$' ./historical
```

Ethereum 第 21,131,315 块包含一笔 0.01 ETH 存款。测试将它替换为同高度的空块，并让第一次读取替换链头返回 HTTP 503。索引器重试后，12 张业务表的总行数从 21 降到 15，四条链各自的分配器注册记录均保留。测试关闭写入器，另开数据库连接核对持久化结果，再从同一部署恢复原链。此时只应重放一次存款回调，业务表恢复到 21 行，Ethereum 最终检查点推进到第 21,131,316 块。两种后端各自运行整套步骤。[数据与对账结果](../parity/runs/native-the-compact-live-fork/RESULT.md)

要复现写入错误，运行下方用例。它在同一笔存款的 Go 回调完成写入后触发 SQL 错误。重新连接数据库时，六条存款记录应全部回滚，四条链原有的分配器注册仍在。再次启动后应只重放这笔存款，恢复全部 21 行。[失败后重启的检查结果](../parity/runs/native-compact-replay-write/RESULT.md)

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationTheCompactReplayWriteFailure$' ./historical
```

## 复现 BasePaint 历史对账

在仓库根目录安装项目固定版本的 PGlite 驱动，并让 `PONDER_TEST_POSTGRES` 指向专用 PostgreSQL 测试库。测试从仓库内的 Base 主网归档读取输入，可以离线回放。

```sh
go test -tags simulation -p 1 -count=1 -timeout=2h -v -run '^TestSimulationBasePaint$' ./runtime
```

Go 处理函数读取事件所在区块的笔刷强度和画布周期，按历史顺序执行回调。测试会核对每类回调的次数、完整顺序，以及每张表的行数和内容摘要。每行的所有列都参与摘要，包括笔触的像素数据和提款金额。[上游参考结果](../parity/simulation/basepaint/reference.json)

如需用自己的 Base 主网归档节点重新核验链上输入，设置 `PONDER_RPC_URL_8453` 后运行下面的命令。节点需要能查询区块 2,385,187 至 4,000,000 的日志和历史合约状态。`--page-size` 用于调整每次日志请求的区块数。

```sh
python3 parity/simulation/basepaint/capture.py --page-size 1000
```

### 复现 BasePaint 首支画笔的分叉与重启

在仓库根目录使用专用 PostgreSQL 测试库和本地 PGlite 驱动。测试读取仓库内的 Base 区块与合约调用结果，可以离线运行。

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationBasePaint(LiveFork|ReplayWriteFailure)$' ./historical
```

Base 第 2,385,595 块铸造了 1 号画笔。Go 回调在事件区块读取画笔强度，写入持有人和画笔。测试用同高度的空块替换它，并让第一次读取替换链头返回 HTTP 503。重试成功后，写入器撤销这两行。关闭写入器后，通过新的数据库连接仍应只读到初始化时的 `global` 行。

重启同一部署并恢复原链，索引器应只重放一次铸造事件。`brush.strength` 和 `brush.strength_remaining` 均恢复为 5,000，下一个空块将检查点推进到 2,385,596。测试在每个阶段比较八张表的全部行。[区块、回调和验证记录](../parity/runs/native-basepaint-live-fork/RESULT.md)

第二个用例在原链回来的第一次重放中，让铸造回调完成画笔和账户写入，然后在同一事务里执行 `SELECT 1 / 0`。关闭写入器后，用新连接检查八张表，此时只有初始化的 `global` 行，业务游标位于共同祖先 2,385,594。再次打开同一部署，Go 回调重新读取 `strengths(1)` 并提交画笔和账户，随后跟到 2,385,596。[回滚与重试验收](../parity/runs/native-basepaint-replay-write/RESULT.md)

## 复现双库在分叉期间的进程恢复

默认多链索引器使用独立业务库和同步库时，可以从同一部署重新打开并继续重放。下列测试先让两条链都处理到第 3 块，再对第一条链从第 2 块开始切换分支。新分支注册不同的工厂子合约。当第 3 块中的子合约 CALL 已经写入事务时，测试结束一个数据库进程，然后用同一对库核对两次重开后的结果。

在仓库根目录运行。测试使用自己创建的数据目录与数据库实例。`PONDER_M45_TEST_ROOT` 指向可写临时目录。PostgreSQL 用例需要把 `PONDER_TEST_POSTGRES_BINDIR` 指向含 `initdb` 和 `pg_ctl` 的安装目录，或通过 `PONDER_TEST_POSTGRES_ENGINE_IMAGE` 指定本机已准备好的 PostgreSQL 镜像。PGlite 需要安装项目固定版本的 Node 驱动。

```sh
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -p 1 -count=1 -timeout=15m -v -run '^TestDualStoreMixedSourceEngineRecovery$' ./historical
```

完整运行包含三个目标。PostgreSQL 进程管理两个命名空间，PGlite 业务库和同步库各有独立进程。恢复后，两条链的游标均指向各自的规范第 4 块，重放目标为空，业务表包含 2 条工厂记录与 27 条 CALL 记录。[测试范围和复现命令](../parity/runs/native-dual-mixed-engine/RESULT.md)
