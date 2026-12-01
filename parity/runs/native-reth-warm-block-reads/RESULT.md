# RPC reads after warming eight rETH blocks

A Go deployment with empty business tables replayed Ethereum blocks 23,199,993–23,200,000 after importing finalized static log coverage from another Go deployment. Six heights had no matching logs. The recipient made zero log requests and 35 `eth_getBlockByNumber` requests. Eighteen of the block requests set the full-transactions argument to `true`. [Per-height requests, block hashes and row digests](results.json) · [Managed block acquisition](../../../historical/live_runtime_completion.go) · [Historical source acquisition](../../../runtime/source_historical_block.go)

| Height | rETH Transfer or Approval logs | Requests with full transactions |
| --- | ---: | ---: |
| 23,199,993 | 0 | 4 |
| 23,199,994–23,199,998 | 0 | 2 per height |
| 23,199,999 | 2 | 2 |
| 23,200,000 | 3 | 2 |

Both deployments produced the same six accounts, one allowance, four transfer events and one approval event. Each table’s ordered row digest also matched an independent replay of the archived rETH logs. Block receipts contained the same five matching logs as the previously verified rETH archive. The loopback RPC served canonical block headers, full transactions and receipts. A single local run reached HTTP 200 in 4.05 seconds. The full workload has 4,600,001 heights. [Complete input coverage](../native-benchmark-input-coverage/RESULT.md#reth-log-archive)

## Reproduce the comparison

1. Use the upstream rETH schema, its Transfer and Approval handlers and the contract at `0xae78736cd615f374d3085123a210448e74fc6393`. Set the inclusive bounds above, default multichain ordering, `reorgWindow: 0` and a local Ethereum RPC with block 23,200,001 as its head. Include genesis and the parent of the starting block. Match each block’s transaction hashes against its receipts. [Pinned app](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/reth)
2. On disposable PostgreSQL 14.24 with `synchronous_commit=off`, run a Go donor deployment to completion. Open a target with new business and sync namespaces, import `SeedFinalizedLogs(ctx, donor, 1)`, close the deployments and check that all four target business tables are empty. [Go cache preparation](../../../docs/USAGE.md#为新部署复用已确认的静态日志缓存)
3. Take the RPC counters before starting the target process. Launch the target with `runtime.LaunchApplication`. Poll its `/ready` route at 50 ms intervals until the first HTTP 200. Count requests to the local RPC during that interval and group block requests by the second JSON-RPC parameter. For each table order rows by primary key, serialize each row as compact JSON with sorted column names and hash the UTF-8 lines including their terminating newlines. Hex values use lowercase `0x` strings and balance and amount use decimal strings. [Go application entry point](../../../runtime/application.go) · [Recorded results](results.json)
