# The Compact historical replay

On Ethereum, Optimism, Unichain and Base, the native Go indexer reproduced the Ponder 0.18.2 application's 951 callback IDs in chain order and all 1,215 rows across its twelve business tables. The replay uses the original configuration's inclusive ranges and selects `multichain` ordering. Both applications consume the canonical logs, including the transaction position and log index used to derive each event ID. Only blocks containing contract logs enter the replay. [Upstream application](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/the-compact)

| Chain | First block | Last block | Event-bearing blocks | Callbacks | ERC-20 metadata reads |
| --- | ---: | ---: | ---: | ---: | ---: |
| Ethereum | 21,124,904 | 22,569,400 | 32 | 54 | 0 |
| Optimism | 127,708,222 | 136,347,000 | 244 | 380 | 1 |
| Unichain | 8,624,343 | 17,544,000 | 112 | 199 | 2 |
| Base | 22,031,390 | 30,751,500 | 218 | 318 | 2 |

The pinned registry declares seven callbacks. The archive contains 23 allocator registrations, 441 transfers, 126 forced withdrawal updates, 162 claims and 199 compact registrations. Approval and operator events had no matches. At first use of each non-native token, both handlers issued the historical Multicall3 request for its name, symbol and decimals. Five independent historical RPC reads reproduced the aggregate return bytes. The first, middle and last captured logs on each chain were also checked against transaction receipts and block headers. Base log collection used 873 contiguous pages and obtained canonical headers separately. [Log collection](../../simulation/the-compact/capture.py) · [Metadata collection](../../simulation/the-compact/metadata.mjs)

| Business table | Rows | Business table | Rows |
| --- | ---: | --- | ---: |
| `account` | 28 | `account_token_balance` | 55 |
| `allocator` | 10 | `account_resource_lock_balance` | 73 |
| `allocator_registration` | 23 | `account_delta` | 586 |
| `deposited_token` | 9 | `claim` | 162 |
| `resource_lock` | 24 | `registered_compact` | 199 |
| `allocatorLookup` | 23 | `allocatorChainId` | 23 |

The reference runs the upstream schema, ABI, original handlers and indexing store on a disposable PostgreSQL database. Go compiles the source declaration, decodes and dispatches its own events, and runs the same table comparison on PostgreSQL and PGlite. Every column is compared in primary-key order, with SQL values cast to text to preserve large integer precision. Changing only the Go sender delta ID suffix made the comparison fail on the first affected `account_delta` row. A separate four-chain RPC window exercises a deposit rollback, an unavailable head and recovery after reopening. Full-range RPC scheduling and other failure schedules remain open. [Deposit fork results](../native-the-compact-live-fork/RESULT.md) [Reference replay](../../simulation/the-compact/oracle.test.mjs) · [Go replay](../../../runtime/simulation_the_compact_test.go) · [Go handlers](../../simulation/the-compact/app.go)

The replay exposed a panic when an omitted `bigint` column took its decimal default directly from a JSON declaration. Built-in bigint defaults now enter the store as `*big.Int`. The ordinary store test also covers explicit null, bigint arrays, invalid values and unquoted JSON integers beyond float64 precision. [Store tests](../../../store/orm_defaults_test.go)

## Reproduction

Run the Go comparison from the repository root with a PGlite driver and a disposable PostgreSQL database in `PONDER_TEST_POSTGRES`. The checked-in captures contain all network inputs needed by the replay.

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationTheCompact$' -v ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationTheCompact$' -v ./runtime
go test -p 1 -count=1 -run 'TestDeclaredBigIntDefaults|TestUpstreamORMDefaults' ./store
```

To reproduce the reference, point `PONDER_UPSTREAM` at the pinned upstream checkout with its dependencies installed. The PostgreSQL test role needs permission to create a database. The reference command compares its output with the checked-in rows. Set `PONDER_WRITE_REFERENCE=1` to regenerate them.

```sh
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/the-compact/oracle.config.mjs --configLoader native
```

To recapture, define `PONDER_RPC_URL_1`, `PONDER_RPC_URL_10`, `PONDER_RPC_URL_130` and `PONDER_RPC_URL_8453` for nodes serving the historical ranges. The log collector accepts `--page-size` and `--base-page-size` for endpoints with smaller request limits. The metadata collector additionally requires historical `eth_call` on the three chains with ERC-20 reads.

```sh
python3 parity/simulation/the-compact/capture.py
node parity/simulation/the-compact/metadata.mjs
```
