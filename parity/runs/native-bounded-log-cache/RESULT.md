# Finalized log cache for bounded multichain and Isolated writers

A donor indexes heights 1–3 on chain 1 and height 1 on chain 2. An independent recipient seeds both chains, closes both stores, and reopens to index heights 1–3 on both chains. Each chain registers two contract callbacks for the same event and an every-block callback. Heights 1 and 3 contain four logs each. Height 2 is empty. Both indexers use the ordinary managed Go runner with the selected ordering. [Go integration test](../../../historical/finalized_log_cache_bounded_test.go)

| Observation | Chain 1 | Chain 2 |
| --- | ---: | ---: |
| Cold donor log RPC requests | 3 | 1 |
| Reopened recipient log RPC requests | 0 | 2 |
| Ordered log callbacks checked against the source fixture | 16 | 16 |
| Block callback heights in the new business table | 1, 2, 3 | 1, 2, 3 |

The native writer verifies each finalized block against its authenticated lineage and loads static-log coverage by filter fragment at the beginning of the acquisition epoch. Missing fragments go through the ordinary RPC path. It reads stored and fetched events through the same SQL decoder. Newly fetched static-log data and its coverage commit in the same sync transaction. Persisted coverage includes empty heights. Receipt-bearing fragments retain their own identifiers, and factory discovery and trace requests use the existing acquisition path. [Block acquisition](../../../runtime/source_managed_prepared.go) · [Runner integration](../../../historical/live_runtime_completion.go)

## Reproduction

Use a dedicated PostgreSQL test database and separate task-owned PGlite business and sync directories for each deployment. The original Ponder log fixture pins the expected event checkpoints, ABI arguments and order within each chain. [Pinned source observation](../../../historical/testdata/runtime_omnichain_logonly_source_golden.json)

```sh
go test -p 1 -count=1 -run '^Test(BoundedFinalizedLogCache|BoundedRuntimeSetupAndCache|SeedFinalizedLogs)$' ./historical
go test -race -p 1 -count=1 -run '^Test(BoundedFinalizedLogCache|BoundedRuntimeSetupAndCache|SeedFinalizedLogs)$' ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The 12 Go subtests passed in both modes on PostgreSQL 14.24 and PGlite 0.2.13. The ordinary run took 252.234 seconds and the race run took 444.918 seconds. All packages compiled and `go vet -p 1 ./...` passed. An overlay that ignored loaded intervals caused both PostgreSQL orderings to issue three log requests on each chain and fail the request-count assertion.

The pinned upstream historical runtime suite ran with a local Anvil on each database. Its five selected cases passed on each backend. The remaining nine cases were outside the name filter. Run from `packages/core` in the pinned upstream checkout.

```sh
node_modules/.bin/vitest run --maxWorkers=1 src/runtime/historical.test.ts -t 'getLocalSyncGenerator|getHistoricalEventsMultichain|ignores intervals table'
```
