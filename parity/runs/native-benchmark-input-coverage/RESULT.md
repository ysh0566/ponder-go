# Benchmark input coverage and endpoint replay

The benchmarks use the fixed addresses, topics and inclusive source ranges in Ponder 0.18.2. The archived Go application simulation uses different ranges. [Benchmark configurations and ranges](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks)

## rETH log archive

The 461 consecutive Ethereum windows from block 18,600,000 through 23,200,000 contain 382,727 Transfer and 207,386 Approval logs. The 590,113 logs span 254,663 distinct blocks. Four windows were also checked against a second RPC source.

To reproduce the input check, request both event topics for RocketTokenRETH in successive 10,000-block windows, with a final one-block window. For each log check the address, topic and block range, and check that the block number and log index are unique together. For each window sort the following arrays by block number and log index and serialize the array of rows as compact JSON.

```text
[blockNumber, logIndex, transactionIndex, blockHash, transactionHash, topics, data]
```

Encode the first three fields as decimal integers and retain the RPC hex strings for hashes, topics and data. Hash the UTF-8 JSON with SHA-256. Append one UTF-8 line per window in ascending height order, using three space-separated fields (decimal start height, decimal end height, lowercase hex digest) and an LF terminator. The SHA-256 of those lines is `4417df89b55f3f05213ad9a0b6c3b2b79b9aaf5d9d07121d5f4c030a8b9a58b8`. [Contract and chain bounds](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/reth/ponder.config.ts) · [Event handlers](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/reth/src/index.ts)

## Uniswap V4 archive samples

On each chain, query PoolManager Initialize and Swap over three 256-block windows. For the inclusive benchmark bounds `start` and `end`, the windows begin at `start`, `floor((start + end) / 2)` and `end - 255`. Check the block range, address and topic of every returned log. On each nonempty window, compare the first and last log transactions against their receipts. [Chain-specific PoolManager addresses and bounds](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/uniswap/ponder.config.ts)

| Chain | Sampled heights | Initialize logs | Swap logs |
| --- | ---: | ---: | ---: |
| Ethereum | 768 | 1 | 893 |
| Unichain | 768 | 0 | 149 |
| Optimism | 768 | 0 | 798 |
| Base | 768 | 0 | 957 |

## PostgreSQL endpoint replays

For each workload, the Go writer indexed just the final height on each participating chain, seeded the resulting finalized log coverage into a fresh deployment, ran its handlers and reached HTTP 200 from `/ready`. The warm deployments made zero `eth_getLogs` requests. The saved ordered business-row digests matched the output of the pinned upstream handlers on PostgreSQL.

| Workload | Final height and matching logs | Business rows |
| --- | --- | --- |
| rETH | Ethereum 23,200,000 (3) | 3 accounts, 1 allowance, 2 transfers, 1 approval |
| Uniswap V4 | Ethereum 22,500,000 (2), Unichain 15,500,000 (11), Optimism 136,000,000 (3), Base 28,500,000 (2) | 18 swaps, 0 pools |

The complete Ethereum range has since been captured and its 1,397,485 logs decoded with Go. Go also decoded all 1,630,657 Unichain logs over the configured range. Go subsequently decoded the full Optimism input of 1,282,230 logs. Go also decoded all 3,316,190 Base logs. Together the four archives cover all 24,300,004 block heights and 7,626,562 logs. Both implementations have been timed on warmed excerpts. Full-range startup timings remain open. [Paired excerpt timings](../native-paired-benchmark-startup/RESULT.md) [Full Base input](../native-uniswap-base-input/RESULT.md) [Full Optimism input](../native-uniswap-optimism-input/RESULT.md) [Full Ethereum input](../native-uniswap-ethereum-input/RESULT.md) · [Full Unichain input](../native-uniswap-unichain-input/RESULT.md) Each timed run needs a warmed sync store, fresh business tables, matching PostgreSQL settings and the first HTTP 200 from `/ready`. [Upstream benchmark runner](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/src/index.ts)

## Base historical node control

Tenderly and dRPC returned identical block hashes, timestamps, transactions, log positions, topics and data for the Base PoolManager over blocks 26,500,000–26,500,999. The 332 nonempty heights contained two Initialize and 600 Swap logs. At block 26,500,540, the Swap at log index 27 also matched its transaction receipt. [Canonical transaction](https://basescan.org/tx/0x9a5735e171d9fe522db667abd43b15cb5c2fa23a7e9c2bf9511095304b6d5094) · [Single-block check](../../../docs/USAGE.md#检查-base-节点能否返回历史日志)

On December 1, 2026, both `rpc.baseazul.dev` and `base.daybreak-rpc.network` correctly reported chain 8453 and the canonical header for the sampled block. Their receipt request returned `null`. On both nodes a combined two-topic log query over the 1,000 heights returned an empty array, as did separate queries for either topic. A single-block query for the known Swap passed against dRPC and returned no matching entry on either of the two other nodes. The two incomplete responses were excluded from the benchmark input.

## Historical blocks, logs and receipts

On December 2, 2026, four public RPC endpoints served 15 historical blocks across the two benchmark workloads. The samples use the middle event-bearing height of windows in the early, middle and late portions of each archive. For Uniswap the window selection uses windows with matching events. Each selected window was checked against its recorded SHA-256. At each height the block hash, timestamp and every matching log were compared with the archive. The table counts transactions in those full blocks and distinct receipts containing the expected contract events. [Sample heights, hashes and expected log digests](archive-samples.json) · [Run against your own nodes](../../../docs/USAGE.md#检查基准使用的历史-rpc-节点)

| Workload | RPC hostname | Blocks | Transactions | Matching receipts | Matching logs |
| --- | --- | ---: | ---: | ---: | ---: |
| rETH on Ethereum | `mainnet.gateway.tenderly.co` | 3 | 412 | 3 | 4 |
| Uniswap V4 on Ethereum | `mainnet.gateway.tenderly.co` | 3 | 430 | 9 | 14 |
| Uniswap V4 on Unichain | `unichain.gateway.tenderly.co` | 3 | 49 | 4 | 4 |
| Uniswap V4 on Optimism | `optimism.gateway.tenderly.co` | 3 | 70 | 5 | 6 |
| Uniswap V4 on Base | `base.gateway.tenderly.co` | 3 | 643 | 6 | 7 |

A separate bulk read by block hash returned all 1,604 receipts in transaction order. The portable check used single-block `eth_getLogs` and `eth_getTransactionReceipt` for the 27 matching transactions and verified all 35 archived logs through both methods. Each expected digest covers the ordered log index, transaction index and hash, topics and data. Controls rejected an incorrect chain ID or block hash, a truncated transaction list, missing or changed logs, and a receipt with a missing event or incorrect block hash. Requests to `mainnet.optimism.io` returned HTTP 403 from this environment. Coverage between these sample heights and sustained RPC throughput still depend on the selected nodes. [Portable RPC check](check_archive.py) · [Full startup measurement](../native-paired-benchmark-startup/RESULT.md)
