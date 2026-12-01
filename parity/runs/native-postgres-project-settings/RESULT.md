# Connecting Go indexers from project configuration

Generated single-store writers and readers, the managed multi-chain example, and the compiled historical runners can open PostgreSQL from a project connection string or individual pool address fields. Explicit Go storage settings override the compiled target. Both the SQL pool and its dedicated deployment-lock and notification sessions use the resolved pgx configuration. Omitted JSON SSL settings preserve the Go driver's existing URL and `PGSSLMODE` policy. [Go usage](../../../docs/USAGE.md#从项目配置连接-postgresql) · [Configuration](../../../config/postgres_connection.go) · [Connection and acquisition](../../../store/backend.go)

## PostgreSQL 14.24 acceptance

The fixture creates a temporary loopback PostgreSQL server and a one-day CA, server certificate and client identity. The server admits only TLS connections authenticated by the client certificate. The Go program reads a private `ponder.json` with the URL and inline PEM material. After opening a store and receiving a real LISTEN/NOTIFY message, it queries `pg_stat_activity` and `pg_stat_ssl` and requires all three tagged sessions to present the expected client identity. It also opens and closes an independent business/sync store. Plaintext, untrusted CA, incorrect server name and missing client certificate each fail. The ordinary and race-enabled Go probes exercised all four rejection cases. In a negative control, replacing only the notification session’s configured connector with a connection-string-only connector caused the server to reject the connection. [Test program](testdata/main.go)

The pinned source prebuild and PostgreSQL pool connected to the same server with the same JSON document. A real query verified TLS and the client distinguished name. With one connection held, another checkout timed out and the pool served a subsequent query after release. [Pinned source probe](testdata/oracle.test.mjs)

Run from the repository root with Go 1.25.11, OpenSSL, Python, the sibling pinned upstream dependencies, and the binaries of an OpenSSL-enabled PostgreSQL 14.24 installation. Set `PONDER_TEST_POSTGRES_BINDIR` to its bin directory or provide `pg_config` on PATH. The fixture starts its own disposable server and removes its keys on exit.

```sh
bash parity/runs/native-postgres-project-settings/testdata/run.sh
```

## Driver, application and regression checks

- A TCP peer that accepts the connection without completing the PostgreSQL handshake hit the configured 125 ms limit before the three-second caller deadline. A one-slot pool timed out separate query, exec and transaction requests. SQL that slept longer than the wait limit completed, and cancellation of a checked-out transaction returned its slot. Commit and rollback both allowed reuse. [Configuration tests](../../../config/postgres_connection_test.go) · [Admission and cancellation](../../../store/postgres_connection_timeout_test.go)
- With database URL environment overrides cleared, a generated writer published its PostgreSQL views and an independent reader served queries and updates using a read-only connection from JSON. A compiled two-chain indexer reopened its durable deployment using the configured URL. The managed CLI writer loaded its PostgreSQL URL from its project and its separate restricted reader retained environment-only startup. [Generated projects](../../../cmd/ponder/serve_queries_test.go) · [Compiled runner](../../../historical/postgres_pool_test.go) · [Managed CLI](../../../cmd/ponder/managed_start_test.go)

The following commands require the task-owned PostgreSQL test database, the repository’s retained M44 fixture root, local Anvil 1.8.5, and the PostgreSQL engine fixture for the restricted-reader case. Repeat the two targeted Go commands with `-race`.

```sh
go test -p 1 -count=1 -run '^(TestSourceBuildPre|TestProjectPostgresConnection|TestPostgresDriverInput|TestPostgresHandshakeTimeout|TestSourcePostgresPoolBudget|TestPostgresConnectionWaitTimeout|TestPostgresPoolBudget|TestIndependentPostgresPoolBudget|TestManagedPostgresPoolBudget|TestRuntimePostgresPoolBudget|TestGeneratedGoServe|TestGeneratedGoStartViews)$' ./config ./store ./historical ./cmd/ponder
go test -p 1 -count=1 -run '^TestManagedMultichainCLIStart$/^(postgres-serve|pglite)$' ./cmd/ponder
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The ordinary and race-enabled runs each passed 28 targeted leaf cases with no skips. The embedded PGlite race case passed on retry after an earlier engine process exited under memory pressure. All Go packages compiled, and vet passed. Seven unchanged upstream prebuild cases and the live upstream driver probe passed.

These tests cover direct URL selection, common pool address fields, millisecond timeouts and the documented JSON TLS fields. The source pool recognizes idleTimeoutMillis, while the Go opener still leaves database/sql idle connection lifetime at its own default. Other Node TLS object fields require separate adaptation. The native configuration probes add supplementary coverage and retain the existing upstream mapping counts.
