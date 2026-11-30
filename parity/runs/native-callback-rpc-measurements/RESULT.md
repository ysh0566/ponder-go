# Indexing callback RPC measurements

The typed Go callback client reports a millisecond histogram for all 21 named actions and attributes tracked logical reads to their chain, method and source. Action duration includes retries and failures. The request counter distinguishes foreground RPC, persistent cache hits, and results taken from a database or RPC prefetch. Both metric families persist through an indexing metrics reset.

## Verification

Ran the 14 original request, prefetch and retry cases from the pinned Ponder 0.18.2 indexing client suite. A second execution collected the request counters and histogram sample counts after each case. Both runs passed all 14 cases. The Go tests compare the full label sets and counts with these observations on PostgreSQL 14.24 and PGlite.

The upstream block-dependent request fixture uses viem’s string form of `toHex` on the RPC block number. Its input `"0x1"` selects `"0x307831"` and returns null twice. The equivalent Go case checks both null responses and both RPC reads. A separate case requests the existing block and checks one RPC read followed by one persistent-cache hit. The simulation test checks that a retried outer action contributes one sample and verifies the counts for invalid calls. The aggregate failure test checks the difference between a batch-level revert and a decoded per-member revert.

```sh
go test -count=1 -run '^Test(SourceClientRequests|SourceIndexingPrefetch|SourceIndexingActions|RawAggregateFailurePolicy|SimulationRequestAndRetry|ClientPrefetch.*)$' ./indexing
go test -count=1 ./metrics
```

The ordinary and race runs each passed 50 indexing cases and 16 metrics cases. All 51 module packages compiled, `go vet ./...` passed, and the repository tooling passed 503 Node checks and 43 Python checks. Comparing the names in the upstream registry with the Go collectors yields 36 of 39. Three historical chain-time gauges remain open.

[Upstream action timer](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/indexing/client.ts#L640-L659) · [Upstream request accounting](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/indexing/client.ts#L838-L1158) · [Recorded upstream metrics](../../../testdata/indexing/callback-rpc-metrics.json) · [Go backend cases](../../../indexing/source_client_requests_test.go)
