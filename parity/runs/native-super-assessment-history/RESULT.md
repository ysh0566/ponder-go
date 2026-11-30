# Super-assessment historical comparison

The Go indexer reproduced all 32,536 rows written by the Ponder 0.18.2 application across six business tables. The comparison uses the published seed `f6ed9fe614a4e988f7274f566a5a98d61028de8f1de5428b9398b0b195177438`. Its ordering is `multichain`. [Pinned application](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/super-assessment) · [Seed list](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/README.md)

| Chain | Inclusive block ranges | Distinct blocks examined | Callbacks executed |
| --- | --- | ---: | ---: |
| Ethereum | 22,569,300–22,569,650 | 351 | 10,828 WETH contract calls and 8 account transactions |
| Optimism | 133,000,000–133,000,250 | 251 | 0 |
| Base | 10,500,000–10,500,250 and 30,750,700–30,750,950 | 502 | 5 contract logs and 6 sampled blocks |

The reference compiled the original configuration and registry. The simulation's seeded callback filter retained seven declarations, including an Ethereum native-transfer callback and an Optimism account callback that matched no events. The Go test checks their effective filters and order after compiling the Go source configuration. The capture covers every height in the union of those ranges. It reads matching logs, transactions and receipts. For traces it checks transaction hashes against the canonical block, excludes reverted subtrees and preserves the surviving frames' original call paths. [Resolved declarations](../../simulation/super-assessment/plan.json) · [Collector](../../simulation/super-assessment/capture.py)

| Table | Rows | Compared fields |
| --- | ---: | --- |
| `checkpoints` | 2 | Chain and last event ID. Only Ethereum and Base delivered callbacks. |
| `blocks` | 10,847 | Callback name, event ID, chain, block number and hash. Each callback writes a row. |
| `transactions` | 10,841 | Callback name, event ID, chain, transaction position and hash. |
| `transaction_receipts` | 13 | The same fields when the callback receives a receipt. |
| `traces` | 10,828 | Callback name, event ID, chain and trace path. |
| `logs` | 5 | Callback name, event ID, chain and log index. |

The upstream run used its event builder, ABI decoder, original handlers and indexing store on a disposable PostgreSQL database. Go used its own compiler, event builder, decoder, indexing service and registered Go handler. Each implementation compared event IDs against the previous checkpoint on that chain. PostgreSQL and PGlite reproduced every row sorted by its primary key. A negative control suppressed only the Go receipt writes. The check reported zero receipt rows against the expected 13. [Reference replay](../../simulation/super-assessment/oracle.test.mjs) · [Go replay](../../../runtime/simulation_super_assessment_test.go)

A second endpoint confirmed the first, middle and final captured block headers on each chain. Five Base logs matched separate receipt lookups. The first, middle and final Ethereum calls also matched `trace_transaction` by call path, calldata and result, and their block and transaction positions matched receipts from another endpoint. A collector run using the cached captures refetched one block per chain and reproduced the decompressed archive.

## Reproduction

The Go test needs Go 1.25 or later, the PGlite driver and a disposable database in `PONDER_TEST_POSTGRES`. It reads the checked-in archive. The focused ordinary and race runs passed on both backends. All 51 packages compiled with the simulation tag and passed vet.

```sh
go test -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationSuperAssessment$' ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=20m -v -run '^TestSimulationSuperAssessment$' ./runtime
```

To run the reference, use Node 24, point `PONDER_UPSTREAM` at the pinned checkout with its core and simulation dependencies installed, and use a PostgreSQL test role with `CREATEDB`. Set `PONDER_WRITE_REFERENCE=1` to regenerate the expected tables. To refetch the historical inputs, supply archive RPC URLs using `PONDER_RPC_URL_1`, `PONDER_RPC_URL_10` and `PONDER_RPC_URL_8453`. Ethereum must support historical call traces. An optional `PONDER_TRACE_RPC_URL_1` selects a separate tracing endpoint. The first Python run fetches the entire capture. Supplying the same page directory again reuses completed blocks.

```sh
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/super-assessment/oracle.config.mjs --configLoader native
python3 parity/simulation/super-assessment/capture.py --page-dir /tmp/ponder-super-assessment-pages
```

This comparison covers event-to-table results for one fixed seed. Other seeds, historical scheduling and acquisition through the live Go runner, injected failures, restarts and live forks remain open.
