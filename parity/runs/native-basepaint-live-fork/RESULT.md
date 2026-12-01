# BasePaint first brush mint across a live fork

A native Go writer indexed the first BasePaint brush mint, switched to an empty sibling after a transient HTTP 503, closed on that branch, and replayed the mint when the canonical chain returned. The original Ponder 0.18.2 handlers at `17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334` generated the expected rows for both branches. [Go handlers](../../simulation/basepaint/app.go) · [Original-handler comparison](../../simulation/basepaint/oracle.test.mjs) · [Native live test](../../../historical/simulation_basepaint_live_fork_test.go)

## Chain input

The capture contains the Base header at 2,385,593 and full blocks 2,385,594 through 2,385,596. The three full blocks contain 5, 5 and 4 transactions. The capture checks parent hashes, transaction positions, the logs of both contracts and the result of `strengths(1)` at the mint height against the existing history archive. A second capture reproduced the same compressed bytes. [Capture script](../../simulation/basepaint/capture_live_fork.py) · [Original history](../native-basepaint-history/RESULT.md)

| Input | SHA-256 |
| --- | --- |
| [Canonical blocks and historical read](../../simulation/basepaint/live-blocks.json.gz) | `22cc274b391096ffd612291e87603e65245b2e5b74fc4cdd71abcbde658971a0` |
| [Expected rows, callbacks and heads](../../simulation/basepaint/live-fork.json) | `acd936718667a93b2deb083f42dea5ae0d54eaeb2878e53319a0aa186abd8ed2` |

Transaction `0x87279304fd577f504a147034bc7faabcf7abc9923ba5acb64f563221750bab9e` minted brush 1 to `0x1e79b045dc29eae9fdc69673c9dcd7c53e5e159d`. To recapture, set `PONDER_RPC_URL_8453` to a Base archive endpoint and run `python3 parity/simulation/basepaint/capture_live_fork.py /tmp/basepaint-live-blocks.json.gz`. The checked-in test runs offline.

## Observations

The writer uses a one-block reorg window. RPC caching is disabled so a stale strength read cannot satisfy the replay. The Go test checks the original callback name, event checkpoint ID and transaction hash, every column of every row in the eight tables, and the per-chain cursor including its checkpoint, hash and parent.

| Stage | Business rows | Total matching strength reads |
| --- | --- | ---: |
| Canonical block 2,385,595 | One global, one account and one brush | 1 |
| Empty replacement at the same height | One global | 1 |
| Cold inspection on a new connection | One global | 1 |
| Canonical mint replayed after reopening | One global, one account and one brush | 2 |
| Final block 2,385,596 | Same three rows | 2 |

The original run and the reopened writer each delivered the mint callback once. The owner, strength and remaining strength matched the original handler after replay. A negative control in a temporary Go build overlay subtracted one from the replayed strength. The restored brush comparison then failed with 4,999 in both strength fields against the expected 5,000.

## Reproduction

Use a dedicated PostgreSQL test database, the pinned workspace PGlite driver, and the pinned upstream checkout for the original-handler comparison.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^(TestArchivedForkRPCLogCoverage|TestSimulation(Assessment|BasePaint|TheCompact)LiveFork)$' ./historical
go test -tags simulation -p 1 -count=1 -timeout=2h -v -run '^TestSimulationBasePaint$' ./runtime
# Repeat both Go selections with -race.
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/basepaint/oracle.config.mjs --configLoader native
```

Both original-handler comparisons passed, including the 96,641-callback fixed history and its 74,704 rows. The first native ordinary run passed the BasePaint fork on both backends and the full BasePaint history on PostgreSQL. PGlite processes were killed during the initial Compact fork and the longer BasePaint history while other jobs were active.

The BasePaint live fork passed with the race detector on PostgreSQL (25.88 seconds) and PGlite (77.49 seconds). The ordinary run passed the same two backend checks in 9.06 and 42.04 seconds. Rerunning the original Compact ordinary PGlite case on its own also passed. The tagged Go module compiled and vet passed.

After the interrupted runs, the PGlite full history completed in 187.29 seconds in ordinary mode. The race history passed on both PostgreSQL (173.51 seconds) and PGlite (281.48 seconds). Each native full run checked all 96,641 callbacks, 2,789 distinct historical reads and 74,704 rows. The nine archive-filter cases and the assessment, BasePaint and Compact fork checks also passed in both modes. PostgreSQL was version 14.24 and PGlite was version 0.2.13. The full production-module regression is tracked separately.
