# Reusing finalized callback RPC results across Go deployments

A fresh managed writer can import cached responses for a selected chain using `RuntimeRunner.SeedFinalizedRPCResults`. The receiving node must confirm the donor's original finalized header. The donor's sync store supplies rows for that chain with a recorded block number greater than zero and at or below the anchor. The recipient compares existing rows by chain and request hash. A conflicting response rolls back the import. [Go usage](../../../docs/USAGE.md#为新部署复用已确认的回调-rpc-结果) · [Storage implementation](../../../store/finalized_rpc_cache.go)

## Block-only deployment

The donor starts with two finalized blocks on each of two chains. Its handlers read balances and a contract’s ABI-decoded `uint256` return value at both heights, at `latest`, and at an explicit height of three. The test node supplies the latter response so that a positive number above the anchor is present in the donor cache. The recipient starts with three finalized blocks and disables RPC caching on its second chain.

The recipient reports an error when its node cannot verify the donor header. A different response inserted into the recipient at height two causes a conflict. After the failed import, the first response is absent and the conflicting response retains its original value. Removing the conflict permits two identical imports. The writer then closes and reopens before running its handlers.

| Selector | Recipient on the seeded chain | Recipient on the uncached chain |
| --- | --- | --- |
| Event block 1 or 2 | No balance or contract RPC | Reads the node |
| Event block 3 | Reads the node | Reads the node |
| `latest` | Reads the node | Reads the node |

The two business rows each record three processed blocks. [Block callback test](../../../historical/finalized_rpc_cache_test.go)

## Live Anvil fork

The donor indexed a Ping at height one and opened with finality through height two. The open-ended recipient imports static logs and callback RPC results in separate calls. The Ping handler at height one reads the sender's balance from the seeded cache. At height three, the sender pays gas for the original Ping transactions. Reverting the chain to height two and mining an empty replacement changes the sender's balance at height three. The Ping handler at height four reads that replacement balance explicitly and reads its own event-block balance. Independent node reads supply the expected amounts. The test checks the balances, the number of RPC requests and the business rows on the surviving branch. [Live fork test](../../../historical/finalized_log_cache_live_test.go)

## Reproduction

Use PostgreSQL 14.24, PGlite 0.2.13, Anvil 1.8.5 and test-owned database directories. Run each ordering in a separate test process. Repeat the Go selections with `-race`.

```sh
go test -p 1 -count=1 -v -run '^TestSeedFinalizedRPCResults$' ./historical
go test -p 1 -count=1 -v -run '^TestSeedFinalizedLogs$' ./historical
for ordering in multichain experimental_isolated omnichain; do
  go test -p 1 -count=1 -v -run "^TestLiveFinalizedLogCache$/./^${ordering}$" ./historical
done
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The pinned source selection runs from `packages/core` against each database.

```sh
node_modules/.bin/vitest run --maxWorkers=1 src/sync-store/index.test.ts -t 'insertRpcRequestResults|getRpcRequestResults|pruneRpcRequestResult'
node_modules/.bin/vitest run --maxWorkers=1 src/indexing/client.test.ts -t '^request\(\) (block dependent method|non-block dependent method|non-cached method)|^readContract\(\) (action retry|with immutable cache)'
```

## Negative controls

Two PostgreSQL runs applied temporary mutations to the copy predicate. An empty selection caused the live default multichain writer to issue one balance RPC at finalized height one. Including responses with a missing or later block number caused the seeded chain to reuse height three and `latest`. The corresponding tests failed in both runs.

## Selected results

| Go suite | Ordinary cases passed | Race cases passed |
| --- | ---: | ---: |
| Block-only RPC import on PostgreSQL and PGlite | 2 | 2 |
| Static-log import on PostgreSQL and PGlite | 2 | 2 |
| Live Anvil replacement branch, three orderings on both engines | 6 | 6 |

The 10 selected cases passed in both modes with zero skips. All 53 Go packages compiled, and `go vet -p 1 ./...` passed. On each database, four selected sync-store cases and six selected indexing-client cases passed against Ponder 0.18.2.
