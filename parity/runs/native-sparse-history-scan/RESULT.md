# Uncached historical scans across disjoint source ranges

The Go in-memory history path advances directly to the next source start or buffered log height inside a merged page when no source covers the current height. The page merger still publishes continuous progress. A sampled block callback only requests matching heights inside its configured range. [Scanner](../../../runtime/source_historical_memory.go) · [Pinned upstream eligibility rule](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/sync-historical/in-memory.ts#L358-L375)

## Regression

The native test feeds three block callbacks in nonchronological registration order through `LocalSourceInMemoryEvents`. Two late ranges overlap at height `2^40`. The requester receives exactly five full block reads for six callbacks. The test checks their order, all six continuous batch ranges, the empty final batch and the final checkpoint. On parent `858f1fd0`, the acquisition scan exceeded a four-second test deadline in the per-height loop. [Go test](../../../runtime/source_historical_memory_test.go)

A second two-height test used a synchronous in-process RPC response, Go 1.25.11 on Linux, and measured only the acquisition iterator. The smaller gap held 98 uncovered heights. The larger gap held 20,250,698. Each case read two blocks and yielded two cursors.

| Uncovered heights | Parent, one observation | With range skipping, three observations |
| ---: | ---: | ---: |
| 98 | 433 µs | 180, 76, 282 µs |
| 20,250,698 | 474.5 ms | 82, 297, 195 µs |

These observations measure local scanning. The full rETH and Uniswap application benchmarks have separate workloads.

## Verification

From the Go repository, with the pinned Anvil and PGlite driver installed and `PONDER_TEST_POSTGRES` pointing to a disposable PostgreSQL instance, run the following commands.

```sh
selection='^Test(SourceHistorical(Memory.*|FactoryDrain|MergeVectors|InitialAdmission|AcquisitionFirstError|ProviderOwnership)|SourceRequiredIntervalVectors|SourceLocalHistoricalControls)$'
go test -p 1 -count=1 -timeout=10m -v -run "$selection" ./runtime
go test -race -p 1 -count=1 -timeout=10m -v -run "$selection" ./runtime
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
node --test tools/finite-historical-path-guards.test.mjs
```

From the pinned upstream checkout's `packages/core` directory, run the following command.

```sh
env -u DATABASE_URL node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/sync-historical/in-memory.test.ts
```

The native selection passed in ordinary and race modes. The path guards passed all 74 tests with the relevant archived inputs restored and verified against their SHA-256 digests. The original in-memory historical suite passed all 23 cases on the self-hosted Anvil node. The separate application check used raw RPC for the two Base ranges, the Optimism account range and Ethereum block 22,569,649. It checked the writer’s three durable scan positions and the selected rows across all six tables on PostgreSQL 14.24 and PGlite 0.2.13. The complete Ethereum trace comparison remains a separate run.
