# Isolated dual-store recovery during a replacement CALL

The Go Isolated runtime indexes two chains using separate business and sync stores. The fixture provides canonical and replacement blocks, factory registration logs, child contract CALL traces and receipts. Chain 1 has a long reorg window. Chain 2 finalizes independently with a window of one block. The callbacks write the event height into an account table keyed by chain ID and event identity. The pinned trace fixture supplies the expected arguments, return values, transaction hashes and checkpoints. [Go scenario](../../../historical/mixed_engine_recovery_test.go) · [Trace fixture](../../../historical/testdata/factory-traces-17c6d5ba.json)

After both chains reach block 3, chain 1 forks from block 2 and discovers a different child. Both heads advance to block 4. The test reads chain 2's committed rows through the business reader as the writer pauses and again when the rollback completes. The cursor, safe head and callback transcript for chain 2 must remain identical across that rollback. Its factory registration and the six CALLs in block 2 must already be safe.

Inside the replacement child's `Worker.mix()` callback at block 3, a SQL read first observes the pending business write. Each run then stops one database process.

| Process | Observed failure |
| --- | --- |
| Dedicated PostgreSQL server hosting both namespaces | A second SQL query in the callback fails. The server restarts on the existing data directory. |
| PGlite business process | The query fails in the interrupted transaction. |
| PGlite sync process | A balance RPC read using the sync cache fails. |

The interrupted writer reports an error and stays unready. Before starting the next run, the test checks the peer's committed rows at its recovered cursor. Two consecutive reopens compare the canonical callback sequence for each chain from its actual cursor, including the interrupted replacement CALL on the first reopen. Both business partitions must contain precisely the expected keys and heights. There are 10 rows on the replacement branch and 19 on the healthy chain. Both cursors must identify canonical block 4, with no replay targets outstanding.

A PostgreSQL negative control changed only the height of the healthy chain's factory registration to zero. The callback transcript still matched. The SQL comparison at the pause rejected the incorrect row before rollback proceeded.

## Reproduction

Supply a writable `PONDER_M45_TEST_ROOT`, the pinned PGlite driver and either `PONDER_TEST_POSTGRES_BINDIR` or `PONDER_TEST_POSTGRES_ENGINE_IMAGE` for the disposable PostgreSQL server. Run from the repository root.

```sh
selection='^TestDualStore(Isolated)?MixedSourceEngineRecovery$'
go test -p 1 -count=1 -timeout=25m -v -run "$selection" ./historical
go test -race -p 1 -count=1 -timeout=12m -v -run "$selection/^postgres$" ./historical
go test -race -p 1 -count=1 -timeout=30m -v -run "$selection/^pglite$" ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

All six Go engine-failure cases passed in ordinary mode and all six passed under the race detector. All 51 Go packages compiled, go vet passed, and the 74 evidence checks passed.

The upstream selection covers isolated block commits, reverts including a composite primary key, and four crash recovery cases. Run it in `packages/core` at commit `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334` with its pinned Anvil. Use a dedicated PostgreSQL cluster and repeat with `DATABASE_URL` unset for PGlite. Seven selected cases passed on each engine, with 22 unrelated cases filtered out.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/database/actions.test.ts src/database/index.test.ts -t 'commitBlock\(\) isolated|crash recovery|revert\('
```
