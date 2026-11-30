# BasePaint fixed-history comparison

The BasePaint and BasePaintBrush contracts share an inclusive Base mainnet range from block 2,385,187 to 4,000,000. The replay contains all 98,495 logs from the two contracts across 62,641 event-bearing blocks. The configuration selects multichain ordering. This comparison exercises finalized event decoding, dispatch, historical contract reads and business state. Live acquisition, forks and random fault schedules are separate checks.

## Chain inputs

A first pass collected logs in up to 10,000-block pages. A second pass requested ranges of at most 1,000 blocks and matched the address, block number and hash, transaction hash and index, log index, topics, data and removal flag of every log. The collection used the Pocket and Tenderly Base endpoints. Block timestamps came from log responses or the block header. Three additional receipt and header comparisons covered blocks 2,385,188, 3,188,957 and 3,998,138. The capture includes 2,788 distinct block-scoped `strengths(tokenId)` reads and one `epochDuration()` read. A separate sweep against the Pocket archive matched the return bytes of all 2,789 historical contract reads. The checked-in collector also reproduced three ranges at the beginning, middle and end of the input.

The uncompressed newline-delimited input has SHA-256 `aba2805123b6e12e7dbad2415a530bb23b73923fa44491bb2e63fbaa6c6b2126`. The compressed file has SHA-256 `8ab1eed1c59d732876fa58da004e85d9410542732df1ef50bb9eac1d5c165427`. Both replays run offline once dependencies and databases are available. A fresh capture requires a Base archive RPC endpoint. [Collector](../../simulation/basepaint/capture.py) · [Reproduction commands](../../../docs/USAGE.md#复现-basepaint-历史对账)

## Independent reference

The oracle loads the pinned Ponder 0.18.2 application's own registry, ABIs, handlers, schema, checkpoint encoder and indexing store. A fresh PostgreSQL database receives its business writes. Viem decodes the original logs and issues the historical calls against their captured block, address and calldata. The setup callback ran once. The seven log callbacks produced 96,641 events. Each event contributes its checkpoint ID, registered callback name and transaction hash to an ordered SHA-256 transcript.

| Business table | Reference rows |
| --- | ---: |
| `global` | 1 |
| `account` | 1,854 |
| `brush` | 1,430 |
| `contribution` | 16,650 |
| `usage` | 16,894 |
| `stroke` | 24,750 |
| `withdrawal` | 13,088 |
| `canvas` | 37 |

The eight tables contain 74,704 rows. The oracle checks the actual column names and primary key order in the upstream database. Each table digest covers all columns in the declared order, with SQL NULL preserved. Rows are ordered by the entire primary key under the C collation. This includes the full stroke payload, amounts and composite keys. A second independent run reproduced every table digest, event count and callback transcript. [Callback counts and eight digests](../../simulation/basepaint/reference.json) · [Upstream app at the pinned revision](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/basepaint)

## Native replay

The Go test compiles the source declarations, acquires an executable filter session and issues block-scoped reads through the Go indexing client. The native event builder and decoder supply each callback. It finalizes each group of up to 512 event-bearing blocks and compares the callback transcript and every business table at the end. [Go handlers](../../../runtime/simulation_basepaint_handlers_test.go) · [Replay and assertions](../../../runtime/simulation_basepaint_test.go)

```sh
PONDER_WRITE_REFERENCE=1 "$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/basepaint/oracle.config.mjs --configLoader native
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/basepaint/oracle.config.mjs --configLoader native
go test -tags simulation -p 1 -count=1 -timeout=2h -run '^TestSimulationBasePaint$' ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=2h -run '^TestSimulationBasePaint$' ./runtime
```

A PostgreSQL negative control overrode only the native withdrawal amount with zero in a temporary Go build overlay. The 13,088 withdrawal rows and callback transcript retained their expected counts. The withdrawal digest changed to `488dd939b99a5ef5921e0491431b9e112ef69994595a12a69642ffe5c61ad86f` and the table comparison failed. All 51 module packages compiled with the simulation tag and `go vet -tags simulation -p 1 ./...` passed.

The focused native replay passed on both PostgreSQL and PGlite in ordinary and race builds. Each of the four executions matched the full ordered callback transcript, historical reads, table counts and content digests.
