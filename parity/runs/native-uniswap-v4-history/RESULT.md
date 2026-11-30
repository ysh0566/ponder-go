# Uniswap V4 pool and swap history

The Go indexer replays logs from the three PoolManager contracts in the pinned Ponder 0.18.2 application. Each archive contains 251 consecutive canonical headers, their original blooms, and the matching Initialize and Swap logs. [Original configuration](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/uniswap-v4/ponder.config.ts)

| Network | First and last block (inclusive) | Initialize | Swap |
| --- | --- | ---: | ---: |
| Ethereum | 22,569,300 to 22,569,550 | 1 | 620 |
| Optimism | 136,346,000 to 136,346,250 | 0 | 82 |
| Base | 30,750,700 to 30,750,950 | 2 | 314 |

The reference run compiles the original schema and handlers, decodes each archived log with viem, calculates the upstream event ID and passes the event and chain to its registered callback. The original indexing store flushes both tables into an empty PostgreSQL database. Go compiles its own source configuration, decodes these logs, and runs Go callbacks in Omnichain order. Each database comparison uses the original table rows. It checks the composite pool key, all currency and hook addresses, the swap checkpoint, sender, signed token amounts, Q96 square-root price, liquidity, tick, fee and chain ID. [Original handlers](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/uniswap-v4/src/index.ts) · [Reference test](../../simulation/uniswap-v4/oracle.test.mjs) · [Go replay](../../../runtime/simulation_uniswap_v4_test.go)

Ethereum and Base headers and events came from SQD Portal. The projected Ethereum logs matched Ethereum dRPC and the Base logs matched the Base Tenderly gateway. Optimism headers and logs came from the Optimism public RPC, and the projected logs also matched its Tenderly gateway. Capture checked header continuity, block and log identity, contract and event selector. The SHA-256 digests of the uncompressed JSON are `530db7c9515d862558c81df9422293ec7e30f48cf90de1589d3084fbe8f38d01` for the archive and `d1798fe2a9259033cd285e92b4fb1a067043a72f219d210eb71b742e9ccd2548` for the reference tables. [Archive](../../simulation/uniswap-v4/archive.json.gz) · [Reference tables](../../simulation/uniswap-v4/tables.json.gz)

## Verification

Go 1.25.11 passed both table comparisons on PostgreSQL 14.24 and PGlite 0.2.13 in ordinary and race builds. The original Ponder app reproduced both reference tables. The original ERC-20 comparison also reproduced its four tables after the two reference runs began sharing the database setup. A negative control set the Go swap’s first token amount to zero. The row count stayed at 1,016 and the pool comparison passed, while the swap check identified the wrong signed amount for the exact event ID.

All 51 Go packages compiled. The simulation sources were included in vet, and repository checks passed 503 Node and 43 Python cases. The full-module ordinary and race regressions run separately.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL server and install the pinned PGlite driver. Both Go tests use the checked-in archive and reference tables.

```sh
go test -tags simulation -p 1 -count=1 -timeout=30m -run '^TestSimulationUniswapV4$' -v ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=30m -run '^TestSimulationUniswapV4$' -v ./runtime
```

To reproduce the reference rows, point `PONDER_UPSTREAM` to the pinned checkout with its test dependencies installed. Use Node 24 and a test PostgreSQL account able to create databases. The default mode reads the saved fixture and compares every column. Set `PONDER_WRITE_REFERENCE=1` to regenerate it. To compare the archive with your own nodes, also set `PONDER_RPC_URL_1`, `PONDER_RPC_URL_10` and `PONDER_RPC_URL_8453`.

```sh
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/uniswap-v4/oracle.config.mjs --configLoader native
python3 parity/simulation/uniswap-v4/capture.py
```

This result covers the fixed historical ranges. Random fault schedules, restarts and live forks for the Uniswap V4 application remain open.
