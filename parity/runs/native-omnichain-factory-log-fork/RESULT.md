# Live factory log forks with pruned orphan blocks

A dual-store Go Omnichain indexer listens for `Ping(uint256)` from factory children on two local Anvil 1.8.5 chains. Chain 101 caches RPC data and chain 202 disables that cache. Both chains mine at the same timestamps. Their indexing callbacks append the chain, height, emitting address, block hash and transaction hash to a shared business row. The expected entries come from transaction receipts on each actual branch. [Go integration tests](../../../historical/omnichain_factory_log_fork_test.go)

| Height | Original chains | Replacement chain |
| --- | --- | --- |
| 1 | Two candidates emit before registration. Both are filtered out. | Common ancestor. |
| 2 | The factory registers the child ending in 2222. Both candidates emit. | Both candidates emit before registration. |
| 3 | Both candidates emit. Only 2222 is delivered. | The factory registers the child ending in 3333. Only its event is delivered. |
| 4 | Empty head at first catch-up. | Empty replacement. |
| 5 | The unaffected chain still delivers 2222. | The new branch delivers 3333. |
| 6–10 | Empty blocks advance the 50-second finality window through the indexing end at height 5. | Same. |

Immediately after the writer becomes ready, one chain reverts to its height-1 snapshot and mines the replacement. The previous code attempted to reconstruct the factory set from the orphan's hash. Anvil had already discarded it and the job exited. Running the new PostgreSQL case against the previous runner reproduced this failure at chain 101.

The writer now verifies the failing chain's committed height. A different canonical hash takes the existing durable reorg path. The shared row first contains four old log entries, then five canonical entries after the global rewind. The callbacks include the unchanged peer's replay. Both final cursor hashes match the nodes, the replay targets clear and the global checkpoint is safe. A cold reopen retains the exact row and delivers zero callbacks. The sync store contains only the canonical child of the cache-enabled chain. [Runtime change](../../../historical/live_runtime_completion.go)

The companion PostgreSQL cases leave the canonical chain unchanged while hiding its committed hash. The runner returns the archive error, pauses serving and preserves its cursors and ordered checkpoint. One case injects a single HTTP 503 on the same-height check and expects exactly one retry before the archive error.

## Reproduction

Use the repository toolchain with Anvil 1.8.5 on PATH, the pinned PGlite driver installed, a disposable PostgreSQL instance in `PONDER_TEST_POSTGRES`, and a writable task directory in `PONDER_M45_TEST_ROOT`. Run from the Go repository root.

```sh
selection='^Test(OmnichainLiveFactoryLogFork|OmnichainFactoryMissingCanonicalHash)$'
go test -p 1 -count=1 -v -run "$selection" ./historical
go test -race -p 1 -count=1 -v -run "$selection" ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
node --test tools/finite-historical-path-guards.test.mjs
```

From `packages/core` of the pinned upstream checkout, run the following selection once with `DATABASE_URL` pointing at a disposable PostgreSQL server and once with that variable unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 \
  src/sync-realtime/index.test.ts src/database/index.test.ts \
  -t 'block event with log factory|finds common ancestor|removes child addresses|crash recovery reverts rows'
```

All four fork cases and both unchanged-header controls passed in ordinary and race builds. The PostgreSQL and PGlite runs of the two upstream files each passed all six selected tests, with 42 outside the selection. The existing finalized factory logs, live static logs and interrupted peer replay also passed on both Go backends. Two existing PostgreSQL controls rejected inconsistent factory roots. All 51 Go packages compiled, repository-wide Go vet passed, and the historical inventory and path checks passed all 74 tests. The added cases are native regressions and add no upstream mapping.
