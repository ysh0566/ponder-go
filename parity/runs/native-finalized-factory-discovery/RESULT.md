# Factory discovery reuse in finalized Omnichain backfills

An idle Go deployment can seed a fresh finalized Omnichain writer with child registrations and their discovery interval. The cache key includes the chain, parent, event selector, child-address location and discovery bounds. Only the interval containing the first discovery height qualifies. The verified opening finality, the first gap and the discovery end bound the prefix. The recipient assigns its own local factory ID and rejects conflicting registrations before committing the interval. [Store implementation](../../../store/finalized_factory_cache.go) · [Go usage](../../../docs/USAGE.md#为已确认的-omnichain-回填复用工厂子地址)

Two Anvil chains emit a factory registration and transactions on both the registered child and a decoy. The donor first opens with a 30-second reorg window and finalized height four. After both chains advance, it reopens, processes height five and publishes five events in cross-chain order. Its first recipient imports registrations through height four. Removing the imported birth while retaining that recipient's scan interval produces a conflict on the next import.

The donor test fixture then preserves discovery intervals for heights 1–2 and 4–5 on chain 101 and inserts a decoy registration on the later interval. A second fresh recipient initially has an extra registration at height one, which causes the import to roll back. After clearing that test conflict, importing twice leaves a single child born at height two and an interval covering heights 1–2.

The recipient closes and reopens before backfill. Its handler checks each transaction hash against the independently mined child transaction and writes the event to SQL. The five callbacks match the donor's order. RPC counters check that the recipient skips the factory lookup for the imported prefix, requests later heights on the same chain and queries the other chain, which has caching disabled. [End-to-end Go test](../../../historical/finalized_factory_cache_test.go)

## Reproduction

Use PostgreSQL 14.24, PGlite 0.2.13 and Anvil 1.8.5 with fresh test-owned databases. Run the following Go selections in ordinary mode and with `-race`.

```sh
go test -p 1 -v -count=1 -run '^TestSeedFinalizedFactoryDiscovery$' ./historical
go test -p 1 -v -count=1 -run '^TestSeedFinalizedRPCResults$' ./historical
go test -p 1 -v -count=1 -run '^TestSeedFinalizedLogs$' ./historical
```

From `packages/core` in the pinned Ponder 0.18.2 checkout, run the source selection on each backend.

```sh
node_modules/.bin/vitest run --maxWorkers=1 src/sync-store/index.test.ts -t 'ChildAddresses|getIntervals.*(factory_log rows exist|when factory identity changes)|insertIntervals.*preserves fragments'
```

## Selected results

| Selection | Ordinary Go cases passed | Race Go cases passed |
| --- | ---: | ---: |
| Factory discovery import on PostgreSQL and PGlite | 2 | 2 |
| Existing finalized callback RPC import on both backends | 2 | 2 |
| Existing finalized static-log import on both backends | 2 | 2 |

All six selected cases passed in both modes, with zero skips. All 53 Go packages compiled, and `go vet -p 1 ./...` passed. Eight selected source sync-store cases passed on each backend. The first combined Go run lost a PGlite process to the test host's memory limit. Each final case ran in a separate process with a fresh database.

Four temporary SQL mutations failed the PostgreSQL end-to-end case. Ignoring opening finality imported height five, bridging the scan gap imported the decoy, accepting an extra target registration admitted a conflicting recipient, and accepting a missing registration extended a previously certified scan.
