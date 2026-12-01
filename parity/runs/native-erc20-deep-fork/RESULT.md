# ERC-20 cold recovery from a five-block rollback

The fixed Ponder 0.18.2 RPC simulator published five Ethereum heads for this case. It first published canonical blocks 13,146,902 and 13,146,903, advanced to 13,146,906, then returned an empty sibling of block 13,146,902. Its parent was the canonical block at 13,146,901. The next publication was canonical block 13,146,910. The test runs the original simulator with the published seed, a fresh PostgreSQL block cache and the Adventure Gold headers. The original ERC-20 handlers and indexing store independently produce the business snapshots. [Oracle](../../simulation/reference-erc20/oracle.test.mjs) · [Seed, heads, event IDs and table digests](../../simulation/reference-erc20/deep-fork.json)

The Go writer uses default multichain ordering and the 180-second reorg window. The seed's 100 unfinalized blocks determine the simulator's opening height. To prepare the deployment, the writer processes the original application's history up to block 13,146,900 using the recorded logs with cache writes disabled. Reopening the same deployment with the same compiled source configuration enables RPC caching for the live publications and through application completion.

## Business state and RPC cache

| Last canonical height represented by the business data | Accounts | Allowances | Transfers | Approvals |
| ---: | ---: | ---: | ---: | ---: |
| 13,146,901, also the state of the empty replacement | 1,230 | 603 | 3,516 | 1,115 |
| 13,146,906, the displaced tip | 1,233 | 605 | 3,524 | 1,118 |
| 13,146,910, the recovered tip | 1,238 | 608 | 3,533 | 1,124 |

Eight transfers and three approvals disappear on rollback. The Go checks compare all four table digests at each of these points, including after closing and reopening the database on the empty branch. They require every higher orphaned header to disappear. The cache must hold the replacement hash, clear the displaced transactions and logs, and restore the exact 133 canonical transaction hashes at the replacement height when the main chain returns. Recovery emits 26 expected event IDs in order. The application finishes at block 13,147,000 after receiving later confirmation headers and compares all 6,925 final business rows with the pinned application. [Native replay](../../../runtime/simulation_erc20_deep_fork_test.go) · [Cold reopen and business verification](../../../runtime/simulation_erc20_fork_test.go)

## Verification

The original release reproduced all three reference cases. Go 1.25.11 passed the five-block replay on PostgreSQL 14.24 and PGlite 0.2.13, both ordinarily and with the race detector. The existing two-fork replay also passed on PostgreSQL after sharing the replay harness. The initial PGlite ordinary run lost its engine to the shared environment's memory limit after closing on the empty branch. The successful PGlite runs used two Go schedulers, a 100 MiB Go heap target, GOGC=30 and a 128 MiB Node old-space limit.

Disabling the lower-head check with a temporary Go overlay made the replay fail at height 13,146,902 because the persisted header still carried the displaced canonical hash. Changing a captured transaction's block hash caused the collector to reject its position. Removing one trailing transaction from the otherwise valid capture failed the independent hash-list precondition before the database opened. Tagged package compilation, Go vet and all 74 finite-history guards passed. These focused runs supplement the separately tracked full-module regression.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL database and install the pinned PGlite driver. The upstream comparison needs the pinned checkout in `PONDER_UPSTREAM` and a test database user with `CREATEDB`. The capture covers all 125 blocks between 13,146,900 and 13,147,024 inclusive. It verifies each full RPC block against the checked-in headers and transaction positions before reuse. This capture contained 23,407 transactions. A second provider (BlockPi) returned the same 133 transaction hashes, in order, via `eth_getBlockByHash` at the fork height. The Go replay pins the SHA-256 of their sorted, newline-separated hashes to `5e42036bf90ad4619a0ec0c693e710871080c2807d576bc9be747037074ff5a5`. Its canonical JSON digest was `10282ffd47fc6bac667988ea22a2da83956ea2cfb6068904d3433da2a98708ee`. Optional fields returned by archive providers can affect the digest. [Collector](../../simulation/reference-erc20/capture_live.py) · [Go usage](../../../docs/USAGE.md#复现-erc-20-五块回滚与冷重启)

```sh
export PONDER_ERC20_FORK_RPC_ARCHIVE="$(mktemp -d)"
python3 parity/simulation/reference-erc20/capture_live.py "$PONDER_ERC20_FORK_RPC_ARCHIVE"
go test -tags 'simulation erc20forkarchive' -p 1 -count=1 -timeout=40m -v -run '^TestSimulationReferenceERC20DeepFork$' ./runtime
go test -race -tags 'simulation erc20forkarchive' -p 1 -count=1 -timeout=40m -v -run '^TestSimulationReferenceERC20DeepFork$' ./runtime
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/reference-erc20/oracle.config.mjs --configLoader native
```
