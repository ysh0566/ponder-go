# Base inputs for the Uniswap V4 benchmark

Go decoded every matching PoolManager log over Ponder 0.18.2’s Base benchmark interval, from block 25,500,000 through 28,500,000 inclusive. The capture used the contract at `0x498581ff718922c3f8e6a244956af099b2652b2b` on chain 8453. [Pinned configuration](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/uniswap/ponder.config.ts) · [Go event decoder](../native-uniswap-ethereum-input/decode.go)

| Heights | Windows | Heights with logs | Initialize | Swap |
| ---: | ---: | ---: | ---: | ---: |
| 3,000,001 | 31 | 1,424,663 | 22,048 | 3,294,142 |

Tenderly supplied 29 complete windows with log requests spanning at most 1,000 heights. dRPC supplied 2 windows with requests of at most 100 heights. Each file contains the first and last headers and the matching logs in block order. Offline verification checked all uncompressed SHA-256 digests and all 30 boundary links. The Go decoder checked each named argument and both event counts per window. [Manifest](manifest.json) · [Archive file format](../native-uniswap-ethereum-input/RESULT.md#reproduce-the-archive)

## Independent RPC checks

Five 256-block ranges returned the same log fields from dRPC. Where dRPC also supplied a full window, its sample checks consistency across request sizes on the same provider. The boundary headers at the start and end of the benchmark and the first and last matching logs in transaction receipts were checked. dRPC also returned all 0 Initialize and 2 Swap logs from the first 1,000 heights. The start, midpoint and end samples matched the earlier retained Tenderly inputs. [Earlier four-chain samples](../native-benchmark-input-coverage/RESULT.md#uniswap-v4-archive-samples)

| First height | Last height | Initialize | Swap |
| ---: | ---: | ---: | ---: |
| 25,500,000 | 25,500,255 | 0 | 1 |
| 26,000,000 | 26,000,255 | 3 | 506 |
| 27,000,000 | 27,000,255 | 0 | 259 |
| 28,000,000 | 28,000,255 | 0 | 333 |
| 28,499,745 | 28,500,000 | 0 | 697 |

For heights 28,300,000–28,399,999, full captures from dRPC and Tenderly produced the same uncompressed SHA-256 digest for both boundary headers and all 7,480 Initialize and 135,807 Swap logs. [Window digest](manifest.json)

Tatum independently returned 5 Initialize and 4,401 Swap logs across 5,000 heights. Windows rebuilt with those slices had the same uncompressed SHA-256 digests as the corresponding Tenderly archives. A separate 1,000-height sample at block 26,500,000 returned the same 602 events on Tenderly and dRPC. [Base historical node checks](../native-benchmark-input-coverage/RESULT.md#base-historical-node-control)

At the final height, the two public nodes in the historical node checks returned the expected header and zero logs. The verified archive contains two swaps there. The capture tool rejected each incomplete response and left the destination directory empty.

## Reproduce

Run from the repository root. Set `PONDER_RPC_URL_8453` to use a different Base archive node.

```sh
proof=parity/runs/native-uniswap-ethereum-input
archive=./uniswap-base-logs
python3 "$proof/capture.py" --chain base --request-blocks 1000 "$archive"
python3 "$proof/capture.py" --chain base --verify-only "$archive"
go run "$proof/decode.go" -chain base "$archive"
```

The four Uniswap inputs are complete. Wall time from process start to the first HTTP 200 at `/ready` still requires warmed sync stores, fresh business tables and comparable PostgreSQL settings for both implementations. [Benchmark conditions](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks)
