# PostgreSQL application names for Go indexers

A Go project with business schema `pool_audit` ran against a disposable PostgreSQL 14.24 server. The project pool probe sampled `current_setting('application_name')` on two successive connections. With `maxUses: 1`, the two backend PIDs differed and the role names matched. An independent run used the original database factory from Ponder 0.18.2 at `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334`. [Go project probe](../native-project-pool-options-audit/testdata/main.go) · [Original database factory probe](../native-project-pool-options-audit/testdata/oracle.test.mjs)

| Session | Original Ponder pool | Go project |
| --- | --- | --- |
| Business writer | `pool_audit_user` | `pool_audit_user` |
| Query reader | `pool_audit_readonly` | `pool_audit_readonly` |
| Internal | `pool_audit_internal` | `<business schema>_internal` on the managed control pool and single-store deployment pin |
| Sync | `ponder_sync` | `ponder_sync` on the independent sync pool |

The single-store case sampled the PID and name before an HTTP SQL read, inside its read-only transaction and after a failed read. A writer temporarily took the reader name and reverted to the original name on the same PID. Dedicated deployment pins and notification listeners were inspected from another session via `pg_stat_activity`. The project also respected explicit URL names, including an empty name, and `PGAPPNAME`. A URL name containing an apostrophe overrode the environment on the pool, borrowed read, pin and listener. A direct driver connection kept its original name. A second test opened a managed deployment, inspected business, sync and control sessions and checked that the common pgx configuration remained reusable. A negative control deliberately labeled the sync pool with the deployment prefix. The managed test returned the wrong observed name and failed its `ponder_sync` comparison. [Database tests](../../../store/postgres_application_name_test.go)

The generated single-store CLI published a view and showed both writer and pin sessions. Its standalone reader used a read-only PostgreSQL connection and rotated idle sessions. The generated dual-store CLI also exposed the expected reader name when `serve` started with a restricted login. [Single-store CLI](../../../cmd/ponder/serve_queries_test.go) · [Dual-store CLI](../../../cmd/ponder/managed_start_test.go) · [Usage and SQL example](../../../docs/USAGE.md#在-postgresql-中查看索引器连接)

## Reproduction

Use Go 1.25.11, Anvil 1.8.5, the pinned upstream checkout and an isolated PostgreSQL database. The probe accepts a loopback `ponder_test` URL in `PONDER_TEST_POSTGRES`. The CLI tests also use their task-owned PostgreSQL cluster and PGlite driver.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
export PONDER_M45_TEST_ROOT="$PONDER_M44_TEST_ROOT"
go test -p 1 -count=1 -v -run '^Test(Managed)?PostgresApplicationNames$' ./store
go test -p 1 -count=1 -v -run '^TestGeneratedGo(Serve|StartViews)$' ./cmd/ponder
go test -p 1 -count=1 -v -run '^TestManagedMultichainCLIStart$/postgres' ./cmd/ponder
# Repeat the three Go selections with -race.
go run ./parity/runs/native-project-pool-options-audit/testdata
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/runs/native-project-pool-options-audit/testdata/vitest.config.mjs --configLoader native
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

On Go 1.25.11 the directed checks passed the same 98 distinct leaf cases in ordinary and race modes. They include the managed CLI writer, restricted reader and bounded Omnichain restart scenarios, project session defaults, connection reuse, and HTTP and SQL queries. During the first race build, a Go linker cache entry became unavailable. The entry was restored by content hash, and the query package was rebuilt and passed its race tests. All 53 production packages compiled, module-wide vet passed, and both upstream project pool probes passed. The module-wide execution of ordinary and race tests is tracked separately.
