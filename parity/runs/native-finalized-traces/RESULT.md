# Finalized CALL and native transfer reuse

A fresh dual-store Go deployment can import historical contract CALL and account transfer coverage from an idle deployment before running its own handlers. The receiver verifies the donor's original finalized header using its own node. Coverage is clipped to the common chain range and the donor's opening finality. Protocol rows, receipt-compatible fragments and applicable factory discovery prefixes commit together in the receiving sync database. [Go usage](../../../docs/USAGE.md#为新部署复用已确认的调用轨迹) · [Import implementation](../../../store/finalized_log_cache.go)

## Database checks

Two Anvil chains mined distinct timestamp schedules. On each chain the cold deployment requested two blocks of traces. The recipient imported chain 101 twice, closed both writers, reopened and reproduced all 14 business rows. It requested zero trace blocks on chain 101 and two on chain 202. The row assertions cover the call arguments and return value, transfers of 10 and 13 wei, block and transaction callbacks and successful receipt status. The checks cover default multichain, Isolated and Omnichain on PostgreSQL and PGlite. [Integration test](../../../historical/finalized_trace_cache_test.go)

The factory fixture inserts a conflicting trace in the recipient. The import fails and preserves the original row. No block, transaction, receipt, factory child or fragment interval from the import survives. After removing the conflict, the recipient imports again, matches the upstream callback fixture, fetches only height 4 on the seeded chain and fetches heights 1–4 on the unseeded chain. A separate PostgreSQL run gave the donor receipt-free coverage and required receipts on the recipient. Both chains fetched all four heights. [Upstream-derived factory events](../../../historical/testdata/factory-traces-17c6d5ba.json)

## Verification

Product revision `0d06ebee38b84af8a63349ac1536215f955312bd` built and passed `go vet` across 53 packages. The filter and factory-runtime selection passed 52 leaf cases in each of ordinary and race mode. The PostgreSQL selection passed six in each mode, including the existing log-import and account-event regressions. On PGlite the four trace-import cases ran individually with fresh data directories in each mode.

```sh
go build -p 1 ./...
go vet -p 1 ./...
go test -p 1 -count=1 -run '^Test(ManagedFactory|UpstreamFragments|SourceRequiredIntervals)' ./filter ./runtime
go test -p 1 -count=1 -run '^Test(SeedFinalizedTraces|SeedFactoryTraceCoverage|SeedFinalizedLogs|OmnichainStaticAccountEvents)$/^postgres$' ./historical
for order in multichain experimental_isolated omnichain; do
  go test -p 1 -count=1 -run "^TestSeedFinalizedTraces$/^pglite$/^${order}$" ./historical
done
go test -p 1 -count=1 -run '^TestSeedFactoryTraceCoverage$/^pglite$' ./historical
```

The test commands were repeated with `-race`. Three temporary PostgreSQL source overlays checked the failure assertions. Omitting trace-row copying lost the seeded chain's CALL and both transfers. Bypassing coverage made two extra trace requests. Omitting factory discovery prefixes caused the recipient to request the seeded factory's finalized heights again.

Ponder 0.18.2 at `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334` passed the 20 selected sync-store cases on each database. Vitest excluded 18 other cases with the name filter. [Upstream assertions](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/sync-store/index.test.ts)

```sh
cd ../ponder-upstream/packages/core
node_modules/.bin/vitest run --maxWorkers=1 src/sync-store/index.test.ts -t 'insertTraces|getIntervals|insertIntervals|ChildAddresses|getEventData'
```

The current full-module ordinary and race runs are tracked separately. This focused run adds native Go coverage and keeps the pinned upstream mapping counts unchanged.
