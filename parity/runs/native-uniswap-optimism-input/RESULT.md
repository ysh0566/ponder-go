# Optimism inputs for the Uniswap V4 benchmark

Go decoded all 1,282,230 PoolManager logs over Ponder 0.18.2's complete Optimism benchmark range, from block 131,000,000 through 136,000,000 inclusive. For each window, the decoder checked the named event arguments and the Initialize and Swap counts. [Pinned benchmark](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/uniswap/ponder.config.ts) · [Go ABI check](../native-uniswap-ethereum-input/decode.go)

| Heights | Windows | Heights with logs | Initialize | Swap |
| ---: | ---: | ---: | ---: | ---: |
| 5,000,001 | 51 | 795,987 | 570 | 1,281,660 |

The official Optimism RPC supplied the archive for `0x9a13f98cb987694c9f086b1f5eb990eea8264ec3`. Fifty 100,000-block windows and one final single-block window cover the interval. Offline verification checked every uncompressed SHA-256 digest and all 50 boundary hash links. The RPC returned HTTP 400 with `backend response too large` for the first 10,000 heights of the window beginning at 133,400,000. Splitting log requests completed that window. [Manifest](manifest.json) · [File format](../native-uniswap-ethereum-input/RESULT.md#reproduce-the-archive)

## Independent checks

Blockscout returned 7 Initialize and 42 Swap logs in the first 100,000-block window. All available identifying fields, timestamps, topics and data matched. Five separate 256-block queries to dRPC matched each archived log field. The first and last matching logs in the nonempty samples also matched transaction receipts. dRPC confirmed both benchmark boundary headers. The start, middle and end samples agreed with the earlier Tenderly capture. [Prior archive samples](../native-benchmark-input-coverage/RESULT.md#uniswap-v4-archive-samples) · [Optimism Blockscout](https://optimism.blockscout.com)

| First block | Last block | Initialize | Swap |
| ---: | ---: | ---: | ---: |
| 131,000,000 | 131,000,255 | 0 | 0 |
| 132,000,000 | 132,000,255 | 0 | 19 |
| 133,500,000 | 133,500,255 | 0 | 23 |
| 135,500,000 | 135,500,255 | 0 | 92 |
| 135,999,745 | 136,000,000 | 0 | 775 |

## Reproduce

Run from the repository root. Set `PONDER_RPC_URL_10` to use a different archive node. The official RPC accepts log requests spanning up to 10,000 block heights and may impose a smaller response-size limit.

```sh
proof=parity/runs/native-uniswap-ethereum-input
archive=./uniswap-optimism-logs
python3 "$proof/capture.py" --chain optimism --request-blocks 5000 "$archive"
python3 "$proof/capture.py" --chain optimism --verify-only "$archive"
go run "$proof/decode.go" -chain optimism "$archive"
```

Base has since been archived and decoded over its full range. Comparable rETH and Uniswap PostgreSQL startup-to-readiness timings remain open. [Base archive](../native-uniswap-base-input/RESULT.md) [Benchmark conditions](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks)
