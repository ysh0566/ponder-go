# PostgreSQL statement timeouts for Go projects

The Go project loader accepts `database.poolConfig.statement_timeout` in milliseconds. PostgreSQL enforces the value on the connection. The project pools used by a writer and a standalone reader have the following behavior. The comparison used PostgreSQL 14.24, a three-second startup setting to make inheritance observable, and Ponder 0.18.2's original pool constructors. [Project configuration](../../../config/postgres_connection.go) · [Upstream comparison](testdata/oracle.test.mjs)

| Project setting | Writer session | Standalone reader or HTTP read transaction |
| --- | --- | --- |
| Omitted | 2 minutes | 30 seconds |
| JSON value 75 | 75 milliseconds | 75 milliseconds |
| JSON value 0 or false | 3 seconds inherited | 3 seconds inherited |
| URL value 75 and JSON value 60000 | 75 milliseconds | 75 milliseconds |
| URL value 0 and JSON value 75 | Timeout disabled | Timeout disabled |

A query sleeping for 250 milliseconds was canceled by PostgreSQL with SQLSTATE `57014` in each 75-millisecond case. A subsequent query succeeded. The two domains of a managed writer and its lease-control pool reported two minutes with the option omitted, and seven seconds with a project value of 7000. A direct Go storage connection retained its own server setting and its five-second read-only transaction limit. [Session and managed storage checks](../../../store/postgres_statement_timeout_test.go)

The generated `serve` project used a one-second JSON setting. A writer held an exclusive lock on the account table. The HTTP reader returned PostgreSQL's statement-timeout error, then served SQL and SSE after lock release. A separate negative control restored the previous five-second read-only override in a Go build overlay. The read-only check saw five seconds and failed its expected 75 milliseconds. [Generated service test](../../../cmd/ponder/serve_queries_test.go) · [Read transaction](../../../store/reorg.go)

## Reproduction

Use the pinned Go toolchain, the sibling upstream dependencies, Anvil 1.8.5, an empty task-owned PostgreSQL database in `PONDER_TEST_POSTGRES`, and fresh `PONDER_M44_TEST_ROOT` and `PONDER_M45_TEST_ROOT` directories. The two targeted Go commands passed 26 leaf cases in ordinary mode and 26 with the race detector. The upstream comparison passed 12 cases. The historical audit records behavior before this implementation. [Earlier comparison](../native-postgres-statement-timeout-audit/RESULT.md)

```sh
go test -p 1 -count=1 -run '^(TestPostgresStatementTimeoutBounds|TestProjectPostgresStatementTimeout|TestManagedPostgresStatementTimeout|TestPostgresDriverInput|TestPostgresIdleTimeout|TestProjectPostgresConnection|TestPostgresConnectionWaitTimeout|TestPostgresHandshakeTimeout|TestManagedPostgresPoolBudget)$' ./config ./store
go test -p 1 -count=1 -run '^(TestGeneratedGoServe|TestGeneratedGoStartViews)$' ./cmd/ponder
# Repeat both Go commands with -race.
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-statement-timeout/testdata/vitest.config.mjs
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```
