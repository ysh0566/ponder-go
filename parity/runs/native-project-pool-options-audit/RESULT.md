# PostgreSQL connections in Go-authored projects

At Go revision `5da0b7ed`, a project with `database.poolConfig.maxUses = 1` reused the same physical session across two sequential queries. This happened in both writer and standalone reader pools. Ponder 0.18.2 passed the same option to its pools and each query got a different PostgreSQL backend PID. For a long-running indexer this matters when the desired rotation policy is based on uses per connection. Go's time-based rotation is available separately through `maxLifetimeSeconds`. [Go probe](testdata/main.go) · [Original project pool probe](testdata/oracle.test.mjs) · [Time-based rotation](../native-postgres-pool-retention/RESULT.md)

Subsequent Go releases implement `maxUses`, role-specific session defaults for lock waits, idle transactions and work memory, and deployment-specific session names. [Application names](../native-postgres-application-names/RESULT.md) The measurements below describe the revision used for this audit. [Current rotation checks](../native-postgres-max-uses/RESULT.md) · [Current session defaults](../native-postgres-session-defaults/RESULT.md)

Both probes used the same new PostgreSQL 14.24 server with default settings. The Go probe loaded a temporary `ponder.json` through the project configuration reader and opened its writer and standalone reader in turn. The upstream probe built the project configuration and opened the `start` user pool and the `serve` readonly pool through the original database constructor. Each probe ran two separate queries per pool. [Upstream pool creation](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/database/index.ts#L277-L327) · [Go project opener](../../../store/backend.go)

| Observation | Go writer | Upstream writer | Go standalone reader | Upstream standalone reader |
| --- | --- | --- | --- | --- |
| Two queries with `maxUses: 1` | Same PID | Different PIDs | Same PID | Different PIDs |
| `lock_timeout` | 0 | 0 | 0 | 500 ms |
| `idle_in_transaction_session_timeout` | 0 | 1 hour | 0 | 0 |
| `synchronous_commit` | on | off | on | on |
| `work_mem` | 4 MB | 4 MB | 4 MB | 512 MB |
| `application_name` when JSON requests `ponder_audit` | Empty | `pool_audit_user` | Empty | `pool_audit_readonly` |

The Go sessions inherited these server defaults. A zero lock timeout allows the query to continue waiting until another limit applies. A zero idle-in-transaction timeout leaves that session limit disabled. The upstream project names its pools from the deployment namespace and role. Setting `application_name=ponder_uri&lock_timeout=500&idle_in_transaction_session_timeout=3600000` in the Go connection URL produced the requested name, a 500-millisecond lock timeout and a one-hour idle-in-transaction timeout in both roles. Query count and session identity were still observable as separate pool behavior. [PostgreSQL session options in Go](../../../docs/USAGE.md#限制语句执行时间)

## Reproduction

Use the pinned upstream checkout with its dependencies and a disposable loopback PostgreSQL 14.24 database named `ponder_test`. Leave server defaults and ambient PostgreSQL connection options at their defaults for this comparison and set `PONDER_TEST_POSTGRES` to that database's URL. Only the Go probe writes a temporary project file. Both probes query session settings and backend PIDs.

```sh
go run ./parity/runs/native-project-pool-options-audit/testdata
go run -race ./parity/runs/native-project-pool-options-audit/testdata
go vet ./parity/runs/native-project-pool-options-audit/testdata
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/runs/native-project-pool-options-audit/testdata/vitest.config.mjs
```

The ordinary and race Go probes produced the table above and verified the URL settings through PostgreSQL. Both upstream role checks passed. This comparison adds evidence to the native Go support matrix. The upstream test ledger retains its existing counts.

## synchronous_commit on native Go projects

On Go revision `7fea5518` with PostgreSQL 14.24, the project writer and standalone reader reported the following values from `current_setting('synchronous_commit')`. With `poolConfig.maxUses` set to one, the next checkout had a new backend PID and the same setting. The managed dual-store writer reported the same value on its business, sync and control connections.

| Disposable database default | Named connection URL parameter | Value on every checked connection |
| --- | --- | --- |
| `on` | omitted | `on` |
| `on` | `synchronous_commit=off` | `off` |
| `off` | omitted | `off` |
| `off` | `synchronous_commit=on` | `on` |

To repeat the writer and reader observations, use the Go probe from the reproduction section. On the disposable loopback instance, set the test database default with `ALTER DATABASE ponder_test SET synchronous_commit TO on` or `off`, open new sessions, and run the probe with the corresponding URL in `PONDER_TEST_POSTGRES`. The probe prints `sync` and the backend PID for each checkout. The pinned upstream role checks on a database with its default set to `on` observed `off` for the writer and `on` for the standalone reader. [Go configuration](../../../docs/USAGE.md#设置-postgresql-写入提交策略)
