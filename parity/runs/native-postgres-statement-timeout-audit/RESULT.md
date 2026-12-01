# PostgreSQL 语句超时在 Go 项目中的行为

本次在 Go 主线 `42bcc776` 和固定上游 Ponder 0.18.2 上使用同一个新建 PostgreSQL 14.24 实例。Go 探针写入并读取 `ponder.json`，用生成项目的数据库入口分别打开写入池和 `serve` 查询池。上游探针通过项目配置构建器创建写入池和只读池。每个会话先读取实际参数，再执行 `SELECT pg_sleep(0.25)`。[Go 项目入口](../../../examples/erc20/main.go) · [Go 探针](testdata/main.go) · [上游探针](testdata/oracle.test.mjs)

| 项目设置 | Go 写入池 | Go 查询池 | 上游写入池 | 上游只读池 |
| --- | --- | --- | --- | --- |
| 省略语句超时 | 0 | 0 | 2 分钟 | 30 秒 |
| JSON 设置 `poolConfig.statement_timeout = 75`，同时将 `connectionTimeoutMillis` 设为 1000 | 0，查询完成 | 0，查询完成 | 75 毫秒，查询中止 | 75 毫秒，查询中止 |
| 在连接 URL 中追加 `statement_timeout=75` | 75 毫秒，查询中止 | 75 毫秒，查询中止 | 未测 | 未测 |

数值 0 为本次数据库的默认值，表示服务器未设置语句执行时限。Go 两种模式均读到了独立的 1 秒连接超时。四次服务器中止均返回 SQLSTATE `57014`。这些比较测量初始会话设置，调用方的 context 和事务中显式执行的 `SET LOCAL` 仍可分别影响具体操作。[Go 连接配置](../../../config/postgres_connection.go) · [上游建池逻辑](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/utils/pg.ts)

本次还读到了两个会影响运行的默认值。上游只读连接的 `lock_timeout` 为 500 毫秒，上游写入连接的 `idle_in_transaction_session_timeout` 为 1 小时。在此数据库上，Go 两种模式的这两个设置均为 0。

## 复现

用本报告发布时的修订 `fe21b8fb` 复现历史行为。后续版本已支持 JSON 设置和按角色选择默认时限。[当前验证](../native-postgres-statement-timeout/RESULT.md)

从该修订的 Go 仓库根目录运行。将 `PONDER_TEST_POSTGRES` 指向全新、本机回环地址上的 PostgreSQL 数据库 `ponder_test`，保留 PostgreSQL 默认会话参数。上游命令使用已安装依赖的固定版相邻仓库。

```sh
go run ./parity/runs/native-postgres-statement-timeout-audit/testdata
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-statement-timeout-audit/testdata/vitest.config.mjs
```
