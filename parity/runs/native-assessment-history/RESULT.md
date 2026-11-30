# Three-chain assessment history

The Go handlers reproduce all six columns of the three WETH `state` rows from the pinned `assessment` application. The replay checks each chain's ordered callback identities across 753 consecutive canonical block headers. A successful `transfer()` call only reads a row, so a comparison of the final rows alone would miss a dropped call. [Original handlers](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/assessment/src/index.ts) · [Reference rows, counts and SHA-256 digests](../../simulation/assessment/reference.json)

| Chain | Blocks (inclusive) | Transfer logs | Successful transfer() calls | Last event block |
| --- | --- | ---: | ---: | ---: |
| Ethereum | 22,547,400 to 22,547,650 | 10,117 | 8,687 | 22,547,650 |
| Optimism | 136,213,300 to 136,213,550 | 923 | 689 | 136,213,549 |
| Base | 30,618,000 to 30,618,250 | 20,038 | 15,732 | 30,618,250 |

The archive contains the block fields, Transfer logs and matching CALL frames needed by this application. SQD returned the transactions and parent frames used to identify reverted subtrees. The capture preserves on-chain transaction and log indices and each original trace path. The first and last Ethereum blocks also matched the 27 and 33 transfer frames in independent dRPC call-tracer responses. Public RPC log samples matched the Optimism and Base archive. The SHA-256 of the compressed archive is `2959f39fa7593e20b8e60749ced8d68a36c84afa29a2f242e4037299e4c05372`. [Capture](../../simulation/assessment/capture.py) · [Archived input](../../simulation/assessment/archive.json.gz)

On the reference side, the upstream seed selects `multichain` ordering. The pinned event builder and ABI decoder feed the original setup, log and call handlers. The original indexing store writes their results to an empty PostgreSQL database. Go independently compiles the configuration, builds and decodes events, then dispatches Go handlers through `indexing.Service` in store transactions. Both runs hash the callback name, checkpoint, transaction hash and log index or trace path in execution order within each chain. The Go checks compare the digests, the callback counts and every final row by chain ID. [Original configuration](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/assessment/ponder.config.ts) · [Reference replay](../../simulation/assessment/oracle.test.mjs) · [Go replay](../../../runtime/simulation_assessment_test.go)

This 753-block comparison starts at normalized historical input. A later HTTP RPC replay covers the first block of each range through both database backends. Full-range RPC acquisition, live cross-chain scheduling, crash recovery and randomized forks for this application still need separate verification. [Three-chain RPC replay](../native-assessment-rpc/RESULT.md) The Go runtime uses an archived input for this test only. A generated indexer uses its configured RPC endpoints.

## Verification

On PostgreSQL 14.24 and PGlite 0.2.13, Go 1.25.11 passed the comparison in ordinary and race builds. The upstream reference run reproduced the checked-in results. One negative control removed only the last Ethereum `transfer()` call, at block 22,547,650, transaction 246, trace path `[5]`. The digest and call count detected the omission while the log count stayed at 10,117. A second control changed the expected final log index for Ethereum from 383 to 384. The callback check passed and the row comparison failed on chain 1.

All 51 Go packages compiled with the simulation tag and passed vet. Repository checks passed 503 Node tests and 43 Python tests. The whole-module ordinary and race regressions run separately.

## Reproduction

With the PGlite driver installed and `PONDER_TEST_POSTGRES` pointing to a disposable PostgreSQL database, run from the repository root. Both Go variants read the checked-in archive.

```sh
go test -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationAssessment$' ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=30m -v -run '^TestSimulationAssessment$' ./runtime
```

To repeat the upstream comparison, use Node 24, set `PONDER_UPSTREAM` to the pinned checkout with its core and simulation-test dependencies installed, and use a test PostgreSQL login with `CREATEDB`. Set `PONDER_WRITE_REFERENCE=1` to write the reference file. The Python command independently fetches the finalized ranges and compares their projected contents with the checked-in archive.

```sh
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/assessment/oracle.config.mjs --configLoader native
python3 parity/simulation/assessment/capture.py
```
