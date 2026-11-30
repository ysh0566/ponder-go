# Dual-store Omnichain recovery during cross-chain CALL replay

Two chains discover a contract through a factory log and index calls to the child. Each callback writes its business row and appends its name, checkpoint and transaction hash to a row shared by both chains in the same transaction. Chain 1 forks at block 2 after both chains have processed block 3. The fixture supplies the original branch on chain 2 and the replacement branch on chain 1. [Go scenario](../../../historical/omnichain_mixed_engine_test.go) · [Engine interruption harness](../../../historical/mixed_engine_recovery_test.go) · [Pinned trace fixture](../../../historical/testdata/factory-traces-17c6d5ba.json)

The writer pauses, rewinds the peer's committed suffix and records its replay target. The test reads the shared row at the pause and after rollback, comparing it with the source events sorted by checkpoint. Each run interrupts a block 3 `Worker.mix()` callback only after its SQL read sees the pending business write.

| Process stopped | Replacement child CALL on chain 1 | Peer child CALL on chain 2 |
| --- | --- | --- |
| Dedicated PostgreSQL server hosting both namespaces | Next callback SQL query fails | Next callback SQL query fails |
| PGlite business process | Next callback SQL query fails | Next callback SQL query fails |
| PGlite sync process | Cache-backed balance read fails | Cache-backed balance read fails |

The failed run stays unready. On the first cold reopen, the test reads the shared row at the recovered global checkpoint before starting any callback. It then advances both heads beyond the reorg window and checks that the interrupted CALL executes again. A second reopen checks the finalized result. Both runs require the canonical block 4 hash on each chain, equal safe and committed global checkpoints, and zero pending replay targets.

The business table contains exactly 10 rows from the replacement branch and 19 from the peer. The shared row contains the complete canonical callback sequence. The sync store contains the replacement child birth on chain 1 and the original child birth on chain 2, both at block 2. Every stored receipt must refer to a canonical block and every matched CALL must have its transaction receipt.

Two PostgreSQL negative controls exercised different comparisons. Omitting the peer's recovered block 3 callbacks from the shared row failed the sequence comparison. Replacing the cached child on chain 1 with the orphaned address failed the factory-birth comparison. Both controls preserved the ordinary callback business writes.

## Reproduction

Use a writable `PONDER_M45_TEST_ROOT`, the pinned PGlite driver and either `PONDER_TEST_POSTGRES_BINDIR` or `PONDER_TEST_POSTGRES_ENGINE_IMAGE` for a disposable PostgreSQL instance. Run from the Go repository root.

```sh
selection='^TestDualStoreOmnichainMixedSourceEngineRecovery$/^(replacement|peer)$'
for backend in postgres pglite; do
  go test -p 1 -count=1 -timeout=22m -v -run "$selection/^$backend$" ./historical
  go test -race -p 1 -count=1 -timeout=22m -v -run "$selection/^$backend$" ./historical
done
go test -p 1 -count=1 -timeout=18m -run '^TestDualStore(Isolated)?MixedSourceEngineRecovery$' ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
node --test tools/finite-historical-path-guards.test.mjs
```

All six new engine-loss scenarios passed both in ordinary mode and under the race detector. All six neighboring default and Isolated engine cases passed in ordinary mode. All 51 packages compiled, go vet passed and all 74 evidence checks passed.

The Go CLI also generated and built a fresh default ERC-20 project against this checkout. Using the [quick start](../../../docs/USAGE.md#生成一条可索引的日志), the project indexed the demo contract on local Anvil into a dedicated PostgreSQL namespace. Its readiness endpoint returned 200 at block 1. Its SQL endpoint returned balances of −25 for the zero address and 25 for the deployer. Both original Go end-to-end application scenarios, ERC-20 mint and factory swap, passed on PostgreSQL and PGlite with and without the race detector (`go test [-race] -p 1 -count=1 -run "^TestSourceApplications$" ./runtime`).

The upstream comparison exercises crash recovery, database reverts and realtime common-ancestor detection. Run in the upstream `packages/core` directory at commit `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334` with the pinned Anvil. Run once with a dedicated PostgreSQL URL and once with `DATABASE_URL` unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/database/index.test.ts src/database/actions.test.ts src/sync-realtime/index.test.ts -t 'crash recovery|revert\(|finds common ancestor'
```

Seven upstream cases passed on each engine, with 52 cases outside the selection. The Go regression covers database process loss while replaying factory-child CALLs. Host power loss and interruptions during mixed account callbacks remain open.
