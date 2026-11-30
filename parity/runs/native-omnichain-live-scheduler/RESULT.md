# Dual-store Omnichain live scheduling

Go projects can enable `RuntimeOptions.Live` with multiple participating chains in `historical.OpenRuntimePostgres` and `historical.OpenRuntimePGlite`. The writer samples each head, computes timestamp-based finality and admits complete blocks in global checkpoint order. It keeps one candidate header per chain. A finalized finite end releases peers from its time bound. After a fork, the writer pauses readiness, coordinates the journal rollback in both stores, and obtains the replacement and peer blocks from the canonical sources. [Go usage](../../../docs/USAGE.md#双库-omnichain-在多条链上持续追块) · [Scheduler](../../../historical/omnichain_live.go)

## Observed behavior

| Case | Assertions |
| --- | --- |
| Different head speeds, finite ends | Chain 1 starts at height 4 and chain 2 at height 2. Both write into the same business row. The first ready state includes blocks through height 2 on each chain. A replacement at 1/4 moves before the previously committed 2/3. The handler for 2/3 executes again in its new position. Both unequal ends finalize, the global safe and executed checkpoints agree, and a cold reopen adds no writes. Each chain records one latency sample for an accepted polled head. |
| Open-ended sources and a peer-only rollback | Chain 1's original block 3 was never executed. Its replacement at its parent's timestamp precedes rows already written by chain 2. A failed head read temporarily clears readiness. An observer stops the coordinated reorg after the business commit and before sync acknowledgement. SQL then contains only `1.1 2.1 1.2`. A fresh owner recovers both stores and executes the replacement before 2/2. |
| Static contract logs | Both chains register two handlers for the same ABI event. One chain disables RPC caching. A controlled head advance moves the writer from finalized history into live acquisition. On both databases the 32 callback IDs, decoded values, block identities and order match the pinned log oracle. Direct SQL matches the expected row. |
| Malformed header | A block pointing to the committed parent with an earlier timestamp fails the PostgreSQL run before the child callback. |

The first two scenarios use two HTTP JSON-RPC chain fixtures and real database transactions. The interrupted operation uses an application observer. Host power loss and database process loss during a mixed factory/CALL live replay require separate tests. [End-to-end cases](../../../historical/omnichain_live_multichain_test.go) · [Storage recovery](../native-omnichain-live-journal/RESULT.md)

## Reproduction

Use a task-owned PostgreSQL, the pinned PGlite driver and a writable test root. Run from the Go repository.

```sh
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 -v -timeout=20m -run '^TestRuntimeOmnichain(Live(MultiChain|PendingFork|Logs|InvalidTime)|PreflightBoundary)$' ./historical
done
go test -p 1 -count=1 -v -timeout=15m -run '^(TestRuntimeOmnichainSingleChain(Live|FutureStart)|TestRuntimeContinuous(Reorg|Completion)|TestRuntimeIsolatedPartialRPCOutage)$/^postgres$' ./historical
go test -p 1 -count=1 -v -run '^TestManagedOmnichainLive(Journal|Identity)$/^postgres$' ./store
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The finite shared-row, interrupted open-ended and static-log scenarios passed on both PostgreSQL and PGlite in ordinary and race runs. The invalid-time scenario passed in both modes on PostgreSQL, as did the eleven preflight cases. The neighboring PostgreSQL runner and journal selections passed. All 51 Go packages compiled, vet passed, and the three selected feature-ledger registration checks passed. Full-module ordinary and race results are tracked separately.

Two PostgreSQL negative controls used Go source overlays. Removing the shared head limit allowed chain 1 to write its third and fourth blocks before chain 2's third. Skipping the database rollback for a branch with zero locally executed orphans published a completed reorg without ever reaching the expected interruption inside the business rewind.

At pinned upstream commit `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334`, the original suites passed five selected cases on each database configuration. The selection filtered 50 other tests each time. Run from `packages/core` with the test PostgreSQL URL, then with `DATABASE_URL` unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/database/actions.test.ts src/runtime/historical.test.ts src/sync-realtime/index.test.ts -t 'revert\(|getHistoricalEvents\(\) omnichain|gets missing block|finds common ancestor'
```

These cases cover the original historical ordering, rollback and realtime ancestry behaviors. Go exercises the two-store scheduling and crash boundaries. The source test inventory and historical migration scope retain their existing counts.
