# The Compact recovers a failed Ethereum deposit replay

The archived Ethereum block 21,131,315 contains The Compact’s first 0.01 ETH deposit in this fixture. The Go writer processed the deposit, retried an HTTP 503 when the chain head changed, and rolled the deposit back on an empty sibling. After a cold restart on the original chain, the test ran the deposit handler and then issued `SELECT 1 / 0` inside its transaction. The writer returned the SQL error. [Go test](../../../historical/simulation_compact_live_fork_test.go) · [Fork fixture and original snapshots](../native-the-compact-live-fork/RESULT.md)

| Stage | Ethereum cursor | Business rows across 12 tables | Allocator registrations |
| --- | --- | ---: | ---: |
| First canonical deposit | 21,131,315, original hash | 21 | 4 |
| Empty sibling and cold inspection | 21,131,315, sibling hash | 15 | 4 |
| Cold inspection after the failed replay | 21,131,314, common parent | 15 | 4 |
| Successful restart and final block | 21,131,316 | 21 | 4 |

The failed callback rolled back the account, deposited token, resource lock, two balances and account delta together. The cold control record showed one recovery and `Serving=false`. Optimism, Unichain and Base kept their expected cursors. On restart, Ethereum replayed the single Transfer callback with its original event ID. The table comparisons include every column and all rows, including registrations on all four chains. [Restart and control checks](../../../historical/simulation_archived_fork_test.go) · [Expected rows and checkpoints](../../simulation/the-compact/live-fork.json)

## Reproduce

Use a disposable PostgreSQL instance for `PONDER_TEST_POSTGRES`, the pinned PGlite driver and a new fixture root. The original handler test checks the reference rows and event IDs.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationTheCompactReplayWriteFailure$' ./historical
go test -race -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationTheCompactReplayWriteFailure$' ./historical
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/the-compact/oracle.config.mjs --configLoader native -t 'first mainnet deposit'
```

PostgreSQL 14.24 and PGlite 0.2.13 both passed the Go scenario in ordinary and race builds. The focused original-handler comparison passed. A negative PostgreSQL control deliberately expected zero allocator registrations after the failed replay. It failed at the cold inspection with four registrations present. All 57 simulation-tagged packages built and passed vet.
