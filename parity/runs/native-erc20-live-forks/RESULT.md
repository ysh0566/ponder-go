# ERC-20 recovery from two live forks at the same height as the indexed tip

The native Go indexer runs the Adventure Gold application over its original Ethereum range, 13,145,000 through 13,147,000. A second published simulation seed supplies the Omnichain ordering, a 50-second reorg window and disabled RPC caching. Using the shallow-fork selection in the pinned RPC simulator, the oracle takes the first two eligible heights with both Transfer and Approval logs. The alternate header keeps the canonical parent and timestamp and has the simulator's derived hash, empty transaction list and zero bloom. [Go test](../../../runtime/simulation_erc20_fork_test.go) · [Upstream fork selection](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/src/rpc-sim.ts#L649) · [Seed, event IDs and table digests](../../simulation/reference-erc20/live-forks.json)

The test controls publication of the heads. It lets the Go writer commit the canonical tip, replaces that tip with the empty block and exposes the canonical branch again. At the second empty tip it stops the writer and closes the connection or PGlite process. Before resuming it reads the same deployment's stored header, business checkpoint and all four tables. It uses the public `runtime.NewSourceIndexer` entry point with fixed source bounds on both openings.

| Height | Canonical callbacks | Account rows before → through | Allowances | Transfers | Approvals |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 13,145,320 | 4 transfers, 3 approvals | 225 → 228 | 81 → 82 | 493 → 497 | 120 → 123 |
| 13,145,409 | 3 transfers, 1 approval | 302 → 303 | 124 → 124 | 690 → 693 | 200 → 201 |

The reference oracle runs the original indexing functions against PostgreSQL through each selected height and its predecessor. It independently hashes all rows and columns of each table. At each temporary empty tip all four Go tables must match the predecessor snapshot. Restoring the canonical tip must emit the same ordered event IDs and reproduce the canonical snapshot. The second block updates an existing allowance, so row count alone would miss a wrong amount. The cold reopen must still show the second empty block and its predecessor's business state before any handler executes.

The last 24 headers follow the application's ending block and give it 205 seconds of confirmations. Every parent hash links back to the existing mainnet archive. The indexer completes the finite range and compares all 6,925 final rows by primary key and value with the original application's reference tables. [Confirmation headers](../../simulation/reference-erc20/completion-headers.json) · [Full application archive and table provenance](../native-seeded-erc20/RESULT.md)

Two PostgreSQL negative controls exercised different failures. Accepting the original block solely because it had the same height left the wrong block hash at the first empty tip. Acknowledging the recovered Approval callback without applying its writes left 124 allowance rows as expected, but their content digest matched the predecessor instead of the restored canonical snapshot.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a dedicated test PostgreSQL cluster and install the pinned PGlite driver. The Go tests use the checked-in archives. The upstream oracle requires the fixed 0.18.2 source, its core and simulation dependencies and a test login with database creation privileges. Run from the Go repository root.

```sh
selection='^TestSimulationReferenceERC20LiveForks$'
go test -tags simulation -p 1 -count=1 -timeout=1h -v -run "$selection" ./runtime
go test -tags simulation -race -p 1 -count=1 -timeout=1h -v -run "$selection" ./runtime
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/reference-erc20/oracle.config.mjs --configLoader native
go test -tags simulation -p 1 -run '^$' ./...
go vet -tags simulation -p 1 ./...
```

The new two-fork scenario passed on PostgreSQL 14.24 and PGlite 0.2.13 in ordinary and race builds. The existing ERC-20 live-restart control passed on PostgreSQL and the historical control passed on PGlite in ordinary mode. All 51 Go packages compiled with the simulation tag, go vet passed, and the 74 evidence checks passed. Full-module ordinary and race verification is tracked separately.

The two selected application oracles passed against a dedicated PostgreSQL cluster. The original core database revert and realtime common-ancestor tests also passed on PostgreSQL and PGlite, with three cases selected and 38 filtered out on each backend. To rerun the core comparison, execute the following in the pinned upstream `packages/core` directory, with a dedicated `DATABASE_URL` for PostgreSQL and with that variable unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 src/database/actions.test.ts src/sync-realtime/index.test.ts -t 'revert\(|finds common ancestor'
```

The confirmation headers were retrieved from the SQD `ethereum-mainnet/finalized-stream` data set with `includeAllBlocks` over heights 13,147,001–13,147,024, requesting number, hash, parent hash and timestamp. BlockCypher independently returned the same final hash and parent. [Confirmation tip](https://api.blockcypher.com/v1/eth/main/blocks/13147024?txstart=1&limit=1) To regenerate the fork schedule and snapshots, run the oracle command above with `PONDER_WRITE_REFERENCE=1` and `-t 'derive shallow forks'`.

This scenario exercises two shallow same-height replacements and a controlled shutdown on the empty branch. Other seeds, deep forks and process or host failure during these application callbacks remain separate verification work.
