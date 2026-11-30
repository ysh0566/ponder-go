# Historical indexing seconds for atomic Go indexers

The single-store writer exposes total, cached and completed chain-time seconds in its initial backfill. Default multichain and Isolated use each chain's own confirmed range. Omnichain uses the earliest participating start, the latest configured end if all chains are bounded, and the earliest opening finality. Each chain takes its initial cached seconds from its business checkpoint. Live polls preserve the completed historical samples.

## Recovery on Anvil

- For an unbounded chain, the source begins at time 10. Opening finality cuts off at time 75, between blocks at times 70 and 82. The historical range is 60 seconds. A failed callback at time 41 leaves a stored header and 14 seconds of durable progress. A cold reopen reports 14 cached seconds. A retry within that run preserves the cached 14 and the newly committed 17. Successful catch-up finishes at 46 newly completed seconds. Another cold reopen reports 60 cached and zero newly completed seconds.
- For two bounded chains with source ranges 10–24 and 20–110, the two independent orderings finish with 14 and 90 seconds. Omnichain uses the common 10–70 interval. A failure at time 85 and an in-process retry preserve 50 seconds of progress for both chains. Reopening the partially completed database reports 14 and 50 cached seconds. Reopening the completed database reports 14 and 60 cached seconds because the first chain's last business checkpoint remains at time 24.
- Both database engines use the same assertions. The PGlite cases disable the RPC result cache and reopen the database directory between runs. The two-backend HTTP application tests also check zero-duration ranges and that the historical scrape stays fixed while new blocks commit. The single-chain lifecycle worker has a separate check for its finalized boundary and durable runtime checkpoint.

## Verification

```sh
go test -p 1 -count=1 -timeout=15m -run '^Test(AtomicChainTime|StagedHistoricalChainTime|ApplicationHistoricalTimings|AtomicHistoricalRetryCoverage|StagedHandlerFailureAndReconnect|OrderedIndexer$)' ./runtime
go test -race -p 1 -count=1 -timeout=15m -run '^Test(AtomicChainTime|StagedHistoricalChainTime|ApplicationHistoricalTimings|AtomicHistoricalRetryCoverage|StagedHandlerFailureAndReconnect|OrderedIndexer$)' ./runtime
go test -run '^$' ./...
go vet ./...
```

Ordinary and race runs each passed all 21 selected Go cases. All 51 Go packages compiled, vet passed, and the supporting tooling passed 503 Node and 43 Python checks. The pinned upstream Omnichain probe passed all 10 cases on each database engine. A negative control that promotes work done during a retry to cached work reported 31 cached seconds and failed the expected 14-second assertion. Removing shared progress restoration from an Omnichain retry also failed the 50-second assertion for the chain ending early. Full-module regression results are tracked separately.

[Go recovery and ordering tests](../../../runtime/historical_chain_time_test.go) · [Live scrape and retry tests](../../../runtime/historical_metrics_test.go) · [Upstream gauge probe](../../../tools/source-runtime-omnichain-sparse.test.ts) · [Ponder 0.18.2 multichain](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/multichain.ts#L195-L237) · [Ponder 0.18.2 Omnichain](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/omnichain.ts#L200-L242)
