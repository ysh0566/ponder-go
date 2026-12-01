# Super-assessment from raw historical RPC

The fixed Ponder 0.18.2 seed selects seven callbacks over Ethereum, Optimism and Base. The managed finalized Go writer reads complete blocks from a local HTTP replay. It reads the full call tree of every Ethereum transaction, paginates both contract log filters and reads receipts for matching events. The writer compiles the same Go handlers used for the event-level comparison. [Reference schema and handlers](../../simulation/super-assessment/app.go) · [Managed writer test](../../../historical/simulation_super_assessment_rpc_test.go)

The collector checks each block’s height, hash, parent hash and timestamp against the reference headers, every transaction position and hash, and the transaction hash attached to every trace root against the respective full transaction. For receipts it checks the full block transaction list, each index and hash, the canonical block identity and the status. A recorded log request includes the address and topic filters even when the response is empty. The HTTP replay accepts an inclusive subrange of that exact filter and records which heights the writer requested. [Collector](../../simulation/super-assessment/capture_rpc.py) · [Raw block acquisition](../../simulation/raw_rpc.py)

The saved full blocks contain all transactions. For the lightweight form of `eth_getBlockByNumber`, the local server returns the same header and one hash per transaction. The data include the genuine predecessor of each chain’s first source range. The selected published seed has 351 traced Ethereum blocks, a 251-block Optimism account range with no matching transactions and two disjoint 251-block ranges on Base.

The fixture uses finalized heads at the three source ends and disables RPC caching. The upstream oracle selects the same callback filters for the published seed. Full responses contain 132,977 transactions. Each SHA-256 identifies this capture's canonical JSON, including the exact recorded log filters, returned arrays and the predecessor header. The optional fields supplied by an archive node can affect its digest.

| Chain | Full blocks | Transactions | Trace roots | Blocks with receipts | SHA-256 |
| --- | ---: | ---: | ---: | ---: | --- |
| Ethereum | 351 | 66,489 | 66,489 | 6 | `49467a1e41d78d014311fb02e88112b307329870cddd2202394d5b1311a01581` |
| Optimism | 251 | 7,327 | 0 | 0 | `3c4869e66b19b63e2c4ee1c63655b4dd3fd2408fbc4cf7bb63f14d1f2c96dd7d` |
| Base | 502 | 59,161 | 0 | 5 | `4a5dd7445a724e104c94e8673c52d9e9415427ad0813224b06d754164ea8e392` |

## Independent checks

Changing the transaction hash of receipt 113 at Ethereum block 22,569,429 made the collector reject the receipt and the managed writer report a mismatch with the transaction at index 113. Changing only the reference end timestamp on the zero-event Optimism chain by one second failed the finalized timestamp assertion before opening the writer. A scoped successful replay checked all six tables for both Base ranges, the Optimism range and one Ethereum block on PostgreSQL and PGlite. A second PostgreSQL run included the account transactions and 35 matching contract calls at Ethereum block 22,569,429.

The six upstream tables contain two business checkpoints, 10,847 block rows, 10,841 transaction rows, 13 receipt rows, 10,828 call trace rows and five log rows. The checkpoint row for each emitting chain belongs to the application. After closing the writer, the test reopens the business database and checks the latest, finalized, safe and runtime cursor values for all three chains. Each must encode the independently expected timestamp, chain ID, height and end-of-block position, including on Optimism. [Independent upstream reference](../native-super-assessment-history/RESULT.md)

## Verification

| Backend | Ordinary | Go race detector |
| --- | ---: | ---: |
| PostgreSQL 14.24 | 53.96 s | 156.43 s |
| PGlite 0.2.13 | 136.41 s | 252.06 s |

The first PGlite race run lost its engine process when the shared working environment reached its memory limit. The completed retry ran the same race binary and fixture with `GOMAXPROCS=2`, a 110 MiB Go heap target and a 128 MiB Node old-space limit. Each run used Go 1.25.11. The pinned application reproduced its reference in PostgreSQL. The existing normalized replay passed on both engines with and without the race detector, and the separate 753-block assessment still passed the stronger end-checkpoint assertions on PostgreSQL. All packages compiled with the archive test tags, vet passed, and all 74 finite-history guards passed. Full-module ordinary and race results are tracked separately.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL database and install the pinned PGlite driver. Use separate writable directories for the archive and retained test fixtures. After collection, the Go commands use local RPC and database connections. [Endpoint settings](../../../docs/USAGE.md#复现-super-assessment-历史对账)

```sh
export PONDER_SUPER_ASSESSMENT_RPC_ARCHIVE="$(mktemp -d)"
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
python3 parity/simulation/super-assessment/capture_rpc.py "$PONDER_SUPER_ASSESSMENT_RPC_ARCHIVE"
go test -tags 'simulation superassessmentarchive' -p 1 -count=1 -timeout=2h -v -run '^TestSimulationSuperAssessmentRPC$' ./historical
go test -race -tags 'simulation superassessmentarchive' -p 1 -count=1 -timeout=2h -v -run '^TestSimulationSuperAssessmentRPC$' ./historical
```
