# Ethereum inputs for the Uniswap V4 benchmark

The Ethereum part of Ponder 0.18.2’s Uniswap V4 benchmark spans 800,001 consecutive block heights, from 21,700,000 through 22,500,000 inclusive. The native Go ABI decoder read all 1,397,485 matching PoolManager logs from the archive. It checked that every named event argument was present and that its two event counts matched the manifest in each window. [Pinned benchmark configuration](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/uniswap/ponder.config.ts) · [Go decoder check](decode.go)

| Windows | Heights with matching logs | Initialize logs | Swap logs |
| ---: | ---: | ---: | ---: |
| 81 | 521,480 | 5,378 | 1,392,107 |

The Unichain archive now covers its full range. The Optimism archive also covers its full range. The Base archive covers all 3,000,001 block heights. [Base archive](../native-uniswap-base-input/RESULT.md) [Optimism log archive](../native-uniswap-optimism-input/RESULT.md) [Unichain log archive](../native-uniswap-unichain-input/RESULT.md) Both rETH and the four-chain Uniswap workload still need equivalent PostgreSQL runs from startup to the first HTTP 200 from `/ready`, with warmed sync caches and fresh business tables. Existing database comparisons cover the final height on each benchmark chain. [All benchmark ranges](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks) · [Business-table checks at the end heights](../native-benchmark-input-coverage/RESULT.md)

## Reproduce the archive

Use Python 3 and an Ethereum archive RPC that serves historical `eth_getLogs` by address and topic. Each window is 10,000 heights except for the final one-block window. The capture checks block and transaction identity, log order, event signature and ABI payload lengths. It also checks the parent hash at every window boundary. From the repository root, run the following commands. Set `PONDER_RPC_URL_1` to select your own endpoint.

```sh
proof=parity/runs/native-uniswap-ethereum-input
archive=./uniswap-ethereum-logs
python3 "$proof/capture.py" "$archive"
python3 "$proof/capture.py" --verify-only "$archive"
go run "$proof/decode.go" "$archive"
```

The first line of each gzip file stores the first and last headers as `[height, hash, parentHash, timestamp]`. Each subsequent line stores one block with logs as `[height, hash, timestamp, logs]`. Each log is `[logIndex, transactionIndex, transactionHash, topics, data]`. Hashes in the manifest use SHA-256 over the uncompressed UTF-8 JSON lines including LF line endings. The archive stores the matching events and their block metadata along with the window boundaries. [Window counts, boundary hashes and digests](manifest.json)

## Independent checks

The archive was collected over Ethereum JSON-RPC using Tenderly and dRPC. Four 256-block ranges were also requested in up to 64-block slices from Tatum and dRPC. Counts, block hashes and timestamps, log and transaction positions, transaction hashes, topics and data matched in all four. An independent SQD Ethereum dataset also matched every field, including timestamps, for all 218 logs across 122 event-bearing blocks of the midpoint sample. The three previously retained start, midpoint and end samples matched as well. [Earlier samples and receipt checks](../native-benchmark-input-coverage/RESULT.md#uniswap-v4-archive-samples)

| First block | Last block | Initialize | Swap |
| ---: | ---: | ---: | ---: |
| 21,700,000 | 21,700,255 | 0 | 0 |
| 21,870,000 | 21,870,255 | 0 | 419 |
| 22,100,000 | 22,100,255 | 0 | 218 |
| 22,499,745 | 22,500,000 | 1 | 675 |

The capture resumes from completed gzip files. A dropped RPC connection interrupted the first collection after 64 windows. The remaining windows were collected from smaller RPC ranges. Offline verification reread all 81 files and checked their published hashes.
