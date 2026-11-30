# Recovering factory transfers after a database process exits

Two chains listen to a factory's creation log and to both directions of native-value transfers at the discovered child. On the old branches the child ends in `2222`. Chain 1 replaces block 2 and registers the child ending in `4444`. Chain 2 retains its original history. The recorded RPC responses include block headers, transactions, receipts, callTracer trees, a transfer to self and a two-wei internal transfer. The pinned 0.18.2 trace adapter and event builder reproduce all 48 expected transfer callbacks across the two input branches and chains. [Raw inputs and expected events](../../../historical/testdata/factory-transfers-17c6d5ba.json) · [Upstream comparison](../../../historical/testdata/mixed-transfer-oracle.cjs)

Each Go callback validates the receipt, transfer amount and addresses, transaction hash, checkpoint and trace path. It records the event and updates the child's cumulative net wei in the business transaction. Omnichain also appends to a shared transcript in that transaction. The self-transfer has one checkpoint and fires both registered callbacks. A credit and a debit at that checkpoint leave net wei unchanged. [Go test and balance checks](../../../historical/mixed_transfer_engine_test.go) · [Fork and process interruption](../../../historical/mixed_engine_recovery_test.go)

| Ordering | Interruption during replay of block 3 | Balance visible inside the uncommitted transaction |
| --- | --- | --- |
| Default multichain, Isolated and Omnichain | First incoming transfer to the replacement child on chain 1 | +3 wei after the one-wei credit |
| Omnichain | Internal transfer out of the original child on chain 2 during peer replay | −5 wei after the two-wei debit |

Each scenario stops the dedicated PostgreSQL server, PGlite business process or PGlite sync process. At the interruption the SQL engine has returned the pending event row and net amount. The writer reports the failed operation and stays unready. Reopening the same databases validates the durable balances against the canonical events through each chain's recovered cursor before running any callback. The interrupted event row is absent, and replay redelivers it. Both cold opens verify every final business event, the two canonical heads, and net amounts of +6 wei on chain 1 and −9 wei on chain 2. Isolated verifies the peer's safe head and rows. Omnichain verifies the global transcript, finalized checkpoint, factory registrations and cached receipts.

## Reproduction

From the repository root, set `PONDER_M45_TEST_ROOT` to a writable test directory and set `PONDER_TEST_POSTGRES_BINDIR` to the PostgreSQL utilities (or configure the disposable PostgreSQL image). Install the pinned PGlite driver. For the event comparison, set `PONDER_UPSTREAM` to the pinned checkout with its core dependencies installed.

```sh
node historical/testdata/mixed-transfer-oracle.cjs
selection='^TestDualStoreFactoryTransferEngineRecovery$'
go test -p 1 -count=1 -timeout=1h -v -run "$selection" ./historical
go test -race -p 1 -count=1 -timeout=1h -v -run "$selection" ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
node --test tools/finite-historical-path-guards.test.mjs
```

From the pinned checkout's `packages/core`, run the following selection once with `DATABASE_URL` set to a disposable PostgreSQL instance and once with it unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 \
  src/runtime/events.test.ts src/sync-realtime/index.test.ts src/database/index.test.ts \
  -t 'decodeEvents\(\) transfer|trace index ignores traces that match no filter|block event with transfer|finds common ancestor|crash recovery reverts rows'
```

All 12 transfer interruptions passed in both ordinary and race builds. Four neighboring PostgreSQL account-transaction interruption tests passed. A negative control preserved all event markers but omitted the two-wei debit during peer replay. The final check reported −7 wei on chain 2 and expected −9. Both backends passed all five selected original tests, with 54 cases outside the selection. After integrating the simultaneous-fork tests, the PostgreSQL nested-debit case passed again, all 51 packages compiled, repository-wide Go vet passed and the 74 inventory checks passed.
