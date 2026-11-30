# HTTP readiness after a partial Omnichain backfill

A bounded dual-store Go indexer can finish an opening while one chain still has unfinalized blocks in its configured range. The writer returns its final readiness to the HTTP application. A successful partial opening keeps the listener running with HTTP 503 on `/ready`. The view publisher leaves the existing deployment selected. A successful complete opening can report ready and publish. A Go worker implementing only `RunIndexing` retains its existing successful-return behavior. [Usage](../../../docs/USAGE.md#分次回填双库-omnichain)

The two-chain fixture commits one callback while chain 1 is behind, then reopens the same deployment and completes all four callbacks. On PostgreSQL and persistent PGlite the result and readiness callbacks match the business store at both openings. The HTTP test drives a readiness change in each direction and fetches both `/ready` and `/health` after the run finishes. Its third case covers implicit completion from a Go worker. The PostgreSQL view test queries the stable namespace after a partial return and verifies the previous deployment still serves it. [Managed writer](../../../historical/omnichain_finalized_prefix_test.go) · [HTTP lifecycle](../../../runtime/application_test.go) · [View publication](../../../runtime/published_views_test.go)

The CLI case starts the compiled Go project on two local Anvil chains with equal block timestamps. While the chains are at heights 2 and 3, the SQL endpoint shows two committed rows for chain 1 and one for chain 2, and `/ready` returns 503. After stopping the process, mining the third block on chain 1 and reopening the same deployment, the endpoint returns 200 and SQL shows three rows on each chain. [CLI test](../../../cmd/ponder/managed_start_test.go)

```bash
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 -run '^TestRuntimeOmnichainFinalizedPrefixApplicationResult$' ./historical
  go test $mode -p 1 -count=1 -run '^TestManagedMultichainCLIStart$' ./cmd/ponder
  go test $mode -p 1 -count=1 -run '^(TestApplication(FiniteReadiness|ServeOnly|ShutdownJoinsHandler|RPCRecovery)|TestPublishViewsOnReady)$' ./runtime
done
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
# From the pinned upstream packages/core directory
node_modules/.bin/vitest run --maxWorkers=1 src/server/index.test.ts -t '^(not ready|ready|health)$'
```

An overlay restored the two unconditional success signals while keeping the explicit result API. The HTTP test timed out waiting for 503 after the partial return, and the publisher reported `true` for that same result. Restoring the result checks made both tests pass. The original Ponder 0.18.2 server cases for not-ready, ready and healthy responses passed on both PostgreSQL 14.24 and PGlite 0.2.13. Go 1.25.11 compiled all 51 module packages and passed vet. Repository verification passed 503 Node checks and 43 Python checks. The complete module regression is tracked separately.

All 14 focused Go cases passed in ordinary and race modes, including all five CLI cases and both database backends for the managed writer.
