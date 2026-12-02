# Ponder-Go

Ponder-Go 是用 Go 编写 Ethereum 和其他 EVM 链索引器的框架。你可以在 Go 回调中处理合约事件、更新数据库，再通过 HTTP 查询结果。框架负责历史回填、持续追块，以及链重组后的回滚和重放。项目移植自 [Ponder 0.18.2](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334)。

## 主要功能

- 监听合约日志、区块、交易和合约调用，或跟踪由工厂合约创建的子合约。
- 在同一项目中索引多条链，各链可以独立处理，也可以按跨链事件顺序更新同一张表。
- 将业务数据与索引进度一起提交到 PGlite 或 PostgreSQL，通过只读 SQL、SSE 订阅或自定义挂载的 GraphQL 接口读取数据。
- 用 `ponder init` 从模板创建项目，用 `ponder codegen` 生成 Go 类型，用 `ponder dev` 在修改处理函数后自动重新构建。

## 快速开始

这个示例监听以太坊主网上的 USDC 转账，按地址记录从首次启动时的区块开始累计的净变动。你需要 Go 1.25 或更高版本、启用 CGO 的 C 编译环境、Node.js 和 npm（用于本地 PGlite），以及一个以太坊主网 RPC 地址。也可以跟随[本地链教程](docs/USAGE.md#准备环境)，在 Anvil 上生成自己的第一笔转账。

安装 CLI，并确保 Go 的可执行文件目录已加入 `PATH`（默认为 `$(go env GOPATH)/bin`）。

```sh
go install github.com/ysh0566/ponder-go/cmd/ponder@main
ponder init my-indexer
cd my-indexer
go mod tidy
npm install
```

默认模板在 `handlers.go` 中处理 ERC-20 的 `Transfer` 事件，在 `schema.json` 中定义 `account` 表。将以下内容保存到生成项目的 `network.json`。

```json
{
  "name": "mainnet",
  "id": 1,
  "address": "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48",
  "startBlock": "latest"
}
```

在项目目录启动索引器。如果主网节点位于其他地址，请将 `PONDER_RPC_URL_1` 改为该节点的 HTTP 地址。

```sh
export PONDER_RPC_URL_1=http://127.0.0.1:8545
ponder start --schema ponder_go_usdc
```

另开终端，按启动日志中的监听地址查询。默认端口为 42069。`/ready` 返回 HTTP 200 后，可以用 SQL 查看结果。收到第一笔转账后，`account` 表就会有记录，`balance` 以 USDC 最小单位表示从起始区块累计的净变动。

```sh
curl -fsS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:42069/ready
curl -fsSG http://127.0.0.1:42069/sql/db \
  --data-urlencode 'sql={"json":{"sql":"SELECT id, balance FROM account ORDER BY id LIMIT 5","params":[]}}'
```

## 文档与示例

- 选择 ERC-721、工厂合约或多链模板，编写自己的索引器。[项目模板](docs/USAGE.md#选择-go-项目模板) · [ERC-20 示例源码](examples/erc20)
- 配置数据来源、数据库和查询服务。[使用指南](docs/USAGE.md) · [来源配置](docs/SOURCE_CONFIGURATION.md)
- 了解不同运行模式的支持范围与验证情况。[运行模式与功能矩阵](docs/RUNTIME_SUPPORT.md)

## 许可证

本项目采用 [MIT 许可证](LICENSE)。第三方依赖的许可信息见[依赖许可证清单](licenses/manifest.json)。
