# Canceling a submitted PGlite transaction statement

Canceling the Go context after sending a statement can return control to the transaction caller while PGlite is still executing. The Go driver keeps the only connection, drains the preceding reply and rolls back the entire transaction. Commit with a fresh context reports the original cancellation. Explicit rollback waits for cleanup. A failed rollback prevents reuse of that connection. The same cancellation behavior applies to the public read-only query path. Direct autocommit operations and a final COMMIT already sent to the engine wait for their database outcome. [Driver](../../../store/backend.go) · [Public queries](../../../store/reorg.go) · [Usage](../../../docs/USAGE.md#使用本地-pglite)

## Cancellation during computation

On Linux with PGlite 0.2.13, a probe began a transaction and ran the following statement. The parent process sampled the engine's user CPU counter in `/proc/<pid>/stat` and canceled the statement after five additional ticks. It then called Commit with a live context and queried the table from the same backend.

```sql
CREATE TABLE probe(total bigint);
-- In an explicit transaction, with a separately cancelable context
INSERT INTO probe SELECT sum(n) FROM generate_series(1,8000000) s(n);
```

| Revision | Statement after cancellation | Commit with fresh context | Persisted rows |
| --- | --- | --- | ---: |
| Parent `2c56aed4` | Returned success after 6.66 s | Succeeded | 1 |
| With the change | Returned context cancellation after 33.505 µs | Reported cancellation after rollback at 11.58 s | 0 |

These timings are single observations. The engine continued running during the background cleanup. A separate run of the pinned upstream probe set `statement_timeout` to 5 ms and received the complete sum after 1,861 ms. Interrupting the actual engine computation remains open. [Pinned factory probe and reproduction command](../native-pglite-queued-cancel/RESULT.md)

## Regression checks

The Go tests hold a tagged reply on the bridge's stdout after the real database has executed the statement. They check cancellation before the caller sees the reply, rejection of further writes, ownership of the connection until rollback, the original cancellation cause on commit, subsequent query results and zero persisted rows after reopening a directory database. A transport failure during rollback is reported to the caller. Restoring the parent driver and read-only query path caused both transaction variants and the public read-only case to fail while waiting for the held reply. [Tests](../../../store/pglite_context_test.go)

```bash
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 -run '^Test(PGliteQueuedCancellation|PGliteTransactionQueue|PGliteSubmittedCommit|PGliteSubmittedStatementCancellation|PGliteSubmittedReadOnlyCancellation|PGliteCanceledRollbackFailure|PGliteCancelledCommit|PGliteStore|BridgeStartupReportsProcessFailure)$' ./store
  go test $mode -p 1 -count=1 -run '^(TestPostgresStore|TestDatabaseNotifications|TestUpstreamLiveQueryNotify|TestDatabaseEngineRecovery)$' ./store
  go test $mode -p 1 -count=1 -run '^(TestSQLValidationHTTP|TestSQLCacheCancellation|TestSQLCacheRetriedAfterLastReaderLeaves|TestSourceGraphQLRelations)$' ./query ./graphql
done
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

All three selections passed with and without the race detector. They included live PostgreSQL 14.24 and PGlite 0.2.13. All 51 Go packages compiled and vet passed on Go 1.25.11. The separate repository checks passed 503 Node and 43 Python tests. Full-module ordinary and race runs are tracked separately.
