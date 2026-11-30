# Recovering a dual-store mixed-source fork

The default multichain Go runner recovers a factory event and child contract CALLs after a database engine exits during replacement-branch execution. A deterministic JSON-RPC fixture supplies two chains. Both first index their original branches through block 3. Chain 1 then switches to a branch with a different factory child from block 2, and both chain heads advance to block 4. The test checks the 26 original callbacks in chain order before switching branches. The CALL assertions use the pinned event decoder's expected values, names, transaction hashes and checkpoints. [Pinned trace fixture](../../../historical/testdata/factory-traces-17c6d5ba.json) · [Go scenario](../../../historical/mixed_engine_recovery_test.go)

The fault is injected while the replacement child's `Worker.mix()` callback is running in block 3. A SQL query on the callback transaction first observes its pending write. The Go process stays alive while the test stops one database process.

| Target | How the test observes the interrupted database |
| --- | --- |
| PostgreSQL server hosting both namespaces | An immediate stop of a dedicated local PostgreSQL cluster forces crash recovery. A second SQL statement in the active business transaction fails. |
| PGlite business process | The test kills the tracked child for the business directory. A second SQL statement in the active transaction fails. |
| PGlite sync process | The business transaction remains open while the test kills the tracked child for the sync directory. A callback RPC balance read that uses the sync cache fails. |

The interrupted owner reports an error and stays unready. A fresh owner opens the original stores with pending replay targets and readiness false. It replays the interrupted CALL and each expected callback after the chain's recovered cursor. The test compares their names, checkpoints and transaction hashes in chain order. A second reopen repeats the comparisons. At the end of each run, both cursors identify canonical block 4, no replay targets remain, and the business table contains exactly 29 expected rows. Chain 1 contributes its replacement factory record and nine CALLs. Chain 2 contributes its original factory record and eighteen CALLs.

This case covers one mixed-source fork and one interruption point in default multichain ordering. Mixed-source faults under Isolated ordering, continuous dual-store Omnichain recovery, other callback boundaries and host power loss remain open.

## Verification

The ordinary and race runs cover all three targets. A negative control removes only the replacement factory's business write from the Go handler. The PostgreSQL comparison detects the missing row even though the callback still runs. The pinned upstream `crash recovery` and `revert(` selection passes six cases on each database. The filter excludes 23 other cases per backend.

Set `PONDER_M45_TEST_ROOT` to a writable temporary directory. Set `PONDER_TEST_POSTGRES_BINDIR` to a local PostgreSQL installation or use `PONDER_TEST_POSTGRES_ENGINE_IMAGE` for a disposable container. PGlite requires the pinned Node driver. Run from the repository root.

```sh
go test -p 1 -count=1 -timeout=15m -v -run '^TestDualStoreMixedSourceEngineRecovery$' ./historical
go test -race -p 1 -count=1 -timeout=15m -v -run '^TestDualStoreMixedSourceEngineRecovery$' ./historical
go vet -p 1 ./...
go test -p 1 -run '^$' ./...
```

Run the upstream selection in `packages/core` at commit `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334`. The PostgreSQL run uses a dedicated cluster because the upstream harness creates and drops its own test databases. Leave `DATABASE_URL` unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/database/index.test.ts src/database/actions.test.ts -t 'crash recovery|revert\('
```
