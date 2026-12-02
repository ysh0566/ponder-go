# Uniswap V4 three-chain fork and cold reopen

The native Go Omnichain writer indexed 54 business blocks from the existing Ethereum, Optimism and Base archives. The original Ponder 0.18.2 handlers produced each expected snapshot in a fresh PostgreSQL database. The comparison covers every column of each pool and swap, including the pool's composite primary key and the swap's checkpoint ID. [Original handler runner](../../simulation/uniswap-v4/oracle.test.mjs) · [Go test](../../../runtime/simulation_uniswap_v4_fork_test.go)

| Chain | Business range, inclusive | Initial published head | Published head at final confirmation |
| --- | --- | ---: | ---: |
| Ethereum | 22,569,334–22,569,337 | 22,569,337 | 22,569,340 |
| Optimism | 136,346,175–136,346,199 | 136,346,194 | 136,346,212 |
| Base | 30,750,890–30,750,914 | 30,750,908 | 30,750,927 |

The local Base transport replaces its head with an empty sibling of block 30,750,902. The archived block at that height contains one Initialize and four Swap events. The first read of the replacement head returns an error. Ethereum and Optimism continue serving their original heads. The 24-second reorg window keeps the displaced suffix eligible for rollback. Seed `uniswap-v4-pool-and-swaps-v1` determines the initial Base head and the replacement hash. The historical events, original headers and final confirmations come from the archives. [Schedule](../../simulation/uniswap-v4/live-fork.mjs) · [Historical data sources](../native-uniswap-v4-history/RESULT.md)

| Stage | Callbacks in this stage | Pool rows | Swap rows |
| --- | ---: | ---: | ---: |
| Initial canonical head | 33 | 1 | 32 |
| Empty Base branch after RPC retry | 0 | 0 | 17 |
| Reopen on the empty branch, before starting a new indexer | 0 | 0 | 17 |
| Restore the original branch | 16 | 1 | 32 |
| Finish all three ranges | 8 | 1 | 40 |

Each running stage checks the ordered event IDs, business rows and three committed block hashes and end-of-block checkpoints. On both PostgreSQL 14.24 and disk-backed PGlite 0.2.13, the new connection reads the empty-branch rows and checkpoints before replay starts. The expected fixture's uncompressed SHA-256 is `bc760c1e4e245af3fb9c2d002ba5553eb78e5d79bc8b00a184b9b89c099ab123`. [Reference snapshots](../../simulation/uniswap-v4/live-fork.json.gz)

## Reproduction

Use Go 1.25.11, the pinned upstream checkout and its dependencies, the PGlite driver, and a disposable loopback PostgreSQL server. Set `PONDER_TEST_POSTGRES` to its connection URL. The upstream oracle needs permission to create and drop its own temporary databases. Set `PONDER_UPSTREAM` to the absolute path of the pinned checkout.

```sh
go test -tags simulation -p 1 -count=1 -v -timeout=30m -run '^TestSimulationUniswapV4(LiveFork)?$' ./runtime
go test -tags simulation -p 1 -race -count=1 -v -timeout=30m -run '^TestSimulationUniswapV4(LiveFork)?$' ./runtime
../ponder-upstream/packages/core/node_modules/.bin/vitest run --config parity/simulation/uniswap-v4/oracle.config.mjs
go test -tags simulation -p 1 -run '^$' ./...
go vet -tags simulation -p 1 ./...
```

The ordinary and race runs also checked the original 753-block history, including all 3 pools and 1,016 swaps. The upstream oracle regenerated and independently reproduced the checked-in fixtures. All 55 packages in the simulation build compiled and vet passed. One local Go overlay restricted rollback to records from the chain reporting the fork. The indexer stopped on a regressed event checkpoint before it could publish the empty branch. A second overlay changed the swap fee and failed the row comparison. The module-wide ordinary and race executions for the production tree at `c31269b4` are tracked separately.

## Interrupted swap replay

On the restored Base branch, the first Swap and the Initialize callback in block 30,750,902 commit in order. After inserting the second swap at transaction index 161, log index 297, the callback runs `SELECT 1 / 0` in the same transaction. The Go writer returns SQLSTATE `22012` before reporting readiness. Reopening the database finds the canonical block hash and the Initialize checkpoint at transaction index 117, log index 234. The two tables exactly match the pinned application’s handlers run through that checkpoint on a separate PostgreSQL database. [Reference snapshot](../../simulation/uniswap-v4/replay-interruption.json.gz) · [Original-handler comparison](../../simulation/uniswap-v4/oracle.test.mjs)

| Observation | Pools | Swaps |
| --- | ---: | ---: |
| Cold reopen on the empty branch | 0 | 17 |
| Cold reopen after the failed Base swap | 1 | 18 |
| Restart and catch up to the initial heads | 1 | 32 |
| Finish all three ranges | 1 | 40 |

After restarting, the first of the 14 remaining callbacks in the restored interval is the failed Base Swap. The ordered ID digest includes later callbacks on Ethereum and Optimism. The final eight callbacks and all three final checkpoints match the uninterrupted run. A PostgreSQL negative control deliberately omitted the retried insert while still recording its callback ID. Comparing the restored tables detected 31 swaps where the original handlers produced 32.

Use the same disposable databases and upstream fixture setup as above. The reference runner also verifies the interrupted snapshot.

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationUniswapV4ReplayWriteFailure$' ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationUniswapV4ReplayWriteFailure$' ./runtime
```

The interrupted and uninterrupted cases passed on PostgreSQL 14.24 and disk-backed PGlite 0.2.13 with Go 1.25.11 in both ordinary and race builds. All 57 packages in the simulation build passed `go vet`.
