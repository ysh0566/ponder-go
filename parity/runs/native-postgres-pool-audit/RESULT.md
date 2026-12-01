# PostgreSQL connection budget in Go-authored indexers

On Go revision `7de39f07`, source prebuild kept the requested `poolConfig.max`. The generated ERC-20 application opens PostgreSQL by URL. The default backend and the two backends of the independent runtime all call the same opener, which sets the limit to eight connections for each `database/sql` pool. Dedicated ownership and notification connections have separate lifetimes. [Go prebuild](../../../config/source_database.go) · [Application entry point](../../../examples/erc20/main.go) · [Pool creation](../../../store/backend.go) · [Independent stores](../../../store/independent_storage.go)

Ponder 0.18.2 uses the value in its runtime. It reserves two internal connections. For a writer it divides the rest among user, readonly and sync pools, rounding down. Two source-driver probes on PostgreSQL 14.24 confirmed that budgets of 14 and 32 give the writer’s user pool four and ten connections respectively. In each case one more caller queued and acquired a connection when a held client released it. [Pinned driver construction](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/database/index.ts#L277-L323)

The probe uses the public Go configuration builder and the same storage opener as the generated Go application. With a dedicated PostgreSQL 14.24 instance and `PONDER_TEST_POSTGRES` set, run this command from the repository root.

```sh
go run ./parity/runs/native-postgres-pool-audit/testdata
```

| Requested maximum preserved by Go prebuild | Simultaneous transactions acquired from the opened pool | Ninth transaction |
| ---: | ---: | --- |
| 14 | 8 | Reached its one-second deadline. Acquired a connection after one transaction released it. |
| 32 | 8 | Reached its one-second deadline. Acquired a connection after one transaction released it. |

The transactions have no business writes. The comparison measures pool admission. The rETH and Uniswap V4 end-to-end timings remain open. [Probe source](testdata/main.go) · [Benchmark ranges](../../../docs/RUNTIME_SUPPORT.md#pending-application-benchmarks)
