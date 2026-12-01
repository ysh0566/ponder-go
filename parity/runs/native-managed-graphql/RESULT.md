# GraphQL for managed Go indexers

A Go application with separate business and sync stores can use the reader returned by `runner.QueryServer(ctx)` to construct a GraphQL handler. A standalone PostgreSQL process obtains the same public reader through `query.OpenManaged`. The handler borrows its connection and snapshots the schema when it is constructed. A published views namespace can be selected explicitly with `graphql.Options.Namespace`. [Go API](../../../graphql/schema.go) · [Mounted example](../../../examples/managed-multichain/main.go)

The CLI test builds the example and uses two Anvil nodes. It compares the GraphQL business rows and both chain checkpoints against the SQL and status routes during catch-up, after new blocks, and across writer restarts. The standalone reader also serves the last committed rows after the writer exits. Its role has SELECT on the required business relations, no INSERT grant on the indexed table and no access to the sync namespace. [CLI test and grants](../../../cmd/ponder/managed_start_test.go)

| CLI case | Ordinary | Go race detector |
| --- | ---: | ---: |
| PostgreSQL writer | 17.93 s | 40.90 s |
| PGlite writer | 39.40 s | 74.05 s |
| Independent read-only PostgreSQL serve | 16.66 s | 41.93 s |
| PostgreSQL finalized prefix and restart | 9.45 s | 23.02 s |
| PGlite finalized prefix and restart | 26.33 s | 43.38 s |

All 108 leaf cases in the GraphQL package passed in each mode, including published views, batched relationships and operation limits. The schema snapshot test checks that changing an exported column codec on the borrowed schema leaves the stored codec intact. All 53 production-mode Go packages compiled and passed vet. Full-module ordinary and race execution is tracked separately.

The two pinned GraphQL source files passed all 44 original tests on PostgreSQL and all 44 on PGlite. As a negative control, the copied CLI example was rebuilt using the previous `graphql.New(routes.Store, ...)` call. The managed writer exited with `GraphQL requires a database` before opening its HTTP listener.

### Standalone readiness during a slow reader build

A current-release race run recorded a refused connection to the managed writer during the standalone reader's startup. The writer logged a deadline error. The fixture held its first full historical RPC response until the second CLI process built the reader and completed its initial checks. The standalone case now takes a PostgreSQL SHARE lock on the deployment's business table and releases the RPC response before starting the reader. The lock permits queries and holds the next business write until the reader has reported HTTP 503 for readiness and live queries. After releasing the lock the writer and reader reach HTTP 200 and the original SQL, GraphQL, notification and SSE assertions run.

A local control added 16 seconds immediately before the CLI started the reader. Both versions completed on a rerun with this delay. The proxy observed one canceled gated RPC request with the old fixture and zero with the SHARE lock. The original release failure and the later five-case passing retry were retained. The committed case also passed in ordinary and race modes with the normal reader build time.

```sh
go test -p 1 -count=1 -run '^TestManagedMultichainCLIStart$/^postgres-serve$' ./cmd/ponder
go test -p 1 -race -count=1 -run '^TestManagedMultichainCLIStart$/^postgres-serve$' ./cmd/ponder
```

## Reproduction

Use task-owned PostgreSQL databases, the pinned PGlite driver and Anvil on PATH. The five CLI cases require the PostgreSQL test server binaries for the standalone reader and its restricted role.

```sh
go test -p 1 -count=1 -run '^TestManagedMultichainCLIStart$' ./cmd/ponder
go test -race -p 1 -count=1 -run '^TestManagedMultichainCLIStart$' ./cmd/ponder
go test -count=1 ./graphql
go test -race -count=1 ./graphql
go test -count=1 -run '^TestManagedFiniteOptionsAndSchemaSnapshot$' ./store
go test -race -count=1 -run '^TestManagedFiniteOptionsAndSchemaSnapshot$' ./store
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

From the pinned upstream checkout’s `packages/core` directory, run the original tests once with `DATABASE_URL` pointing to a disposable PostgreSQL cluster and once with that variable unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 src/graphql/index.test.ts src/graphql/middleware.test.ts
```
