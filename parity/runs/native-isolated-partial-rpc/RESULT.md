# Isolated live indexing through a partial RPC outage

Two chains use a compiled Go project with block and log callbacks and separate business and sync stores. Both first commit block 1. Chain 1 then reports a head of 4 and repeatedly fails one request needed to advance. The two cases fail either the height-2 block request or the block-hash log request for block 2. The log case supplies a matching bloom and an empty canonical result when the fault is released.

After the first retry notification, chain 2 also reports head 4. Its healthy block or log response waits for three failed requests on chain 1. The test requires that chain 2 commit through block 4 while the deployment remains unready and chain 1 still has only its block-1 callback. It then releases the fault. Both chains must complete, regain readiness, invoke the four block callbacks exactly once per chain and persist all eight rows under the correct composite keys. [Go test](../../../historical/isolated_partial_rpc_test.go)

The same PostgreSQL test against the parent implementation failed in both cases. The runner repeatedly canceled the healthy response. Both chains were still at block 1 when the test stopped after four canceled reads in each case.

The recovery probe uses the chain's committed cursor, its retained branch and the configured event sources. It reads the next source transition without running application handlers. Continued acquisition errors leave healthy workers running. After a successful probe, the ordinary consumer takes ownership of processing and committing the block. [Runtime](../../../historical/live_runtime_continuous.go)

## Reproduction

Configure test-owned PostgreSQL namespaces, a writable PGlite test root and the pinned PGlite driver. Run from the Go repository.

```sh
go test -p 1 -count=1 -v -timeout=15m -run '^TestRuntimeIsolatedPartialRPCOutage$' ./historical
go test -race -p 1 -count=1 -v -timeout=15m -run '^TestRuntimeIsolatedPartialRPCOutage$/^postgres$' ./historical
go test -race -p 1 -count=1 -v -timeout=15m -run '^TestRuntimeIsolatedPartialRPCOutage$/^pglite$' ./historical
go test -p 1 -count=1 -v -timeout=25m -run '^(TestRuntimeIsolated(LiveOutage|OfflineReopen|PartialSetupReopen|DeferredBootstrap)|TestIsolatedReturningFinality|TestRuntimeOmnichainSingleChainLive|TestRuntimeContinuousCompletion)$/^postgres$' ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

All four Go outage cases passed against the two databases in ordinary and race modes. The seven neighboring regression tests passed in the PostgreSQL selection, including cold reopen, deferred bootstrap, finality and single-chain Omnichain live indexing. All 51 Go packages compiled, and go vet passed.

At upstream commit `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334`, the four selected source tests passed with the dedicated PostgreSQL configuration and again with the PGlite configuration. Each run filtered 26 other cases. These source tests cover gap filling, error handling and log selection. The concurrent two-chain outage is exercised by the Go test above.

```sh
cd packages/core
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/sync-realtime/index.test.ts -t 'gets missing block|catches error|requests logs with address and topics|skips log request when bloom'
```
