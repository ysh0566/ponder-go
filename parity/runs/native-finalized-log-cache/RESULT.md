# Rebuilding a Go deployment from finalized static logs

Two Omnichain deployments have different build IDs, Go handler sets, business tables and sync stores. A completed donor is closed and reopened. A fresh recipient requests cached static logs for chain 1 and fetches chain 2 from its own RPC. After closing both deployments, the recipient reopens its stores and runs its own handlers. [Integration test](../../../historical/finalized_log_cache_test.go)

| Check | Expected observation |
| --- | --- |
| Canonical chain | A different block at the donor’s original finalized height rejects the import. |
| Cancellation | A concurrent Run reports busy. Closing the donor cancels the operation. Reopening the donor allows retry. |
| Cache conflict | A pre-existing conflicting log survives. The target transaction leaves zero block, transaction, receipt and interval rows. |
| Independent deployment | Before Run the recipient has zero business rows, indexing batches and activations. Both runs deliver all 32 ordered callbacks from the pinned source fixture. The new handler also creates a deployment-specific row. |
| Warm and cold paths | After two successful imports and a cold reopen, chain 1 makes zero log RPC requests and chain 2 makes at least one. |

The limit on reuse is the intersection of the two declared chain ranges and the donor’s original finalized height. Coverage is selected from the donor’s stored intervals for the recipient’s static log filters. The reader uses a repeatable-read snapshot and streams each protocol table in batches of up to 128 records. A destination transaction commits those records and their coverage together. Both databases retain their own deployment identities and recovery ledgers. [Go API](../../../historical/finalized_log_cache.go) · [Storage implementation](../../../store/finalized_log_cache.go)

## Verification

| Engine | Go integration test | Go race detector | Pinned sparse-cache probe |
| --- | ---: | ---: | ---: |
| PostgreSQL 14.24 | 7.55 s | 15.72 s | 7 selected cases passed |
| PGlite 0.2.13 | 56.44 s | 62.01 s | 7 selected cases passed |

All 53 Go packages compiled and passed vet. A negative control omitted the destination commit. The native PostgreSQL test then observed one log RPC request on each chain and failed its warm-chain assertion. The timings above apply to the integration case. The full-length application benchmarks remain pending.

## Reproduction

Use a disposable PostgreSQL instance and separate PGlite directories. The source fixture comes from the pinned Ponder 0.18.2 checkout. A separate sparse-cache probe exercises the pinned source’s receipt of events from populated intervals. [Source observations](../../../historical/testdata/runtime_omnichain_logonly_source_golden.json) · [Sparse-cache probe](../../../tools/source-runtime-omnichain-sparse.test.ts)

```sh
go test -p 1 -count=1 -run '^TestSeedFinalizedLogs$' ./historical
go test -p 1 -race -count=1 -run '^TestSeedFinalizedLogs$' ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

Run the seven upstream probe cases on each backend with the pinned dependencies available to the probe module.

```sh
vitest="$PONDER_UPSTREAM_ROOT/packages/core/node_modules/.bin/vitest"
env -u PONDER_SPARSE_POSTGRES "$vitest" run --config tools/source-runtime-omnichain-sparse.config.mjs --configLoader native -t 'active chains|overlapping ranges'
PONDER_SPARSE_POSTGRES="$PONDER_TEST_POSTGRES" "$vitest" run --config tools/source-runtime-omnichain-sparse.config.mjs --configLoader native -t 'active chains|overlapping ranges'
```
