# ERC-20 recovery during live indexing

The Go simulation replays the 2,001 Ethereum mainnet headers and 4,970 Adventure Gold events from the pinned Ponder 0.18.2 reference application. Its recorded end remains block 13,147,000. The RPC initially exposes historical blocks through 13,145,019. The Go runner's readiness callback then publishes more of the archive as new head data. PostgreSQL and a persistent PGlite directory use the same schedule.

| Stage | Assertion |
| --- | --- |
| Live RPC outage | The first full read of block 13,145,021 fails and the indexer retries that height. |
| Database error | Block 13,145,159 has three events. The first commits. The second handler writes its business rows, then runs a statement that fails with SQLSTATE `22012`. The indexing run exits. Both fault heights are in the upstream seeded RPC schedule. The SQL error is an additional test injection. |
| Cold reopen | A new database connection or PGlite process reads the same deployment. Its stored header is 13,145,159 and its business checkpoint matches the first event. A newly compiled Go indexer dispatches the second and third events in order. |
| Live completion | After the replay reaches readiness, the RPC advances to 13,147,000. Both the saved header and business checkpoint reach this height. The Go results match all 6,925 upstream rows by primary key across the account, allowance, transfer and approval tables. |

The archive replays recorded mainnet data. This scenario uses a fixed failure schedule, a canonical chain, and a zero-block reorg window. It exercises an indexing run exiting on a database error and a cold reopen of the same deployment. Other schedules, chain forks and host power loss remain separate validation work.

A negative control acknowledged the interrupted event after reopening but skipped its business writes. Recovery reached the ending height, while the account comparison failed and the transfer table contained 3,756 rows instead of 3,757.

## Verification

On Go 1.25.11, ordinary and race builds passed the new live-restart scenario on PostgreSQL 14.24 and PGlite 0.2.13. The historical control also passed on both backends in both builds, for 32 table comparisons across the two scenarios. The pinned upstream oracle independently reproduced its recorded data and the 39 scheduled initial RPC failures. The three-chain WETH historical regression passed on PostgreSQL. All 51 Go packages compiled, vet passed with the simulation build tag, and the support suite passed 503 Node checks and 43 Python checks. The full-module regressions run separately.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL server and install the pinned PGlite driver. To also recreate the reference tables for comparison, set `PONDER_UPSTREAM` to the fixed Ponder 0.18.2 checkout with its core and simulation dependencies installed.

```sh
go test -tags simulation -p 1 -count=1 -v -timeout=1h -run '^TestSimulationReferenceERC20(LiveRestart)?$' ./runtime
go test -tags simulation -race -p 1 -count=1 -v -timeout=1h -run '^TestSimulationReferenceERC20(LiveRestart)?$' ./runtime
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/reference-erc20/oracle.config.mjs --configLoader native
```

[New live restart test](../../../runtime/simulation_erc20_live_test.go) · [Historical simulation and table checks](../../../runtime/simulation_erc20_test.go) · [Archive provenance and reference table hashes](../native-seeded-erc20/RESULT.md)
