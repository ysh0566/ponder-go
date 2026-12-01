# The Compact deposit rollback and restart

The native Go indexer processed archived Ethereum, Optimism, Unichain and Base blocks through the dual-store writer. The Ethereum window includes a 0.01 ETH deposit in block 21,131,315. A loopback RPC server switches that block to a synthetic empty sibling, fails the first replacement head read with HTTP 503, and restores the original branch after an orderly restart. The original Ponder 0.18.2 handlers and its checkpoint encoder produced the expected rows, callback identities and four chain positions. [Go test](../../../historical/simulation_compact_live_fork_test.go) · [Reference calculation](../../simulation/the-compact/oracle.test.mjs) · [Expected values](../../simulation/the-compact/live-fork.json)

| Chain | First block | Last block | Full transactions | Matching events |
| --- | ---: | ---: | ---: | --- |
| Ethereum | 21,131,308 | 21,131,316 | 1,694 | One allocator registration and one deposit |
| Optimism | 128,228,029 | 128,228,029 | 29 | One allocator registration |
| Unichain | 8,736,917 | 8,736,917 | 6 | One allocator registration |
| Base | 22,734,115 | 22,734,115 | 123 | One allocator registration |

The capture includes each range's predecessor header. The collector verifies chain ID, parent links, log transaction hashes and positions, and agreement with the contract logs from the 951-event historical comparison. The compressed block capture has SHA-256 `a418d8c31f2aa64d66b19da8a494ee53770e587c849deecc69ccfe5a16a58be5`. The test disables RPC caching and sets Ethereum's reorg window to one second. [Archived blocks](../../simulation/the-compact/live-blocks.json.gz) · [Deposit transaction](https://etherscan.io/tx/0x1376bff8516a219a39a1e0275ded9b698f6e2af357df2552b54fd4435a5c313c) · [Full historical comparison](../native-the-compact-history/RESULT.md)

| Observation | Business rows across 12 tables | New callbacks |
| --- | ---: | --- |
| Original deposit block | 21 | Four registrations and one Transfer |
| Empty sibling after retry | 15 | None |
| Fresh database connection before restarting the writer | 15 | None |
| Original branch restored | 21 | One Ethereum Transfer |
| Ethereum successor at 21,131,316 | 21 | None |

The empty branch retains three allocators and four rows in each of `allocator_registration`, `allocatorLookup` and `allocatorChainId`. The orphaned deposit contributed one row each to `account`, `deposited_token`, `resource_lock`, `account_token_balance`, `account_resource_lock_balance` and `account_delta`. The `claim` and `registered_compact` tables stay empty throughout this window. At each observation the test compares every column in primary-key order and the per-chain sequence of event IDs and names. It compares the durable checkpoint, hash and parent hash on all four chains. Before reopening, an independent database connection reads the committed sibling state. [Shared fork schedule](../../../historical/simulation_archived_fork_test.go) · [Native Go handlers](../../simulation/the-compact/app.go)

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL database and install the PGlite driver. The Go tests use the checked-in RPC data. To regenerate the expectations, point `PONDER_UPSTREAM` to the pinned checkout with dependencies installed and give the reference runner permission to create a temporary PostgreSQL database.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=15m -v -run '^TestSimulation(TheCompactLiveFork|Assessment(RPC|LiveFork))$' ./historical
go test -tags simulation -p 1 -race -count=1 -timeout=15m -v -run '^TestSimulation(TheCompactLiveFork|Assessment(RPC|LiveFork))$' ./historical
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationTheCompact$' ./runtime
go test -tags simulation -p 1 -race -count=1 -timeout=20m -v -run '^TestSimulationTheCompact$' ./runtime
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/the-compact/oracle.config.mjs --configLoader native
```

For an optional fresh capture, use an empty cache directory. Supply historical RPC endpoints via `PONDER_RPC_URL_1`, `PONDER_RPC_URL_10`, `PONDER_RPC_URL_130` and `PONDER_RPC_URL_8453` to override the defaults.

```sh
python3 parity/simulation/the-compact/capture_live_fork.py "$(mktemp -d)" /tmp/compact-live-blocks.json.gz
```

A negative control added one wei to the Go deposit only on replay after reopening. The original branch and the empty branch matched. The restored `deposited_token.total_supply` comparison failed with 10,000,000,000,000,001 wei against the original handler's 10,000,000,000,000,000 wei.

The first PGlite race run reached the restored branch and exhausted the test's three-minute context before readiness. The shared simulation now allows six minutes per backend. The application timeouts and the table, callback and checkpoint comparisons are the same.

The tagged module compiled all 56 packages on Go 1.25.11. Both tagged vet runs passed, including the larger optional historical archive readers.

```sh
go test -tags simulation -p 1 -run '^$' ./...
go vet -tags simulation -p 1 ./...
go test -tags 'simulation assessmentarchive superassessmentarchive' -p 1 -run '^$' ./historical
go vet -tags 'simulation assessmentarchive superassessmentarchive' -p 1 ./historical
```

PostgreSQL 14.24 and disk-backed PGlite 0.2.13 passed the Compact live fork and full 951-event history in ordinary and race modes. The final race live-fork subtests took 103.70 seconds on PostgreSQL and 209.89 seconds on PGlite. The assessment live-fork and first-block RPC cases passed on both backends in both modes. Seven log-filter cases passed, including wildcard topics on a complete contract recording and requests outside a partial recording. Both original-handler reference tests passed on the pinned upstream checkout. The production module regression runs separately.
