# Raw RPC replay of the full WETH assessment

The fixed application indexes WETH on Ethereum, Optimism and Base. The full-range Go integration checks the managed finite historical writer with the original multichain ordering over 251 consecutive finalized blocks on each chain. Its local HTTP RPC serves complete blocks with all transactions, WETH Transfer logs and full `callTracer` results. Both the RPC capture and the reference are keyed to the canonical hashes in the pinned assessment archive. [Go integration](../../../historical/simulation_assessment_range_test.go) · [Independent reference](../../simulation/assessment/oracle.test.mjs) · [Expected rows, callback digests and end blocks](../../simulation/assessment/reference.json)

The capture checks transaction positions in the block, every trace root in transaction order, the block hash on each log and the transaction hash at each log’s transaction index. The HTTP server serves a lightweight header by replacing the full transaction objects with their hashes. It pins the latest block to the corresponding end of the recorded range. It serves the genuine header preceding each range and reassembles inclusive log queries from the recorded per-block partitions when every filter matches. Each backend must request the predecessor and read a full block, logs and traces for every height.

The expected callback sequence comes independently from the pinned application's original handlers on its SQD historical inputs. The Go check compares every column in the three final business rows and the ordered callback counts and digests on each chain. It checks the finalized RPC heads against the independent end hashes before the backfill. After shutdown, it reads four durable checkpoints (latest, finalized, safe and runtime cursor) per chain and checks that each reaches the known end height. On Optimism the last matching event belongs to block 136,213,549 and the scan cursor must reach 136,213,550. [Complete normalized-input comparison](../native-assessment-history/RESULT.md) · [First-block recording](../native-assessment-rpc/RESULT.md)

## Replay results

| Chain | Inclusive heights | Blocks | Transactions and trace roots | WETH Transfer logs | Successful transfer() calls |
| --- | --- | ---: | ---: | ---: | ---: |
| Ethereum | 22,547,400–22,547,650 | 251 | 52,460 | 10,117 | 8,687 |
| Optimism | 136,213,300–136,213,550 | 251 | 5,362 | 923 | 689 |
| Base | 30,618,000–30,618,250 | 251 | 53,604 | 20,038 | 15,732 |

Ethereum and Optimism block and log reads used PublicNode. Base used its public mainnet endpoint and dRPC. dRPC supplied Ethereum and Optimism call trees and some Base inputs, and Tatum supplied the remaining Base trees.

The collector also records a per-chain SHA-256 digest. It hashes the canonical JSON of each full block, log array and trace array in height order. Providers can include different optional fields. These digests identify the inputs to this run.

| Chain | Capture SHA-256 |
| --- | --- |
| Ethereum | `64ca4bedd78caddb9b19387c9586733689e843c03195d8eea11dcb8b3e1560bd` |
| Optimism | `1a4ebcddd0fbc4801b731875bb4cbb99329d2649d3033ce7ee0138d5d0fa393f` |
| Base | `e1125d9526081d0da44a35d1ace650dbe84dc0df6a61c3f933eefc153bceeed1` |

The comparison covers finalized historical indexing. The checked-in three-chain prefix separately exercises the runtime that can follow unfinalized heads. A PostgreSQL control also ran that writer through 510 recorded blocks (all Ethereum and Optimism heights plus the first eight Base heights), checked its durable cursor hashes and reproduced 21,382 callbacks. A 24-block control changed the expected Optimism end hash or the expected Base callback digest. Each produced the corresponding mismatch. Another control changed a recorded trace root or the transaction hash of a log. The collector rejected both. A range-query control also rejected a different address, a different topic set, an unrecorded height and reversed bounds.

The full 753-block replay passed on PostgreSQL and PGlite, both ordinarily and with the Go race detector. The existing 753-block normalized replay and three-block runtime replay also passed on both backends in both modes. The pinned application reproduced both references, all 52 Go packages compiled with the extended tags, vet passed, and 74 finite-history guard tests passed. The independently mapped upstream declarations are listed in the [test ledger](../../test-ledger.json).

## Reproduction

This run used Go 1.25.11, PostgreSQL 14.24, PGlite 0.2.13, Node 24.19.0 and Python 3.12.14. From the repository root, use a new local capture directory, the pinned PGlite driver, a fresh fixture directory and a disposable PostgreSQL database in `PONDER_TEST_POSTGRES`. The Python collector reuses validated response files and can resume after an interruption. After capture, the two Go commands use only local RPC and database connections. Chain-specific archive and tracing endpoints can be configured separately. [Endpoint configuration](../../../docs/USAGE.md#复现-assessment-历史对账)

```sh
export PONDER_ASSESSMENT_RPC_ARCHIVE="$(mktemp -d)"
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
python3 parity/simulation/assessment/capture_rpc.py "$PONDER_ASSESSMENT_RPC_ARCHIVE"
go test -tags 'simulation assessmentarchive' -p 1 -count=1 -timeout=2h -v -run '^TestSimulationAssessmentRPCRange$' ./historical
go test -race -tags 'simulation assessmentarchive' -p 1 -count=1 -timeout=2h -v -run '^TestSimulationAssessmentRPCRange$' ./historical
```
