# Expected business rows for the full rETH and Uniswap V4 benchmarks

Running the pinned Ponder 0.18.2 handlers on all 590,113 rETH logs and 7,626,562 Uniswap V4 logs gives the following expected contents for a fresh deployment at the configured end heights. The replay passes the decoded event, checkpoint and chain to each original handler and captures its inserts and conflict updates in memory. The full Go and upstream database startup times remain open. [Expected SHA-256 by chain and table](results.json) · [Measured startup on small excerpts](../native-paired-benchmark-startup/RESULT.md)

| rETH on Ethereum | Expected rows |
| --- | ---: |
| Accounts | 51,227 |
| Allowances | 54,996 |
| Transfers | 382,727 |
| Approvals | 207,386 |

| Uniswap V4 | Pools | Swaps |
| --- | ---: | ---: |
| Ethereum | 5,378 | 1,392,107 |
| Unichain | 1,490 | 1,629,167 |
| Optimism | 570 | 1,281,660 |
| Base | 22,048 | 3,294,142 |
| **Total** | **29,486** | **7,597,076** |

## Check the output of a database run

After the writer reaches its end heights, use Python 3 and `psql` to verify a deployment. Set the usual libpq connection settings for the disposable benchmark database and supply the schema that contains the business tables. Each invocation reads all of its tables in one repeatable-read, read-only transaction. It emits the observed counts and digests as JSON and exits with a nonzero status if any table differs. [Verifier](verify_rows.py)

```sh
proof=parity/runs/native-benchmark-reference-rows
python3 "$proof/verify_rows.py" reth "$RETH_SCHEMA"
python3 "$proof/verify_rows.py" uniswap "$UNISWAP_SCHEMA"
```

Within a chain, rows are ordered by primary key. Each row contributes one compact UTF-8 JSON object with sorted SQL column names and a terminating LF. The benchmark's arbitrary-precision amounts, balances, liquidity and square-root prices use decimal strings. Hex fields use lowercase `0x` strings. Signed swaps retain their sign. The query streams 2,000 rows at a time. The comparison takes place after the timed interval.

## Full rETH archive in PostgreSQL

The Go ABI decoder and checkpoint encoder processed the 590,113 archived logs from Ethereum blocks 18,600,000 through 23,200,000. PostgreSQL loaded the two event tables and derived the final accounts and allowances in event order. The read-only verifier matched all four counts and SHA-256 digests against the original handlers, for 696,336 business rows. This archive check covers decoding, event IDs and final business data. The timed writer also needs its sync store, canonical block reads, handler execution and first HTTP 200 from `/ready`. [Archive loader](load_reth.go) · [Expected digests](results.json) · [Warm writer measurements](../native-paired-benchmark-startup/RESULT.md)

| Business table | Verified rows | Table and primary index, bytes |
| --- | ---: | ---: |
| `account` | 51,227 | 8,028,160 |
| `allowance` | 54,996 | 14,041,088 |
| `transfer_event` | 382,727 | 122,773,504 |
| `approval_event` | 207,386 | 69,148,672 |
| **Total** | **696,336** | **213,991,424** |

The sizes are `pg_total_relation_size` observations from this load on PostgreSQL 14.24. A full deployment needs additional space for the sync store, recovery data, WAL and temporary files.

From the repository root, point the PostgreSQL connection settings at a disposable database and set `RETH_ARCHIVE` to the directory of 461 compressed RPC windows. The loader creates `ponder_go_reth_reference` in one transaction and requires that schema name to be free. Set the same connection settings for the independent reader.

```sh
proof=parity/runs/native-benchmark-reference-rows
go run "$proof/load_reth.go" "$RETH_ARCHIVE"
python3 "$proof/verify_rows.py" reth ponder_go_reth_reference
```

The first transfer involving an address creates an account with zero balance. Later transfers apply their signed amounts in checkpoint order, with the sender processed first for a self-transfer. An allowance takes the amount from the last approval for the owner and spender. The loader rejected a null window, a missing log index and a log marked as removed. An altered transaction hash in the final window failed the full archive digest after all 590,113 logs had been processed. The transaction rolled back the new schema and its contents. Running the loader again against the populated database failed at schema creation and preserved all four digests. Changing one allowance by one unit kept every row count intact and caused the verifier to identify the allowance table.

## Full Uniswap V4 archive in PostgreSQL

On PostgreSQL 14.24, ordinary and race-enabled Go builds each matched every per-chain pool and swap count and SHA-256 in the table above. Each build decoded the 319 input windows, wrote the rows through PostgreSQL and read the tables back in primary-key order. The 29,486 pools and 7,597,076 swaps came from 3,675,772 block heights with matching logs. The full startup benchmark spans 24,300,004 heights and still requires timing the writer through its first HTTP 200 from `/ready`. [Reference SHA-256 by chain and table](results.json) · [Benchmark inputs](../native-benchmark-input-coverage/RESULT.md)

The Go archive check decodes PoolManager Initialize and Swap logs with the Go ABI, encodes the event checkpoint, and builds each row with the field mapping used by the native Uniswap V4 simulation handler. The test verifies each window’s uncompressed SHA-256, nonempty block count and event counts against the chain manifest. It checks continuity between windows and requires event IDs to increase across batches. [Go archive test](../../../runtime/simulation_uniswap_v4_benchmark_test.go) · [Native handler](../../../runtime/simulation_uniswap_v4_test.go) · [Chain inputs](../native-benchmark-input-coverage/RESULT.md)

Each chain uses a new PostgreSQL session with temporary `pool` and `swap` tables. The Go test writes up to 4,096 records per batch. PostgreSQL returns every row in primary-key order with the benchmark’s exact numeric and hex representations. A completed swap batch can be discarded because later swaps must have larger IDs. Pools stay in the database until the final pool-ID scan. The comparison checks the row count and digest of each table against the original handlers. A complete startup benchmark additionally runs sync, executes callbacks in the writer’s normal transactions and waits for HTTP readiness. [Expected digests](results.json) · [Startup measurement](../native-paired-benchmark-startup/RESULT.md)

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL connection string and point `UNISWAP_ETHEREUM_ARCHIVE`, `UNISWAP_UNICHAIN_ARCHIVE`, `UNISWAP_OPTIMISM_ARCHIVE` and `UNISWAP_BASE_ARCHIVE` at their respective archive directories. Run from the repository root. For the race detector, add `-race` to the command. To select only Base, append `/^base$` to the test pattern and supply just the Base archive.

```sh
go test -v -p 1 -count=1 -timeout=3h -tags 'simulation uniswaparchive' \
  -run '^TestUniswapV4BenchmarkBusinessRows$' ./runtime
```

A control over the first four Ethereum windows wrote 80 pools and 86 swaps. The original handlers and both Go builds produced identical digests. Substituting `amount1` for `amount0` preserved both row counts and the pool digest. The swap digest detected the change. Changing the transaction hash of the first recorded swap preserved its business fields and count. The altered input failed the first window’s SHA-256 check. After sharing the row builder, the existing history, live fork and interrupted swap replay cases passed on PostgreSQL and PGlite in ordinary and race builds, with eight leaf tests per build.

## Rebuild the reference

Use Node.js 24.19 with the pinned upstream checkout and its locked dependencies installed. `PONDER_UPSTREAM` points to that checkout. For rETH, store each window's original, timestamped RPC logs as a gzip-compressed JSON array named `<start>-<end>.json.gz`. The 461 windows start at block 18,600,000 and end at 23,200,000 inclusive. For each Uniswap chain, use the capture tool and corresponding manifest to obtain its archive of compressed JSON lines. [rETH query, bounds and window digest format](../native-benchmark-input-coverage/RESULT.md#reth-log-archive) · [Uniswap capture commands and file layout](../native-uniswap-ethereum-input/RESULT.md#reproduce-the-archive)

```sh
proof=parity/runs/native-benchmark-reference-rows
node "$proof/replay.mjs" reth "$RETH_ARCHIVE"
node "$proof/replay.mjs" ethereum "$UNISWAP_ETHEREUM_ARCHIVE"
node "$proof/replay.mjs" unichain "$UNISWAP_UNICHAIN_ARCHIVE"
node "$proof/replay.mjs" optimism "$UNISWAP_OPTIMISM_ARCHIVE"
node "$proof/replay.mjs" base "$UNISWAP_BASE_ARCHIVE"
```

The replay accepted the final Base window and rejected both an altered block timestamp and an incorrect expected swap count. It checks the pinned Git revision, verifies the archive digests, decodes logs using the upstream ABI and viem, and obtains event IDs with the upstream checkpoint encoder. It loads the original benchmark handlers. Accounts and allowances retain their final values after conflict updates. The first Transfer for an address inserts the zero balance specified by the rETH handler. Every chain's swaps are hashed in event-ID order, and its pools are hashed in pool-ID order. [Replay command](replay.mjs) · [rETH handlers](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/reth/src/index.ts) · [Uniswap V4 handlers](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps/uniswap/src/index.ts)

A separate implementation reconstructed the same four rETH digests and the same two digests on each Uniswap chain. The rETH calculation also reproduced all 6,925 rows of the archived ERC-20 control, and three rETH window controls ran the original handlers against PostgreSQL. For Uniswap the captured output matched the archived PostgreSQL rows across three chains (three pools and 1,016 swaps). The PostgreSQL verifier was exercised with all six table types, both text and bytea hex columns, out-of-order inserts, an altered allowance, an unexpected chain ID and a missing schema. [ERC-20 control tables](../../simulation/reference-erc20/tables.json.gz) · [Uniswap control tables](../../simulation/uniswap-v4/tables.json.gz)
