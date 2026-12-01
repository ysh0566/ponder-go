# Rotate PostgreSQL sessions after a configured number of checkouts

Go project writers and standalone readers accept a nonnegative integer in `database.poolConfig.maxUses`. At the limit, returning a connection closes its physical session. A zero or omitted limit permits unlimited checkouts. Queries on a checked-out connection and SQL statements in the same transaction keep the same PID. The initial Go pool ping also checks out and returns a session. [Configuration](../../../config/postgres_connection.go) · [Driver](../../../internal/pgpool/retention.go) · [Usage](../../../docs/USAGE.md#保留和轮换-postgresql-连接)

The project probe previously observed two queries using the same PID with a limit of one. Its unchanged queries now use distinct PIDs in both Go roles, including with explicit URL session settings. Six original Ponder 0.18.2 pool checks executed five transactions per role and setting. Each transaction made two PID queries before commit. Zero reused one connection throughout, one changed PID on every checkout, and two changed it after each pair. [Earlier measurement](../native-project-pool-options-audit/RESULT.md) · [Project probe](../native-project-pool-options-audit/testdata/main.go) · [Original pool checks](testdata/oracle.test.mjs)

Go tests on PostgreSQL 14.24 held the connection used by the opening ping, then counted returns of a new physical session. A limit of two kept its PID for two checkouts with three queries per transaction. The observer saw the session disappear on its second return, even with an idle minimum of one or a minimum above capacity. With a saturated one-slot pool, a queued query received a new PID after the preceding borrower returned its single-use session. On a managed writer, the business, sync and control query pools rotated while the dedicated deployment-lock owners retained their sessions and renewed the lease. [Physical-session and managed checks](../../../store/postgres_max_uses_test.go)

## Verification

Use Go 1.25.11, Foundry 1.8.5, the pinned sibling upstream checkout with its dependencies, a disposable loopback PostgreSQL database named `ponder_test`, and task-owned managed fixture directories. The directed Go runs passed 66 leaf cases in ordinary mode and 66 with the race detector. Nine additional race runs of the queued-borrower case passed. All 53 Go packages compiled and vet passed. The two original project audit cases and six upstream release-count checks passed. A build overlay restoring the preceding connector implementation gave the queued borrower the previous backend PID and failed the new assertion.

```sh
go test -p 1 -count=1 -run '^(TestPostgresPoolRetentionSettings|TestProjectPostgresMaxUses|TestPostgresMaxUsesWaiter|TestManagedPostgresMaxUses|TestProjectPostgresConnectionRetention|TestPostgresRetentionDuringQueries|TestManagedPostgresPoolRetention|TestPostgresIdleConnectionExpiry|TestManagedPostgresIdleConnectionExpiry|TestPostgresConnectionWaitTimeout|TestPostgresPoolBudget|TestIndependentPostgresPoolBudget|TestManagedPostgresPoolBudget|TestProjectPostgresStatementTimeout|TestRuntimePostgresPoolBudget)$' ./config ./store ./historical
go test -p 1 -count=1 -run '^(TestGeneratedGoServe|TestGeneratedGoStartViews)$' ./cmd/ponder
# Repeat both selections with -race.
go test -p 1 -race -count=9 -run '^TestPostgresMaxUsesWaiter$' ./store
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
go run ./parity/runs/native-project-pool-options-audit/testdata
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-project-pool-options-audit/testdata/vitest.config.mjs
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-max-uses/testdata/vitest.config.mjs
```
