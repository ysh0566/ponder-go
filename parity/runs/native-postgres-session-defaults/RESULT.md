# PostgreSQL session defaults for Go indexers

On a disposable PostgreSQL 14.24 server, the Go project writer and standalone reader reported the following settings through `current_setting`. The original `start` user pool and `serve` readonly pool from Ponder 0.18.2 reported the same values on the same server. [Go project probe](../native-project-pool-options-audit/testdata/main.go) · [Pinned application pool probe](../native-project-pool-options-audit/testdata/oracle.test.mjs)

| Session parameter | Writer | Reader |
| --- | --- | --- |
| `lock_timeout` | Server default, 0 in this run | 500 ms |
| `idle_in_transaction_session_timeout` | 1 hour | Server default, 0 in this run |
| `work_mem` | Server default, 4 MB in this run | 512 MB |

Go sets these defaults on project connections, including the managed business, sync and control pools. An in-process reader can borrow a writer connection. Its read transaction applies the reader settings locally and restores the writer settings when it ends. A second test supplied baseline settings of 3 seconds, 20 seconds and 8 MB at startup. The reader saw the 20-second idle timeout, and the same PID reported the original writer settings after the read. The direct storage API inherited all three baseline settings. Tests also covered explicit URL values and explicit zero timeouts. [Session and lock tests](../../../store/postgres_session_defaults_test.go)

A separate connection held an exclusive lock on a test table. Both the standalone and in-process reader received PostgreSQL error `55P03` before their context deadlines. Both could query the table after the lock was released. The generated `serve` integration also exercised a 1-second statement timeout with a 2-second lock timeout. Its HTTP response reported the statement timeout. These are independent PostgreSQL limits. [Generated service test](../../../cmd/ponder/serve_queries_test.go) · [Configuration](../../../docs/USAGE.md#设置-postgresql-锁等待和事务空闲时限)

Named connection URL settings override the new Go defaults. Upstream runs its role-specific `SET` commands after connecting. Go writers inherit `synchronous_commit` from the server, and Go deployments can set `application_name` in the URL. [Pinned PostgreSQL pool setup](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/utils/pg.ts)

## Verification

Use Go 1.25.11, a test-owned PostgreSQL 14.24 database named `ponder_test` on loopback, and the pinned upstream checkout with its dependencies. Set `PONDER_TEST_POSTGRES` to the connection URL and give managed fixtures their own temporary directories.

```sh
go test -p 1 -count=1 -v -run '^(TestPostgresProjectSessionDefaults|TestPostgresProjectReadLockTimeout|TestManagedPostgresProjectSessionDefaults|TestProjectPostgresStatementTimeout|TestManagedPostgresStatementTimeout|TestPostgresStatementTimeoutBounds|TestProjectPostgresMaxUses|TestManagedPostgresMaxUses|TestPostgresConnectionWaitTimeout|TestSourceSQLClient|TestSourceHTTPServer|TestRuntimePostgresPoolBudget)$' ./config ./store ./query ./historical
go test -p 1 -count=1 -v -run '^(TestGeneratedGoServe|TestGeneratedGoStartViews)$' ./cmd/ponder
go test -p 1 -count=1 -v -run '^TestSQLValidationHTTP$' ./query
# Repeat the three Go selections with -race.
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
go run ./parity/runs/native-project-pool-options-audit/testdata
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-project-pool-options-audit/testdata/vitest.config.mjs
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-statement-timeout/testdata/vitest.config.mjs
```

The directed Go runs passed 88 leaf cases in ordinary mode and 88 in race mode. All 53 Go packages compiled and vet passed. The two original project-pool checks and twelve original statement-timeout probes passed. A negative control removed the local lock timeout from the borrowed writer connection. The reader then reported the server's 3-second baseline and failed the 500 ms assertion. These checks cover the affected paths. The whole-module regression is tracked separately.
