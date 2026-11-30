# Multi-chain Omnichain live storage

The two managed store constructors accept complete blocks from a Go caller that has already established the cross-chain source watermark. A new multi-chain deployment records its last executed and last irreversible block checkpoints in its business control record. Bootstrap headers establish per-chain positions. Actual committed blocks establish the global journal boundaries. The default high-level live runner currently supports a single participating Omnichain chain. [Store test](../../../store/managed_live_omnichain_continuous_test.go) · [Usage](../../../docs/USAGE.md#自行提交多链-omnichain-实时区块)

## Shared business row and restart

Chains 1 and 10 write digits to the same numeric field. The original blocks produce 123. The test tries submitting an out-of-order batch and a late block at the same timestamp as a previously committed peer block. Both must fail before a handler executes. The peer confirms its block independently, but the safe journal stops at chain 1’s earlier final checkpoint.

The fork replaces chain 1’s last block. The unaffected chain’s digit 2 lies strictly between the common ancestor and the first orphan in the original execution order. After the business transaction commits the rollback and before sync acknowledgement, an observer stops the operation. A SQL query must return 1. Reopening both stores must retain the original replay targets. The replacement block has the same timestamp as the peer block and the lower chain ID. The replay must therefore produce 142. A second reopen restores the irreversible value 14, and replaying the peer produces 142 again.

The chains end at different heights. While both participate, the journal stays behind the slower final checkpoint. Once chain 1 finalizes its configured end, chain 10 can seal a later block while keeping its next block tentative. The physical row then reads 142567.

## Verification

Run from the repository with test-owned PostgreSQL and PGlite stores and a writable test root. The identity test checks that both stores bind the factory setting for this mode.

```sh
go test -p 1 -count=1 -v -timeout=14m -run '^TestManagedOmnichainLive(Journal|Identity)$' ./store
go test -race -p 1 -count=1 -v -timeout=14m -run '^TestManagedOmnichainLive(Journal|Identity)$' ./store
go test -p 1 -count=1 -v -timeout=20m -run '^(TestManagedLiveRuntimeActivation|TestManagedLiveDomainsDatabase|TestManagedLiveRecoveryFinality|TestOmnichainFinalizedPrefixActivation)$/^postgres$' ./store
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The new journal scenario passed on PostgreSQL and PGlite in ordinary and race modes. The identity check and existing planner regression selection passed in both modes. Four neighboring database tests passed in the PostgreSQL selection. The single-chain Omnichain runner tests for finite, open-ended and future starts passed on PostgreSQL, and the four Go source-stream tests passed. All 51 Go packages compiled and go vet passed. Earlier PGlite runs were killed under workspace memory pressure. The successful runs used the same fixtures with enough space available for both database processes.

Three PostgreSQL negative controls changed one production condition at a time. Disabling global order validation let both out-of-order handlers execute. Restoring the default first-orphan rollback left 12 in the physical row instead of 1. Removing the common finality cap prematurely sealed the peer at ordinal 2. Each mutation failed a separate assertion.

At the pinned upstream commit `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334`, four selected cases passed with each database configuration. They exercise block commit, two revert cases and global historical ordering. Each run filtered 21 cases. The two-store interruption and cold-open assertions run in Go.

```sh
cd packages/core
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/database/actions.test.ts src/runtime/historical.test.ts -t 'revert\(|commitBlock\(\)$|getHistoricalEvents\(\) omnichain'
```
