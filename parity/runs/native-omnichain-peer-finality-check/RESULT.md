# Error reporting while waiting for Omnichain finality

During a bounded dual-store opening, the runtime checks each available end and setup block against the current snapshot. A pending height on one chain can coexist with an RPC failure or an invalid header for a height that is already finalized. The constructor returns that error before opening storage. When the snapshot contains only pending heights and valid headers, it waits for the next poll. [Go usage](../../../docs/USAGE.md#等待双库-omnichain-的区间最终确认)

Three HTTP regression cases use a first chain at height two with a configured end at three. In one case, the second chain returns HTTP 400 for its finalized end block. In another, it returns block two when asked for block three. In the third, the first chain returns block two when asked for its finalized setup block at height one. All three cases hit the context deadline on the parent revision. Each case checks that storage stays closed and the compiled build session can be acquired again. [Admission tests](../../../historical/omnichain_finality_wait_test.go)

Both ordinary and race runs passed 35 focused Go cases, including the three regression cases, real PostgreSQL 14.24 and PGlite backfill and restart. The same source tree compiled all 51 Go packages and passed `go vet ./...`, 503 Node checks and 43 Python checks. With the pinned Ponder 0.18.2 implementation, all six finality tests and the selected historical Omnichain test passed.

```sh
selection='^(TestRuntimeOmnichainFinalityWaitAdmission|TestRuntimeOmnichainPreflightBoundary|TestRuntimeOmnichainSetupFinality|TestRuntimeIsolatedPreflight|TestRuntimeRejectsHistoricalOptions|TestRuntimeOmnichainFinalityWait|TestRuntimeOmnichainSetupLineage)$'
go test -count=1 -run "$selection" ./historical
go test -race -count=1 -run "$selection" ./historical
go test -run '^$' ./...
go vet ./...
# From the pinned packages/core directory
node_modules/.bin/vitest run --maxWorkers=1 src/utils/finality.test.ts
node_modules/.bin/vitest run --maxWorkers=1 src/runtime/historical.test.ts -t 'getHistoricalEvents\(\) omnichain'
```
