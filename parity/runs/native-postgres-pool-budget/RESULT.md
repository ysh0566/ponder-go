# PostgreSQL budgets for Go writers and query services

On PostgreSQL 14.24, the Go application and pinned Ponder 0.18.2 driver admitted the following numbers of ordinary connections. The Go tests acquired each connection, exhausted the pool, waited for a deadline and reused a released slot. The upstream probe queued an extra request and completed it after a release. [Go admission test](../../../store/postgres_pool_test.go) · [Upstream probe](testdata/oracle.test.mjs) · [Pinned driver](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/database/index.ts#L277-L323)

| Configured deployment budget | Go writer | Upstream writer | Go standalone reader | Upstream standalone reader |
| ---: | ---: | ---: | ---: | ---: |
| 14 | 4 | 4 | 12 | 12 |
| 32 | 10 | 10 | 30 | 30 |

The budget defaults to 30. A Go writer uses `floor((max - 2) / 3)` ordinary slots per pool. A standalone query process uses `max - 2`. The Go minimum is 5 for a writer and 3 for a standalone reader. A dual-store writer holds one additional lifetime lock connection in each domain from the two reserved slots. Managed writers use the third share for independent lease and heartbeat queries. With a budget of 5, a real lease renewal succeeded while both ordinary connections were occupied. Dedicated notification and deployment sessions have their own lifetimes. [Deployment instructions](../../../docs/USAGE.md#配置-postgresql-连接预算)

The compiled two-chain Go indexer committed four block callbacks with a budget of 5. It reopened the same deployment with an explicit budget of 14, remained ready and preserved its callback count. The generated single-store app published views at a budget of 5 and served live queries at a budget of 3. The dual-store CLI scenario ran a writer at 5 and started a standalone PostgreSQL reader under a restricted login with the writer configuration removed. [Runtime test](../../../historical/postgres_pool_test.go) · [Single-store CLI](../../../cmd/ponder/serve_queries_test.go) · [Dual-store CLI](../../../cmd/ponder/managed_start_test.go)

Before the independent control pool was introduced, the minimum-budget runtime timed out in `Resume`. Its read transaction occupied the only available ordinary business connection, then asked the same pool to verify ownership. The corrected path still observes ownership outside the read transaction. Controls exercise a 27-second handler, owner-session termination, expired heartbeats, stale tokens and backend identity changes. An overlay that restored the earlier fixed cap of eight failed the budget-14 writer check at eight versus four. [Lease checks](../../../store/managed_finite.go) · [Previous fixed-limit measurements](../native-postgres-pool-audit/RESULT.md)

## Reproduction

Use Go 1.25.11, a dedicated `PONDER_TEST_POSTGRES` on PostgreSQL 14.24, the repository's PostgreSQL engine fixture, local Foundry 1.8.5 and the pinned upstream checkout with its dependencies. The existing managed database tests use the task's M44/M45 fixture variables. The following commands select the covered scenarios. Repeat the three Go test commands with `-race`.

```sh
go test -count=1 -p 1 -run '^(TestSourcePostgresPoolBudget|TestSourceBuildPre|TestPostgresPoolBudget|TestIndependentPostgresPoolBudget|TestRuntimePostgresPoolBudget|TestGeneratedGoServe|TestGeneratedGoStartViews|TestManagedFinitePostgresControlLane|TestManagedFinitePostgresIdentityFences|TestManagedFinitePostgresExpiryInsideHandler)$' ./config ./store ./historical ./cmd/ponder
go test -count=1 -p 1 -run '^TestManagedPostgresPoolBudget$|^TestManagedLiveBatchPostgres$/^empty_blocks_persist_after_owner_close$' ./store
go test -count=1 -p 1 -run '^TestManagedMultichainCLIStart$/^postgres-serve$' ./cmd/ponder
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-postgres-pool-budget/testdata/vitest.config.mjs
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

On the tested tree, all 30 selected Go leaf cases passed in both ordinary and race-enabled runs, with zero skips. All four upstream admission checks, module-wide compilation and Go vet passed. The native scenarios add supplementary coverage and retain the existing upstream mapping counts.

The pool probes measure connection admission. The rETH and four-chain Uniswap V4 warm-cache startup benchmarks still need timed runs through the first successful HTTP readiness response. [Benchmark methodology and ranges](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks)
