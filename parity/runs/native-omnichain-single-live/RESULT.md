# Dual-store live Omnichain with one participating chain

A Go indexer compiled with Omnichain ordering and one participating chain can set `historical.RuntimeOptions.Live` to follow tentative blocks after historical backfill. The runtime keeps Omnichain in the schema and deployment identity. It uses the continuous writer to retain undo data until finality advances. Projects without setup callbacks can open before their start height. Setup reads still require a finalized block. Multi-chain jobs can consume a common finalized snapshot or prefix. Their continuous writer still needs global callback ordering and coordinated cross-chain replay. [Configuration](../../../docs/USAGE.md#双库-omnichain-在一条链上持续追块)

## Scenarios

The test compiles a Go block handler, starts a controlled HTTP JSON-RPC node, and opens separate business and sync stores. Each callback inserts the physical block hash and height into a real business table. PostgreSQL uses separate schemas and PGlite uses separate directories. The fixture records the original, replacement and recovered chain heads. [Native tests](../../../historical/omnichain_live_single_test.go)

| Run | Assertions |
| --- | --- |
| Open-ended source | Backfill from block 1, catch up to block 4 and verify that its commit is tentative. Fork at 4 and advance to 5. Observe paused and restored readiness, then check the callback order including both versions of block 4. Close the runner and reopen the same stores with a new open ID. Process canonical block 6 and stop via the observer. |
| Finite source ending at block 6 | Interrupt the coordinated reorg after the business rollback and before the sync acknowledgement. Close, reopen and finish the range. A direct SQL query must return exactly the six canonical hashes with their respective heights. The durable cursor must reference canonical block 6 and all replay targets must be cleared. |
| Future start without setup | Open with the chain at block 2 and the source starting and ending at block 4. Advance the chain and check that exactly the block 4 callback runs and the runner reports ready and complete. |

The finite interruption uses a Go observer returning an error at a durable boundary. The open-ended case checks the same business rows and control state after a completed reorg and cold reopen. A negative control doubled each recorded height in the finite PostgreSQL handler. The callback and restart checks ran, then the final SQL comparison rejected height 2 for block 1. A second overlay removed the live Omnichain case from storage ordering. The future-start PostgreSQL test then failed in the public constructor because the deployment expected Omnichain.

## Reproduction

Supply the usual task-owned PostgreSQL connection in `PONDER_TEST_POSTGRES` and a writable `PONDER_M45_TEST_ROOT` for the PGlite directories. Run from the Go repository root.

```sh
selection='^(TestRuntimeOmnichainSingleChain(Live|FutureStart)|TestRuntimeOmnichainPreflightBoundary|TestRuntimeOmnichainFinalizedPrefixAdmission)$'
go test -p 1 -count=1 -timeout=20m -v -run "$selection" ./historical
go test -race -p 1 -count=1 -timeout=20m -v -run "$selection" ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
node --test tools/finite-historical-path-guards.test.mjs
```

All 25 selected Go subtests passed in ordinary mode (208.420 seconds) and race mode (286.487 seconds). Six cover the new lifecycle scenarios across the two databases. The other 19 cover existing preflight and finalized-prefix behavior. All 51 Go packages compiled and passed vet. The path and evidence guard selection passed all 74 checks.

The upstream comparison exercises realtime block events, finality, common-ancestor detection, child-address removal and deep reorg rejection. Run in `packages/core` at revision `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334` with the pinned Anvil, once with a task-owned PostgreSQL cluster and once with `DATABASE_URL` unset for PGlite. The selection passed five cases per backend and filtered out 25 other cases. [Original assertions](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/sync-realtime/index.test.ts#L1053-L1527)

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/sync-realtime/index.test.ts -t 'handleBlock\(\) block event with block|handleBlock\(\) finalize event|handleReorg\(\)'
```
