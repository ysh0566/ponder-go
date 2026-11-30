# Dual-store default multichain and Isolated historical indexing seconds

Both writers now report each chain's total, cached and newly completed time during the historical phase. The authenticated lineage supplies timestamps from the recovered cursor to the earlier of the configured end and opening finality. If the configured start precedes the cursor, the writer recovers that timestamp from the business database using the same verified snapshot as recovery. The writer uses the headers already available to the indexing run. A node can have retired the source start while still serving the headers required to resume indexing.

Each committed block advances its chain, including an empty block. Failed transaction attempts leave the reported completion at the previous commit. The historical gauges keep their final values through activation, live replay and new heads. A chain opening offline in Isolated mode can join directly in realtime, so it has no historical series for that run.

## Cases

| Case | Observation |
| --- | --- |
| Default bounded writer | Two historical blocks one second apart yield one completed second. Reopening yields one cached second and zero completed seconds per chain, including when the RPC rejects the original start height. Unconfirmed blocks still replay. |
| Isolated Anvil chains | The historical spans are 60 and 5 seconds. A failure on the first chain leaves 40 seconds committed there while the peer finishes. Reopening reports 40 cached and 20 newly completed seconds on the first chain, and 5 cached on the uncached-RPC peer. Reopening again reports both spans fully cached. |
| Transaction retries | PostgreSQL rejects a statement and a subsequent commit. During both backoff periods, the second block's one-second advance remains unreported. A successful retry records the second once. |
| Deferred Isolated chain | A chain offline at opening emits no historical series, even after it rejoins. Its online peer reports a two-second historical interval with one second recovered and one newly processed. |
| Continuous writer | An opening range entirely after finality reports three zero gauges. Live commits and replay leave those values unchanged. |

## Verification

```sh
go test -p 1 -count=1 -timeout=22m -run '^Test(Runtime(BoundedLifecycle|ContinuousFutureEnd|IsolatedFinalized|IsolatedOfflineReopen|HistoricalRetryTransactions)|FiniteHistoricalRunnerFiniteBoundary)$' ./historical
go test -race -p 1 -count=1 -timeout=22m -run '^Test(Runtime(BoundedLifecycle|ContinuousFutureEnd|IsolatedFinalized|IsolatedOfflineReopen|HistoricalRetryTransactions)|FiniteHistoricalRunnerFiniteBoundary)$' ./historical
go test -p 1 -count=1 -run '^TestManagedLivePersistence/(postgres|pglite)/numeric_generations_exact_receipts_and_closed_guards$' ./store
go test -race -p 1 -count=1 -run '^TestManagedLivePersistence/(postgres|pglite)/numeric_generations_exact_receipts_and_closed_guards$' ./store
go test -run '^$' ./...
go vet ./...
```

The upstream probe runs the pinned multichain runner and each pinned Isolated worker with different start heights and fully cached empty input intervals. It checks all three gauges for both chains and checks worker readiness. Each backend also runs the existing ten Omnichain cases. With `PONDER_UPSTREAM_ROOT` set to the pinned checkout and `PONDER_TEST_POSTGRES` set to the dedicated loopback test database, run from the Go repository root.

```sh
vitest="$PONDER_UPSTREAM_ROOT/packages/core/node_modules/.bin/vitest"
env -u PONDER_SPARSE_POSTGRES "$vitest" run --config tools/source-runtime-omnichain-sparse.config.mjs --configLoader native
PONDER_SPARSE_POSTGRES="$PONDER_TEST_POSTGRES" "$vitest" run --config tools/source-runtime-omnichain-sparse.config.mjs --configLoader native
```

Ordinary and race builds each passed all 20 selected Go cases across the historical runner and store. The two PostgreSQL retry cases also passed separately in each build with the failures injected on the second block. Two negative controls failed at the intended assertions. Publishing before commit reported one newly completed second during backoff. Discarding the restored business cursor reported zero cached seconds after reopening a one-second historical range.

The fixed upstream probe passed all 12 cases on each backend. All 51 Go packages compiled, `go vet ./...` passed, and the support suite passed 503 Node checks and 43 Python checks. Full-module ordinary and race regressions are tracked separately.

[Go Isolated recovery](../../../historical/isolated_finalized_test.go) · [Go default recovery](../../../historical/live_runtime_test.go) · [Transaction failure assertions](../../../historical/runtime_retry_wait_test.go) · [Upstream probe](../../../tools/source-runtime-omnichain-sparse.test.ts) · [Upstream multichain gauges](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/multichain.ts#L195-L237) · [Upstream Isolated gauges](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/isolated.ts#L165-L209)
