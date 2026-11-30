# Assessment from raw RPC to business rows

The default multichain Go writer processes the first historical block of the pinned WETH assessment on Ethereum, Optimism and Base. Its setup and event handlers write to a fresh business and sync deployment. The check compares all six fields of each final row, the three durable cursor hashes and heights, and the identity and order of every callback within each chain. [Go test](../../../historical/simulation_assessment_rpc_test.go) · [Go handlers](../../simulation/assessment/app.go) · [Expected results](../../simulation/assessment/reference-first-block.json)

| Chain | Block | Transactions and trace roots | Transfer logs | Successful transfer() calls |
| --- | ---: | ---: | ---: | ---: |
| Ethereum | 22,547,400 | 165 | 29 | 27 |
| Optimism | 136,213,300 | 22 | 3 | 3 |
| Base | 30,618,000 | 235 | 114 | 90 |

The public dRPC endpoints at `eth.drpc.org`, `optimism.drpc.org` and `base.drpc.org` supplied the responses. Each chain has the block with full transactions, the header with transaction hashes, the filtered `eth_getLogs` result and a whole-block `debug_traceBlockByNumber` call tree. The Base capture requested a callTracer timeout of 120 seconds. The capture matched every trace root's transaction hash, in order, to its full block and matched every log's block hash and transaction index. The compressed archive SHA-256 is `77e1e3deadcf2720cadf868eabd5e9e32ca6d9a0ea88f249e01650fdd701810b`. [Recorded requests and responses](../../simulation/assessment/rpc-first-block.json.gz)

For this finalized snapshot the local HTTP server pins `latest` to the real block on each chain. The configuration uses a zero reorg window and disables the RPC cache. The server matches each method and every parameter before returning a recorded response. The normal Go runtime obtains and filters its own transactions, logs and traces. The reference independently processes the corresponding blocks from the SQD archive through the pinned application's event builder, decoder, original handlers and PostgreSQL store. The original 753-block comparison continues to cover all three ranges from normalized inputs. [Reference runner](../../simulation/assessment/oracle.test.mjs) · [Full historical comparison](../native-assessment-history/RESULT.md)

## Managed chain configuration

Before the fix, opening this three-chain deployment returned `unsupported managed plan value config.sourceFunctionRef` before making any RPC request. The pinned Base and Optimism descriptors include formatter and serializer identifiers. The managed plan now encodes each descriptor with its own type tag and catalog ID. A fresh compilation reproduces the same deployment identity. Changing the formatter changes that identity. A similarly shaped user object remains distinct and unrecognized Go functions still fail plan validation. [Plan identity](../../../historical/managed.go) · [Catalog tests](../../../historical/managed_plan_test.go)

## Verification

On PostgreSQL 14.24 and PGlite 0.2.13, both the RPC test and the existing full normalized comparison passed in ordinary and race runs. Independently running the pinned reference reproduced both sets of results. Changing only one selector in the Ethereum call tree, at path `[3,0]` in transaction `0x7680d9145c9750feba9f939b816b6176832c953d80c83b7dc4761c2bb0ab6d09`, reduced the observed calls from 27 to 26 and changed the callback digest. All 29 Ethereum logs and the final rows still matched.

All 601 distinct chain IDs in the pinned catalog passed offline compilation and managed plan hashing in ordinary and race builds. Of those IDs, 68 have opaque function descriptors. All 52 packages included with the simulation build tag compiled and passed vet. All 74 historical inventory checks passed. The upstream test-case counts are unchanged by these supplemental tests.

## Reproduction

Use Go 1.25.11, a disposable PostgreSQL database in `PONDER_TEST_POSTGRES`, the PGlite 0.2.13 driver and an absolute fresh directory in `PONDER_M44_TEST_ROOT`. The Go tests run offline. The independent reference requires the pinned upstream checkout and its test dependencies. [Local setup](../../../docs/USAGE.md#复现-assessment-历史对账)

```sh
go test -tags simulation -p 1 -count=1 -run '^Test(SimulationAssessmentRPC|ManagedPlan|ManagedStable)' ./historical
go test -race -tags simulation -p 1 -count=1 -run '^Test(SimulationAssessmentRPC|ManagedPlan|ManagedStable)' ./historical
go test -tags simulation -p 1 -count=1 -run '^TestSimulationAssessment$' ./runtime
go test -race -tags simulation -p 1 -count=1 -run '^TestSimulationAssessment$' ./runtime
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/assessment/oracle.config.mjs --configLoader native
```
