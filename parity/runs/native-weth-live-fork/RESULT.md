# Three-chain WETH balances across a live Base fork

The Go WETH handler accumulates deposits from Ethereum, Optimism and Base into one account table keyed by address. The test starts through `runtime.NewSourceIndexer` with the three original finite source ranges. It first runs through a common timestamp on the canonical chains. After readiness, it keeps the Ethereum and Optimism heads fixed and replaces the Base head at 30,618,084 with an empty sibling at 30,618,078. The common ancestor is 30,618,077. The 22 canonical deposits in the replaced Base block disappear. Six Ethereum deposits and one Optimism deposit at the replacement timestamp are still canonical and must run again. [Go scenario](../../../runtime/simulation_weth_fork_test.go) · [Source application and archive](../native-seeded-multichain/RESULT.md)

| Stage | Ethereum callbacks | Optimism callbacks | Base callbacks | Accounts |
| --- | ---: | ---: | ---: | ---: |
| Initial common prefix | 57 | 85 | 2,645 | 93 |
| Replay on the empty Base branch | 6 | 1 | 0 | 86 |
| Cold reopen before polling | 0 | 0 | 0 | 86 |
| Restore canonical heads through the original cutoff | 23 | 7 | 242 | 93 |
| Complete the remaining source ranges | 3,525 | 149 | 5,295 | 332 |

The upstream oracle executes the pinned application's original deposit handler through a PostgreSQL adapter and reads the sorted account table at the two prefix boundaries. Base has the largest chain ID of the three, so at the fork timestamp all canonical peer deposits precede the replaced Base deposits. The Go test compares the number of accounts and a digest of every address and balance at both boundaries. It also compares the ordered chain ID, block hash and log index of every callback in each replay stage. On cold reopen it reads all three durable end-of-block checkpoints, their header hashes and all empty-branch balances before creating the next indexer. The final comparison checks all 332 addresses and amounts individually across the 11,756 canonical deposits. [Oracle](../../simulation/feature-multichain/oracle.cjs) · [Counts, digests and hashes](../../simulation/feature-multichain/live-fork.json)

The published seed selects Omnichain ordering, a 50-second finality window and disabled RPC caching. The oracle uses the pinned simulator’s per-block PRNG draws and shallow-sibling hash rule. It selects the first matching Base block with deposits on all three chains at the same timestamp. The test controls head publication and the time of shutdown. Deeper forks and abrupt process termination during these callbacks remain open. [Published seeds](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/README.md) · [Upstream RPC simulator](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/src/rpc-sim.ts#L649) · [Fork selection](../../simulation/feature-multichain/live-fork.cjs)

The test uses linked canonical headers for finality probes and waits for all source ends to be confirmed. The additional Ethereum headers span 22,547,356–22,547,399 and 22,547,651–22,547,656. The Optimism and Base tails span 136,213,551–136,213,576 and 30,618,251–30,618,276 respectively. They were captured from the SQD datasets `ethereum-mainnet`, `optimism-mainnet` and `base-mainnet` using `finalized-stream` or `stream` with `includeAllBlocks` and block fields `number`, `hash`, `parentHash` and `timestamp`. Every captured segment links to the original archive by parent hash. At their published final heads Ethereum has 84 seconds of confirmations after its source end and each L2 has 52 seconds. [Confirmation headers](../../simulation/feature-multichain/confirmation-headers.json)

## Interrupted Optimism replay

After the clean reopen and the first restoration of the canonical Base branch, the same deployment visits the empty sibling a second time. Six Ethereum deposits commit before the Optimism deposit at height 136,213,363, log index 5. The Go handler writes the recipient’s new balance of 414590455857992 wei. The test reads that balance inside the transaction, then executes `SELECT 1 / 0` and requires SQLSTATE `22012`. The indexer must return the error before reporting readiness for the empty branch. [Go test](../../../runtime/simulation_weth_fork_test.go) · [Original handler and reference balances](../../simulation/feature-multichain/oracle.cjs)

| After reopening the failed deployment | Expected durable state |
| --- | --- |
| Ethereum | End of block 22,547,404, including all six replayed deposits |
| Optimism | End of block 136,213,362, before the failed deposit |
| Base | End of block 30,618,077, the common ancestor |
| Account table | 85 addresses after 2,521 committed deposits |

The test verifies the stored block hash at each cursor and a SHA-256 digest of every sorted address and balance. With the same three heads still published, only the failed Optimism event runs again and the empty branch returns to 86 accounts. Restoring Base and finishing the source ranges must then reproduce all 332 canonical balances. The fixture records the ordered callback digests on each side of the failure. [Expected values](../../simulation/feature-multichain/live-fork.json)

The interrupted replay passed with Go 1.25.11 on PostgreSQL 14.24 and PGlite 0.2.13, in ordinary and race-enabled runs. Reading the raw deposit data independently reproduced the 85-account snapshot and both ordered callback digests. In a PostgreSQL negative control the retry acknowledged the correct event without writing its balance. The table check failed with 85 accounts instead of 86.

## Reproduction

Point `PONDER_TEST_POSTGRES` at a disposable PostgreSQL instance and install the pinned PGlite driver. To run the original handler, set `PONDER_UPSTREAM` to the pinned 0.18.2 checkout with its core and simulation dependencies installed. Run from the Go repository root.

```sh
selection='^TestSimulationFeatureMultichainLiveFork$'
go test -tags simulation -p 1 -count=1 -timeout=1h -v -run "$selection" ./runtime
go test -tags simulation -race -p 1 -count=1 -timeout=1h -v -run "$selection" ./runtime
node parity/simulation/feature-multichain/oracle.cjs
go test -tags simulation -p 1 -run '^$' ./...
go vet -tags simulation -p 1 ./...
```

Passing `--write-fork` to the oracle regenerates the fork fixture and still checks the existing final account table and live-restart fixture. Two deliberate PostgreSQL changes were caught. Accepting a stored header by height alone skipped all seven peer callbacks. Acknowledging the replayed Optimism deposit without writing its balance preserved the callback transcript but left only 85 of the expected 86 addresses.

The new scenario passed in ordinary and race builds on PostgreSQL 14.24 and PGlite 0.2.13. The existing WETH live-restart scenario also passed on PostgreSQL. All 51 packages compiled with the simulation tag and passed `go vet`. The repository tooling passed 465 default checks and 38 checks that require explicit indexing-service fixtures. In the pinned upstream core, three selected database revert and realtime common-ancestor cases passed on each backend. Full-module ordinary and race regressions are tracked separately.
