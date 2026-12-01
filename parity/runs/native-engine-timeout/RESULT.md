# Statement timeouts in Go and Ponder 0.18.2

Go at `f374a1d9c034ca9d58338d552957b3e80162f1cb` and the pinned upstream use PGlite 0.2.13. Both accepted a 25 ms statement timeout and completed the same CPU-bound write. Native PostgreSQL 14.24 canceled it with SQLSTATE `57014`. This engine limitation applies to Go indexers and to the original PGlite backend. [SQL workload](workload.sql) · [Go probe](probe.go) · [Upstream probe](upstream.cjs)

Each probe opened a transaction, created a temporary table, inserted a marker with value 7 and made a savepoint. It read back the effective timeout before running the write. The query summed three million integers and returned the inserted value as text. The zero-timeout control produced `4500001500000` on all three backends. After each attempt the probe explicitly rolled back to the savepoint and verified that exactly the marker remained. Each probe committed and successfully issued a new query.

| Client and database | Timeout off | Timeout 25 ms | Timed write |
| --- | ---: | ---: | --- |
| Go, PostgreSQL 14.24 | 179 ms | 25 ms | SQLSTATE `57014` |
| Go, PGlite 0.2.13 | 306 ms | 345 ms | Full sum returned |
| Ponder 0.18.2, PGlite 0.2.13 | 375 ms | 285 ms | Full sum returned |

These are single elapsed-time observations. With the Go race detector, PostgreSQL canceled the write at 25 ms and PGlite returned the full sum after 360 ms. A separate Go context can return control to a caller waiting on an explicit transaction statement. Its background rollback holds the PGlite connection until the engine finishes. [Context cancellation during computation](../native-pglite-submitted-cancel/RESULT.md)

The 13 selected Go context and connection-reuse cases passed in both ordinary and race modes. The first ordinary run lost the embedded engine to a host memory kill during transaction-queue startup. All three queue cases passed when run separately.

## Reproduction

Run the Go commands from this directory. Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL connection string and `PONDER_UPSTREAM` to the absolute path of the pinned checkout with its dependencies installed. The probe uses a connection-local temporary table.

```sh
go run probe.go postgres
go run probe.go pglite
go run -race probe.go postgres
go run -race probe.go pglite
```

Run the upstream probe from the pinned checkout's `packages/core` directory. Set `PONDER_GO_ROOT` to the Go checkout.

```sh
node_modules/.bin/tsx --tsconfig tsconfig.json \
  "$PONDER_GO_ROOT/parity/runs/native-engine-timeout/upstream.cjs"
```

From the Go checkout, run the context and connection-reuse controls with the same pinned PGlite installation.

```sh
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 \
    -run '^TestPGlite(QueuedCancellation|TransactionQueue|CancelledCommit|SubmittedCommit|SubmittedStatementCancellation|SubmittedReadOnlyCancellation|CanceledRollbackFailure)$' ./store
done
```
