# Concurrent SQL requests and garbage collection

On Go revision `42bcc776`, seven of fifteen PostgreSQL runs of the ported `client.db cache` case opened two read transactions. The requests overlapped, but one handler could still be checking readiness when the other returned and Go reclaimed its weakly cached result. The pinned Ponder 0.18.2 case on the same local PostgreSQL passed. [Source case](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/client/index.test.ts)

The native HTTP regression holds one request in readiness, lets another finish, forces garbage collection, then releases the first request. Both return HTTP 200 and share one transaction. After both handlers exit and a second collection runs, a new request opens a second transaction. An overlay restoring the old HTTP handler reproduced the extra transaction on both PostgreSQL and PGlite. The cache still checks the dependency version before each reuse. [HTTP regression](../../../query/cache_http_test.go) · [Result cache](../../../query/cache.go)

| Check | Ordinary | Race detector |
| --- | ---: | ---: |
| Complete Go query package, passing leaf cases | 65 | 65 |
| Repeated PostgreSQL source cache case | 15/15 | 15/15 |
| Forced garbage collection, three runs per backend | 6/6 | 6/6 |

The Go runs used a disposable PostgreSQL database and fresh PGlite directories. The adapter tests require the pinned sibling upstream dependencies and Foundry 1.8.5. The Go and upstream commands below were run with `NODE_OPTIONS` unset. The upstream command selected one passing declaration and filtered out seven.

```sh
go test -p 1 -count=1 -v ./query
go test -p 1 -count=15 -v -run '^TestSourceSQLClient$/^postgres$/^client.db_cache$' ./query
go test -p 1 -count=3 -v -run '^TestConcurrentSQLReadsSurviveGC$' ./query
# Repeat the three Go commands with -race.
(cd ../ponder-upstream/packages/core && node_modules/.bin/vitest run --maxWorkers=1 src/client/index.test.ts -t '^client.db cache$')
```
