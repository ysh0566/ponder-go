# Historical indexing seconds for finite Go runners

The finite historical runner publishes total, cached and newly completed chain timestamp seconds per chain. The bounded dual-store Omnichain runner uses the earliest source start and the earlier of the common finalized checkpoint and the latest source end. Each chain takes its cached span from its own recoverable business cursor. The Go writer publishes progress after committing a historical group and reconciles the tail on successful completion.

Both runners use the checkpoints they already acquire. A sync cache containing every RPC result can still have zero recoverable business time. An already completed business range can reopen with the entire planned time cached. A zero-width range publishes zero for all three values. Resetting indexing metrics clears these gauges.

## Verification

The finite multichain fixture checked a new run, a partial commit followed by a cold reopen, disabled RPC caching, and a warm run with no work. In the Omnichain tail fixture, the chain end times are 130 and 140 and the common start is 100. After the final callback failed, the durable chain positions were 115 and 130. Reopening published 15 and 30 cached seconds respectively. Successful completion published 15 and 0 newly completed seconds. Reopening again published 30 cached and 0 newly completed seconds for each chain.

```sh
go test -count=1 ./metrics
go test -count=1 -run '^Test(FiniteHistoricalRunnerFiniteBoundary|FiniteHistoricalRunnerCacheDisabled|FiniteHistoricalRunnerResumeCompleteCache|RuntimeOmnichainFinalizedTailRecovery|HistoricalGroupTiming)$' ./historical
```

Ordinary and race runs each passed 17 metrics cases and nine historical cases. Every database-backed case ran on PostgreSQL 14.24 and PGlite. The source Omnichain probe ran 10 scenarios per backend against the pinned implementation and checked all three emitted gauges, including empty ranges and reopening after a failed callback. All 51 Go packages compiled, vet passed, and the tooling passed 503 Node and 43 Python checks.

The registry defines all 39 upstream metric names. The atomic indexer and the dual-store default multichain and Isolated writers still need to publish the historical chain-time samples.

[Upstream multichain initialization](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/multichain.ts#L195-L237) · [Upstream Omnichain initialization](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/omnichain.ts#L200-L242) · [Source probe](../../../tools/source-runtime-omnichain-sparse.test.ts) · [Tail recovery test](../../../historical/omnichain_finalized_tail_test.go)
