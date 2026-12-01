# ERC-20 restart after repeated block-read failures

An immutable mainnet excerpt covers heights 13,145,877 through 13,145,975 inclusive. The Go indexer starts with empty business tables and exposes the rest of the chain after reporting readiness at the first height. Ponder 0.18.2's published seed `f9ecd61178de5a6b2fcdee26f836dd23ed8ffd8b3d50f33f72ee62e84acf97ef` chooses multichain ordering, a zero-block reorg window, disabled callback RPC caching and a 5% simulated request failure rate.

The reference test submits a full block-by-number request for each height to the pinned simulator and retries until the block hash matches the archive. A temporary PostgreSQL database backs the simulator. Initial requests fail twice at 13,145,890 and 13,145,958, and once at 13,145,894, 13,145,900, 13,145,920, 13,145,922, 13,145,955 and 13,145,974. The Go transport reproduces all ten failures. [Seed, block failure counts, checkpoints and row digests](../../simulation/reference-erc20/repeated-rpc.json)

Block 13,145,958 contains Transfer, Transfer, Approval and Transfer at log indices 58, 147, 148 and 162. The middle two belong to transaction 120. After writing the approval's business data, the test independently injects a SQL division by zero. The indexing run exits with SQLSTATE `22012`. On reopening the same deployment, its durable checkpoint equals the second transfer's event ID. The next writer runs the approval and last transfer in order and commits the end height. The pinned application's handlers and indexing store provide the expected content of all four tables.

| Business table | At reopen | At block 13,145,975 |
| --- | ---: | ---: |
| account | 40 | 46 |
| allowance | 14 | 16 |
| transfer_event | 98 | 108 |
| approval_event | 19 | 22 |

The Go tests compare the count and SHA-256 digest of each table on both PostgreSQL and PGlite. A separate local control acknowledges the recovered approval without storing its business rows, then reaches the end checkpoint. The allowance table still has 16 rows, but its SHA-256 changes from `a1a309fa…` to `65dc3ae1…`.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL server and install the pinned PGlite driver. Run the following commands from the repository root. The reference comparison additionally requires the pinned Ponder checkout and its simulation and core dependencies.

```sh
go test -tags simulation -p 1 -count=1 -v -timeout=10m -run '^TestSimulationERC20RepeatedRPCRestart$' ./runtime
go test -race -tags simulation -p 1 -count=1 -v -timeout=10m -run '^TestSimulationERC20RepeatedRPCRestart$' ./runtime
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/reference-erc20/oracle.config.mjs --configLoader native
```

[Go replay](../../../runtime/simulation_erc20_repeated_rpc_test.go) · [Reference comparison](../../simulation/reference-erc20/oracle.test.mjs) · [Full 2,001-block history](../native-seeded-erc20/RESULT.md)
