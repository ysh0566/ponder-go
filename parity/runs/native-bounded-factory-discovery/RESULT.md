# Factory discovery in finalized per-block backfills

A managed Go indexer using default multichain or Isolated ordering can import factory registrations before its first run. The donor's original finalized header is checked on the recipient's node. The per-block historical runner loads the scan intervals once per acquisition epoch. Starting at the configured discovery height, it reuses the contiguous interval common to all parent addresses and capped at the configured discovery end. A child joins the active filter at its recorded birth height. A fresh per-block scan checks every returned factory log against the selected block number and hash and rejects removed logs before admitting any registrations from that response. A successful scan commits the registrations and the covered interval together. [Go example](../../../docs/USAGE.md#为已确认的历史回填复用工厂子地址) · [Acquisition](../../../runtime/source_managed_prepared.go) · [Donor verification](../../../store/finalized_factory_cache.go)

## Two-chain comparison

Two independent HTTP RPC histories contain a factory registration at block 2 and child and decoy logs on both sides of registration. The donor scans blocks 1–3 for both parent addresses. A fresh deployment imports the cached chain and closes. The fixture shortens one recipient parent interval to blocks 1–2 before reopening. The other chain has caching disabled.

The test records each ranged factory request and reads the final business table. It requires the cached chain to request only block 3, the uncached chain to request blocks 1, 2 and 3, and business rows for the registered child at heights 2, 3 and 4 on both chains. Factory discovery ends at height 3. Already registered children remain eligible at height 4. Existing durable cursor and live fork reconstruction retain their hash-based RPC checks. [Database test](../../../historical/finalized_factory_bounded_test.go) · [Existing Omnichain comparison](../native-finalized-factory-discovery/RESULT.md)

## Reproduction

Use the task-owned PostgreSQL and PGlite test environments and Anvil for the existing Omnichain selection. Run each Go selection once with the ordinary compiler and once with the race detector.

```sh
go test -p 1 -count=1 -run '^TestManagedFactory' ./runtime
go test -p 1 -count=1 -run '^TestSeedBoundedFactoryDiscovery$' ./historical
go test -p 1 -count=1 -run '^TestSeedFinalizedFactoryDiscovery$' ./historical
go test -p 1 -count=1 -run '^TestBoundedFactoryFinalizedBirth$' ./historical
```

For the upstream sync-store comparison, run the following selection on each database from the pinned checkout's `packages/core` directory.

```sh
node_modules/.bin/vitest run --maxWorkers=1 src/sync-store/index.test.ts \
  -t 'ChildAddresses|getIntervals.*(factory_log rows exist|when factory identity changes)|insertIntervals.*preserves fragments'
```

## Verified results

Go revision `61c96da631e450359ba11e0294e1dd4647ef7b13` passed the following selections.

| Go selection | Ordinary | Race detector |
| --- | ---: | ---: |
| Runtime factory checks, including cached birth heights and RPC block identity | 33 | 33 |
| Seeded two-chain backfill, two orderings on PostgreSQL and PGlite | 4 | 4 |
| Existing finalized Omnichain import on both databases | 2 | 2 |
| Existing bounded factory registration at finality on both databases | 2 | 2 |
| **Passed cases** | **41** | **41** |

All 53 packages passed `go build -p 1 ./...` and `go vet -p 1 ./...`. The pinned source sync-store selection passed eight cases on PostgreSQL and eight on PGlite. Each selection excluded 30 other source cases by name.

Four local negative controls checked the assertions. Trusting just one parent, ignoring the configured discovery end, accepting registrations from before the configured discovery start, or accepting logs from a different block caused the corresponding tests to fail. Disabling the log identity check also failed the removed-log case.

The initial concurrent PGlite Omnichain race run encountered a host memory kill. The isolated rerun passed on the reported revision. The complete ordinary and race module runs are tracked separately from these feature results.
