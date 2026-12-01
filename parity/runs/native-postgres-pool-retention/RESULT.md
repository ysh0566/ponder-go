# Idle retention and maximum session lifetime

The pinned Ponder 0.18.2 pool checks its total number of clients when a client is returned. With `min: 2`, returning a third connection starts its idle timer. Returning the remaining two after that timer fires leaves both sessions available. Returning all three before any timer fires can empty the pool. One query on a fresh pool opened only one session. Both the original writer and reader passed these checks. [Upstream constructors](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/utils/pg.ts) · [Four upstream checks](testdata/oracle.test.mjs)

Go tests read `ponder.json`, opened the writer and standalone reader pools, and observed physical sessions in `pg_stat_activity` on disposable PostgreSQL 14.24. They covered staggered and simultaneous returns, checkout before an idle timer fired, and discarding a bad session. At a 250-millisecond maximum lifetime, an idle session disappeared while an open transaction kept its original backend PID through commit. The next checkout received a new PID. This worked with minima of zero, one and a value above pool capacity. An overlay restoring the previous Go pool opening code lost both protected idle sessions and kept the expired session. [Physical-session checks](../../../store/postgres_retention_test.go)

The managed writer rotated business, sync and lease-control query sessions while both advisory-lock owners kept their original PIDs. Lease renewal succeeded. The generated standalone service used a three-second project lifetime and a minute-long idle timeout. Its observed reader PID disappeared, and it subsequently served SQL and SSE. A concurrent prepared-query test ran 240 reads per run with an active lifetime limit, then closed the pool while a session was still checked out. [Generated service](../../../cmd/ponder/serve_queries_test.go) · [Pool implementation](../../../internal/pgpool/retention.go)

## Reproduction

The focused Go selection and CLI checks passed 50 leaf cases in ordinary mode and 50 with the race detector. Five additional race runs of the prepared-query test passed. All 53 Go packages compiled and vet passed. The upstream comparison passed four cases. Run with the pinned Go toolchain, a task-owned loopback `ponder_test` database, fresh managed fixture directories, Foundry 1.8.5 and the pinned sibling upstream dependencies.

```sh
go test -p 1 -count=1 -run '^(TestPostgresPoolRetentionSettings|TestProjectPostgresConnectionRetention|TestPostgresRetentionDuringQueries|TestManagedPostgresPoolRetention|TestPostgresIdleConnectionExpiry|TestManagedPostgresIdleConnectionExpiry|TestPostgresConnectionWaitTimeout|TestPostgresPoolBudget|TestIndependentPostgresPoolBudget|TestManagedPostgresPoolBudget|TestProjectPostgresStatementTimeout|TestRuntimePostgresPoolBudget)$' ./config ./store ./historical
go test -p 1 -count=1 -run '^(TestGeneratedGoServe|TestGeneratedGoStartViews)$' ./cmd/ponder
# Repeat both commands with -race.
go test -p 1 -race -count=5 -run '^TestPostgresRetentionDuringQueries$' ./store
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-pool-retention/testdata/vitest.config.mjs
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```
