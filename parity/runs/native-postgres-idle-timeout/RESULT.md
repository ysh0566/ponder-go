# PostgreSQL idle connection expiry for Go projects

`database.poolConfig.idleTimeoutMillis` controls how long a returned connection can stay idle. A Go project gets a ten-second default. A positive value is measured in milliseconds and zero disables time-based eviction. The SQL pool can retain returned sessions up to its configured capacity. Go uses the periodic `database/sql` cleaner and a subsecond threshold can take longer to trigger a physical disconnect. An explicit Go-only connection configuration with a nil `IdleTimeout` uses the standard library's own idle policy. [Project configuration](../../../config/postgres_connection.go) · [SQL pool setup](../../../store/backend.go)

## PostgreSQL 14.24 observations

| Case | Observation |
| --- | --- |
| Go writer and standalone reader, 100 ms | Each returned three connections while another transaction stayed checked out. All three backend PIDs disappeared from `pg_stat_activity`. The held transaction and a new query succeeded. |
| Go project, setting omitted | After the ten-second default idle window, all three returned sessions disappeared. The transaction remained usable. |
| Go project, zero | All three returned sessions were still visible after 1.5 seconds, and the pool reported zero idle evictions. |
| Managed business, sync and lease-control pools | Idle sessions expired in all three pools. Both owner sessions remained checked out and usable. A lease renewal succeeded after the control pool emptied. |
| Fixed upstream driver | The pinned prebuild and PostgreSQL pool used the same explicit, zero and omitted settings. The two positive idle windows released the returned sessions, zero retained them, and held and subsequent queries succeeded. |

The ordinary and race-enabled Go runs each passed 27 leaf cases with no skips, including generated writer and reader startup and the managed PostgreSQL CLI. All Go packages compiled and vet passed. A separate negative control removed the `SetConnMaxIdleTime` call in a Go overlay. The writer test timed out waiting for its three idle sessions to expire. [Project parsing](../../../config/postgres_connection_test.go) · [Live PostgreSQL tests](../../../store/postgres_idle_timeout_test.go) · [Upstream probe](testdata/oracle.test.mjs)

## Reproduction

Run from the Go repository with its pinned toolchain, a task-owned PostgreSQL 14.24 database in `PONDER_TEST_POSTGRES`, a writable `PONDER_M44_TEST_ROOT`, and the installed dependencies of the pinned sibling upstream checkout. The CLI tests also require the repository’s Anvil 1.8.5 and restricted PostgreSQL reader test setup. Repeat the three targeted Go commands with `-race`.

```sh
go test -p 1 -count=1 -run '^(TestPostgresIdleTimeout|TestPostgresIdleConnectionExpiry|TestManagedPostgresIdleConnectionExpiry|TestProjectPostgresConnection|TestPostgresDriverInput|TestPostgresHandshakeTimeout|TestPostgresConnectionWaitTimeout|TestPostgresPoolBudget|TestIndependentPostgresPoolBudget|TestManagedPostgresPoolBudget|TestRuntimePostgresPoolBudget)$' ./config ./store ./historical
go test -p 1 -count=1 -run '^(TestGeneratedGoServe|TestGeneratedGoStartViews)$' ./cmd/ponder
go test -p 1 -count=1 -run '^TestManagedMultichainCLIStart$/^postgres-serve$' ./cmd/ponder
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-idle-timeout/testdata/vitest.config.mjs
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```
