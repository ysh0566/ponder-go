# Super-assessment Base mint fork across three chains

The managed Go writer indexes the Base mint at block 10,500,062 alongside Ethereum block 22,569,546 and Optimism block 133,000,000. A temporary HTTP 503 precedes the switch to a synthetic empty Base sibling. The test closes the deployment, reads the six tables and all three durable heads on a fresh connection, and then reopens the deployment to restore the mint. [Live test](../../../historical/simulation_super_assessment_live_fork_test.go) · [Original handlers and reference](../../simulation/super-assessment/oracle.test.mjs)

The source registry, ordering, indexed topics, account directions and trace filters come from the published seed `f6ed9fe614a4e988f7274f566a5a98d61028de8f1de5428b9398b0b195177438`. The test clips each active source to the selected heights. The original application's six tables and callback streams are computed for the canonical and empty branches in separate fresh PostgreSQL databases. The fixed-history reference independently yields the same rows when restricted to these callback IDs. [History reference](../native-super-assessment-history/RESULT.md) · [Live rows, callbacks and heads](../../simulation/super-assessment/live-fork.json)

| Table | Canonical Base mint | Empty sibling and cold inspection | Restored canonical chain |
| --- | ---: | ---: | ---: |
| checkpoints | 2 | 1 | 2 |
| blocks | 4 | 3 | 4 |
| transactions | 4 | 3 | 4 |
| transaction_receipts | 1 | 0 | 1 |
| traces | 3 | 3 | 3 |
| logs | 1 | 0 | 1 |

The three Ethereum contract calls remain present throughout. Optimism contributes a durable scan head and no business checkpoint. After reopening, the writer emits one Base callback with the original event ID. Its receipt and log return, and empty Base block 10,500,063 advances the final cursor. The native comparison checks every column and the callback identities on each chain. A temporary negative control suppressed the event's transaction receipt only after reopening. The restored comparison then found zero receipt rows against the expected one.

## Interrupted mint replay

On the first restart from the empty Base branch, the Go handler processes the mint at height 10,500,062. Before returning, it joins the block, transaction, receipt, log and business checkpoint on the mint's identity. The query sees all five rows in the event transaction. A division-by-zero SQL statement then fails that transaction. [Go test](../../../historical/simulation_super_assessment_live_fork_test.go) · [Base mint transaction](https://basescan.org/tx/0xb1963367e17b976b33a8cc145a3a3012d92b67221ce269b51f1cab0701d9a380)

After closing the writer, a fresh connection reads the same ten business rows as on the empty branch. All three Ethereum traces are present. The Base cursor points to the mint's parent at 10,500,061, the other two cursors match their recorded heads, and the deployment reports one recovery with serving disabled. On the next open, only the Base mint callback runs again. The six tables match all 15 canonical rows and the last Base block advances the cursor to 10,500,063. [Upstream row and callback snapshots](../../simulation/super-assessment/live-fork.json)

Both the original fork and interrupted replay passed on PostgreSQL 14.24 and disk-backed PGlite 0.2.13 in ordinary and race modes. The interrupted replay alone produced the following test durations.

| Mode | PostgreSQL | PGlite |
| --- | ---: | ---: |
| Ordinary | 10.20 s | 46.52 s |
| Race | 43.07 s | 93.89 s |

A PostgreSQL negative control deliberately expected the canonical rows immediately after the interrupted replay. It failed on the business checkpoint table, which contained one row where the altered expectation required two.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=30m -run '^TestSimulationSuperAssessment(LiveFork|ReplayWriteFailure)$' ./historical
go test -race -tags simulation -p 1 -count=1 -timeout=30m -run '^TestSimulationSuperAssessment(LiveFork|ReplayWriteFailure)$' ./historical
```

## Chain data

Five full canonical blocks contain 127 transactions, with one predecessor header per chain. Ethereum has a complete trace root for each of its 72 transactions. All 127 receipts were checked against the corresponding transaction hashes and positions. Hash-scoped contract logs on Base and Ethereum were cross-checked against the receipts. The capture stores all eight logs at the selected contract addresses so the live RPC can filter topics at the requested positions. The original handlers select one Base log. A fresh second pass produced the same compressed bytes. Optimism returned an empty RPC result for a block receipt request on the first recapture attempt; retrying against the same endpoint returned the recorded receipts.

| File | SHA-256 |
| --- | --- |
| [Recorded chain data](../../simulation/super-assessment/live-blocks.json.gz) | `d372a90250b73cfa175bd61ad6b690b62a26fac632638a39dad001e509d211be` |
| [Original-handler reference](../../simulation/super-assessment/live-fork.json) | `620c9f5c1341a276bf119349bf34fd58c08f3d1ed54cf06abad63ceba73dc169` |

## Verification

| Selection | PostgreSQL 14.24 | PGlite 0.2.13 |
| --- | ---: | ---: |
| Three-chain live fork | 9.63 s | 39.44 s |
| Three-chain live fork with the Go race detector | 34.69 s | 88.78 s |
| Full 32,536-row fixed-history replay | 3.67 s | 33.95 s |
| Full fixed history with the Go race detector | 13.14 s | 55.94 s |

The same ordinary and race selections passed the existing assessment, BasePaint and The Compact live-fork tests and all 13 archive log-filter cases. Both original-handler reference tests passed with the pinned seedrandom 3.0.5 dependency. An initial checkout without that dependency could not load the oracle. All 57 packages under the combined simulation and archive build tags compiled, and Go vet passed. The ordinary and race runs of the full production module are tracked separately. The times above describe regression tests on selected fixtures.

## Reproduction

Use a dedicated PostgreSQL test database and the pinned PGlite driver. Native tests consume the bundled RPC capture offline.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=40m -v -run '^(TestArchivedForkRPCLogCoverage|TestSimulation(SuperAssessment|Assessment|BasePaint|TheCompact)LiveFork)$' ./historical
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationSuperAssessment$' ./runtime
# Repeat both Go selections with -race.
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/super-assessment/oracle.config.mjs --configLoader native
```

Use an empty directory to recapture from archive endpoints. Endpoint overrides follow the super-assessment historical capture settings.

```sh
python3 parity/simulation/super-assessment/capture_live_fork.py "$(mktemp -d)" /tmp/super-live-blocks.json.gz
```
