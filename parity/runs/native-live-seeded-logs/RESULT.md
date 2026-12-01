# Finalized log cache on startup of a live Go indexer

A new live deployment can call `RuntimeRunner.SeedFinalizedLogs` before its first run. Historical acquisition loads static-log coverage from the sync database for cache-enabled chains. The recipient verifies the donor's opening finalized header and acquires its own canonical block headers. Its handlers rebuild the business tables. The realtime reader and replacement-branch replay continue to acquire events from the node. [Go usage](../../../docs/USAGE.md#为新部署复用已确认的静态日志缓存) · [Historical block acquisition](../../../historical/live_runtime_completion.go)

## Open-ended indexer on Anvil

The donor indexes a Ping event at height 1 and an empty block at height 2. The recipient uses an open-ended contract source and a reorg window of one. At height 3 it imports the donor's cache, closes both deployments, and starts with a new owner. Its Go handler checks the ABI-decoded value before storing the event height and block hash. Anvil's canonical block hashes supply the expected values.

| Stage | Business rows by height |
| --- | --- |
| Before the fork | The original hashes at heights 1 and 3 |
| After replacing height 3 with an empty block and mining a new Ping | The original hash at height 1 and the replacement branch's hash at height 4 |

The test stops the open-ended process once the block at height 5 commits. It checks that the runner recorded exactly one reorg and made zero log RPC calls for heights 1 and 2, including the cached empty height. The recorder checks both hash-addressed requests and range queries. The three orderings run on PostgreSQL and PGlite. [Anvil test](../../../historical/finalized_log_cache_live_test.go)

## Two-chain Omnichain handoff

One chain imports finalized logs through height 1. A peer with RPC caching disabled reads its logs from the node. After the heads advance and the run finishes, the test checks every recorded log request, including hash-addressed reads. The seeded chain made zero requests covering height 1, and the uncached chain requested it. The test checks the merged callbacks and compares the complete business table with the pinned Ponder observation. [Mixed-cache test](../../../historical/omnichain_live_multichain_test.go) · [Pinned observation](../../../historical/testdata/runtime_omnichain_logonly_source_golden.json)

## Reproduction

All six open-ended Anvil cases and both seeded two-chain cases passed in ordinary and race mode on PostgreSQL 14.24 and PGlite 0.2.13. Both unseeded two-chain controls passed in each mode. All Go packages compiled and `go vet` passed. A combined run exhausted host memory during the seeded PGlite case. Running the cases in separate processes completed the checks.

Use the repository test environment with Anvil, a dedicated PostgreSQL database, PGlite and task-owned fixture directories.

```sh
for ordering in multichain experimental_isolated omnichain; do
  go test -p 1 -count=1 -run "^TestLiveFinalizedLogCache$/./^${ordering}$" ./historical
  go test -race -p 1 -count=1 -run "^TestLiveFinalizedLogCache$/./^${ordering}$" ./historical
done
for name in TestRuntimeOmnichainLiveLogOnlyHistory TestRuntimeOmnichainLiveLogs; do
  go test -p 1 -count=1 -run "^${name}$" ./historical
  go test -race -p 1 -count=1 -run "^${name}$" ./historical
done
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

Disabling historical cache reads for live writers made each Anvil ordering request the two warmed heights again. In the two-chain run, both chains requested height 1. Each affected PostgreSQL case failed its request-count assertion with that change.

The pinned Ponder 0.18.2 comparisons run in `packages/core` with a local Anvil. On each database, five selected historical cases and eight selected realtime cases passed. The runner selected cases by name with these commands.

```sh
node_modules/.bin/vitest run --maxWorkers=1 src/runtime/historical.test.ts -t 'getLocalSyncGenerator|getHistoricalEventsMultichain|ignores intervals table'
node_modules/.bin/vitest run --maxWorkers=1 src/sync-realtime/index.test.ts -t 'handleReorg|handleBlock\(\) block event with log|sync\(\) requests logs with address'
```
