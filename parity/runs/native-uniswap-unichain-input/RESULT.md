# Unichain inputs for the Uniswap V4 benchmark

The pinned PoolManager contract on Unichain is `0x1f98400000000000000000000000000000000004`. The capture covered every height from genesis through block 15,500,000 inclusive. Go decoded all 1,630,657 matching logs and checked every named ABI argument and both event counts in each window. [Upstream benchmark configuration](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/uniswap/ponder.config.ts) · [Go decoder](../native-uniswap-ethereum-input/decode.go)

| Heights | Windows | Heights with logs | Initialize | Swap |
| ---: | ---: | ---: | ---: | ---: |
| 15,500,001 | 156 | 933,642 | 1,490 | 1,629,167 |

The data came from Tenderly and the official Unichain RPC. Each complete gzip file contains its two boundary headers and the matching logs grouped by height. The first 155 windows contain 100,000 consecutive heights each. The final window covers block 15,500,000. Offline verification checked all uncompressed SHA-256 digests and the 155 links between the end hash of one window and the first parent hash of the next. [Archive manifest](manifest.json) · [File format](../native-uniswap-ethereum-input/RESULT.md#reproduce-the-archive)

## Independent checks

Blockscout returned two Initialize and five Swap logs in the first five million block heights. Their positions, timestamps, transactions, topics and data matched the archive. Its 8 Initialize logs through block 7,999,999 also matched. SQD independently returned 4 Initialize logs in the next 100,000 heights, including the matching block hashes. The first archived event occurred at block 25,565. [Unichain Blockscout](https://unichain.blockscout.com) · [SQD Unichain dataset](https://portal.sqd.dev/datasets/unichain-mainnet)

The official Unichain RPC matched the genesis and end headers and every archived log field in the six windows below. It also supplied some of the full archive’s later windows, so those samples check consistency across request sizes on the same service. The first and last matching log in each nonempty sample were checked against transaction receipts. The start, midpoint and end windows also matched the previously retained samples. [Earlier four-chain samples](../native-benchmark-input-coverage/RESULT.md#uniswap-v4-archive-samples)

| First height | Last height | Initialize | Swap |
| ---: | ---: | ---: | ---: |
| 0 | 255 | 0 | 0 |
| 25,437 | 25,692 | 1 | 0 |
| 7,750,000 | 7,750,255 | 0 | 0 |
| 10,000,000 | 10,000,255 | 0 | 14 |
| 13,000,000 | 13,000,255 | 0 | 221 |
| 15,499,745 | 15,500,000 | 0 | 149 |

## Reproduce

Run these commands from the repository root. Set `PONDER_RPC_URL_130` to select a different Unichain archive RPC. For a node with a fixed request limit, pass a maximum height count such as `--request-blocks 1000`. Both tools default to Ethereum when the chain option is omitted.

```sh
proof=parity/runs/native-uniswap-ethereum-input
archive=./uniswap-unichain-logs
python3 "$proof/capture.py" --chain unichain "$archive"
python3 "$proof/capture.py" --chain unichain --verify-only "$archive"
go run "$proof/decode.go" -chain unichain "$archive"
```

All 1,282,230 Optimism logs have since been decoded. Base has also been archived and decoded across its full range. [Base archive](../native-uniswap-base-input/RESULT.md) [Optimism archive](../native-uniswap-optimism-input/RESULT.md) Startup timings for the rETH and four-chain Uniswap workloads still require warmed sync stores and fresh business tables on comparable PostgreSQL deployments. [Benchmark ranges and timing conditions](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks)
