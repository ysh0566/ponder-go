# Isolated writer exit during a live reorg

Two chains run native Go block and setup handlers with separate business and sync stores. Both chains have committed block 3 when the RPC fixture replaces chain 1 from that height and advances both tips to block 4. Chain 2 has a one-second reorg window and disables RPC caching. The child records its PID, the durable operation ID and the healthy peer's last safe head, then calls `os.Exit(83)` while the runner reports that it is unavailable. PostgreSQL keeps running. The PGlite case reopens the same two data directories. [Go test](../../../historical/live_runtime_crash_test.go) · [Per-chain rollback in Ponder 0.18.2](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/isolated.ts#L689-L718)

| Child exit point | Last durable step |
| --- | --- |
| `prepare` | The sync store has recorded the rollback intent. |
| `business` | The business store has committed the rollback. |
| `ack` | The sync store has acknowledged the rollback. |

A new owner opens the same deployment. Before replay, readiness is false and the healthy chain still has its original safe checkpoint and hash. At readiness, each chain's cursor matches its canonical block 4. The sync store has acknowledged the child's operation ID and has no pending rollback. Both chains retain their setup rows. Each has exactly four block rows, and chain 1 has the replacement values at heights 3 and 4. A second reopen repeats the checks. Neither reopen invokes setup or re-executes a finalized peer block. [Business row assertions](../../../historical/isolated_live_test.go) · [Recovery procedure](../../../docs/USAGE.md#独立业务库与同步库的中断恢复)

Use Go 1.25.11, a dedicated PostgreSQL 14.24 test instance, and the PGlite 0.2.13 bridge. Set `PONDER_TEST_POSTGRES` to the test instance. Install the pinned local PGlite driver. [Driver setup](../../../docs/USAGE.md#使用本地-pglite) Keep the temporary roots private because the child specification contains the connection settings.

```sh
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -p 1 -count=1 -timeout=1h -run '^TestRuntime(IsolatedAppExit|ContinuousCrash|IsolatedLiveReorg)$' ./historical
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -race -p 1 -count=1 -timeout=1h -run '^TestRuntime(IsolatedAppExit|ContinuousCrash|IsolatedLiveReorg)$' ./historical
```

A negative control changed the Go callback to persist the orphan balance, 42, at the first replacement block. The PostgreSQL `business` test rejected the row for chain 1, height 3, which must contain 99.

The pinned upstream database test `commitBlock() isolated` passed on its in-memory PGlite backend. Its assertions check that committing a block for chain 2 leaves chain 1’s journal checkpoint intact. The process-exit scenario above is a supplementary native test. [Original assertion](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/database/actions.test.ts#L337-L406)

## Results

Each leaf ran in its own retained test root. The historical package was compiled with `go test -p 1 -c ./historical` and again with `-race`. Each binary ran with `-test.run` selecting the test, backend and phase.

| Test | Ordinary | Race |
| --- | ---: | ---: |
| Isolated writer exit | 6 passed | 6 passed |
| Existing default writer exit | 6 passed | 6 passed |
| Existing Isolated completed and interrupted reorgs | 4 passed | 4 passed |

The ten packages below passed in both modes with `-count=1`. All packages compiled and vet passed. Full ordinary and race execution for this revision remains pending.

```sh
go test -p 1 -count=1 ./abi ./bloom ./checkpoint ./events ./factory ./filter ./finality ./interval ./metrics ./values
go test -race -p 1 -count=1 ./abi ./bloom ./checkpoint ./events ./factory ./filter ./finality ./interval ./metrics ./values
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```
