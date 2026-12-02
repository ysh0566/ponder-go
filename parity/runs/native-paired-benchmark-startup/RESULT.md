# Warm startup on two benchmark excerpts

The Go writer and Ponder 0.18.2 replayed the same archived chain data on the same disposable PostgreSQL 14.24 server for each workload. A single external process measured elapsed time from launching each writer until its first HTTP 200 from `/ready`. The three fresh deployments per implementation produced identical business rows. [Observed times, RPC calls, connection counts and row digests](results.json) · [Timer](../../simulation/benchmarks/ready.py)

| Workload and inclusive heights | Go median | Upstream median | Block reads per run, Go / upstream |
| --- | ---: | ---: | ---: |
| rETH on Ethereum 23,199,993–23,200,000 | 3.90 s | 1.96 s | 35 / 4 |
| Uniswap V4 at the four chain endpoints | 3.28 s | 2.22 s | 28 / 16 |

The rETH ranges produced six accounts, one allowance, four transfers and one approval. The four Uniswap heights were Ethereum 22,500,000, Unichain 15,500,000, Optimism 136,000,000 and Base 28,500,000. They produced 18 swaps across the chains. Both writers made zero `eth_getLogs` requests in all timed runs. The upstream writer also checked each chain ID once per trial. These startup samples cover eight Ethereum heights and one height per Uniswap chain. The full workload durations remain open. [rETH block recording](../native-reth-warm-block-reads/RESULT.md) · [Uniswap endpoint and full-range input checks](../native-benchmark-input-coverage/RESULT.md)

## Measurement conditions

- Go 1.25.11 ran a prebuilt writer through `historical.OpenRuntimePostgres` and `runtime.LaunchApplication`. Node.js 24.19.0 loaded the fixed 0.18.2 source emitted as ES modules and called the upstream `start` command. The Go handlers implemented the pinned benchmark writes. The upstream run loaded the original handlers, schema and HTTP application. Both processes started with their dependencies on local storage. [Go application entry](../../../runtime/application.go) · [Pinned benchmark apps](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/apps)
- Each implementation warmed its own sync store from the local RPC. The Go target imported the donor’s finalized logs. The upstream target used its shared `ponder_sync` schema and stopped after database migration, before indexing. Each trial used a fresh namespace. A separate connection checked every business table for zero rows before the timed process started. Both programs used a zero-second reorg window for these fixed excerpts. rETH used default multichain ordering and Go ran with `GOMAXPROCS=2`. Uniswap used Isolated ordering with `GOMAXPROCS=1` for Go and `PONDER_MAX_THREADS=1` for upstream.
- Both runtimes used an RPC concurrency budget of 256 and the default deployment connection budget of 30. The PostgreSQL instance had 100 connections, 16 MB of shared buffers, `fsync=on` and `synchronous_commit=off`. A separate run recorded the actual connections by application name after readiness. [Connection budget calculation](../native-postgres-pool-budget/RESULT.md)
- In each workload, Go ran first in the first and third pairs. The second pair started with upstream. The external timer polled at 50 ms intervals, recorded the first HTTP 200, then stopped the writer. Shutdown and comparison of ordered business-row digests were outside the measured interval. The pinned upstream benchmark normally starts its own clock after module import. The external times here include process and module startup for both writers. [Upstream timer](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/benchmark/src/index.ts#L50-L72)

## Reproduce the timing

For a Go trial, compile the repository's benchmark writer once. Set the libpq connection variables for a disposable PostgreSQL database, including an explicit database name in `PGDATABASE`, and put `psql` on `PATH`. Supply archive HTTP RPC URLs in `PONDER_RPC_URL_1` for rETH and `PONDER_RPC_URL_{1,130,10,8453}` for Uniswap. Each node must return historical logs and blocks with full transactions.

```sh
bench=parity/simulation/benchmarks
go build -o bin/benchmark-writer "$bench/writer.go"
python3 "$bench/trial.py" reth --writer ./bin/benchmark-writer --port 42079 --timeout 86400
```

Choose `uniswap` for the four-chain workload. Add `--excerpt` for the recorded small ranges. Preparation, schema checks, shutdown and SQL verification run outside the timed interval. A successful report identifies the interval, elapsed time, donor, new target schema and verified business-table digests. The donor and target remain in the disposable database for inspection. Pass the reported `--donor` to reuse its cache for another trial with the same workload and range. [Native writer](../../simulation/benchmarks/writer.go) · [Trial runner](../../simulation/benchmarks/trial.py) · [Full-range expected rows](../native-benchmark-reference-rows/results.json)

The repository writer passed both excerpts on PostgreSQL 14.24 with Go 1.25.11 in ordinary and race builds. Each second trial reused its donor and acquired a new target. All four runs matched the recorded table digests. Separate controls rejected a missing donor, a Unichain endpoint reporting Ethereum's chain ID, and a donor with the rETH approval fragment removed. Checking either excerpt against the full-range reference also failed as expected. The complete input bounds and registered event ABIs were checked against the pinned upstream apps.

Prepare the chain fixtures and empty business tables as described above. Build the writer before the timed run and configure it to listen on an unused loopback port. Run each implementation three times, creating a new target for each trial. For an existing Go project, the usage guide also shows how to include the CLI build step in the measurement. [CLI example](../../../docs/USAGE.md#测量索引器启动到就绪的时间)

```sh
python3 parity/simulation/benchmarks/ready.py --port 42079 --timeout 3600 -- "$WRITER" "$@"
```

A separate smoke test ran the public timer against `ponder start` with the ERC-20 Go example, a local Anvil node and disposable PostgreSQL. The CLI reached HTTP 200 and released the listening port after termination. The timer also passed controls for a delayed 503-to-200 transition, a persistent 503, an unexpected redirect, an early process exit and an already occupied port.
