# BasePaint rollback after a failed mint replay

The test uses the captured first BasePaint brush mint on Base. The Go writer processes an HTTP 503, follows an empty sibling, shuts down on the sibling, and then sees the canonical block again. During the first retry of the mint, the original Go handler reads the archived strength and stages its brush and account writes. Its wrapper executes `SELECT 1 / 0` in the same callback transaction. The run must return a division-by-zero error. [Go scenario](../../../historical/simulation_basepaint_live_fork_test.go) · [Fork and restart checks](../../../historical/simulation_archived_fork_test.go)

| Observation | Business state and durable position | Cumulative historical strength reads |
| --- | --- | ---: |
| Original mint | Global, account and brush at Base 2,385,595 | 1 |
| Empty sibling and first cold inspection | Global row only, sibling hash at 2,385,595 | 1 |
| Cold inspection after the failed replay | All eight tables match the empty-branch snapshot. The cursor is at the common parent, block 2,385,594. The deployment has one recovery and is not serving. | 2 |
| Successful retry and final block | The mint has the original event ID and transaction hash. All eight tables match the canonical snapshot, including brush strength and remaining strength of 5,000. The cursor reaches 2,385,596. | 3 |

The original Ponder 0.18.2 callback generated the eight-table reference snapshots. Its focused comparison used the captured logs and the historical result of `strengths(1)` on an isolated PostgreSQL database. The injected SQL failure is a Go-specific acceptance check. [Original-handler comparison](../../simulation/basepaint/oracle.test.mjs) · [Input and expected results](../native-basepaint-live-fork/RESULT.md)

## Reproduction

Use a disposable PostgreSQL instance for `PONDER_TEST_POSTGRES`, the pinned PGlite driver and a new fixture root. The two Go cases can run separately on each backend.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationBasePaint(LiveFork|ReplayWriteFailure)$' ./historical
go test -tags simulation -race -p 1 -count=1 -timeout=20m -run '^TestSimulationBasePaint(LiveFork|ReplayWriteFailure)$' ./historical
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/basepaint/oracle.config.mjs --configLoader native -t 'first brush mint'
```

A temporary Go test overlay moved the injected SQL error before the mint handler. PostgreSQL still rolled back, but the new test failed at the cold inspection because it saw zero replay callbacks and only one cumulative strength read. This checks that the fixture actually reached the handler before the write failure.

The new replay-failure scenario passed on PostgreSQL 14.24 and PGlite 0.2.13 in ordinary and race builds. One earlier combined PGlite attempt lost its engine under host memory pressure. Each PGlite scenario was then run in its own process with a fresh fixture directory. The focused original-handler oracle passed one selected case and excluded the unrelated full-history case with the name filter. The simulation-tagged module built and passed vet for 57 packages. The production-module regression runs separately.
