# Database recovery during a factory account transaction

Both chains register a factory log callback, child contract CALL callbacks, and an incoming transaction callback on the factory’s child address. On the original branch the factory creates the child ending in `2222` at block 2. After both chains process block 3, a fork replaces block 2 on chain 1. It now creates a child ending in `4444`. Chain 2 keeps the original child. Each callback writes to the business store. In Omnichain each also appends its name, checkpoint and transaction hash to one shared row in the same transaction. [Recovery scenario](../../../historical/mixed_engine_recovery_test.go) · [Account handler](../../../historical/mixed_account_engine_test.go)

The immutable 0.18.2 event builder runs on both branches of the existing CALL fixture. For each chain it selects one successful incoming account transaction in each of blocks 2, 3 and 4. Reverted receipts and transactions sent to a different address are excluded. The two branch-specific transaction hashes at block 3 have different transaction indices. The original child receives transaction index 2 and the replacement child receives index 3. The Go callback checks its checkpoint, transaction hash, recipient, block number and successful receipt. Its business key contains the chain and transaction hash. [Pinned event builder](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/events.ts#L181-L230) · [Upstream reference events](../../../historical/testdata/mixed-account-events.json) · [Raw blocks, factory logs and receipts](../../../historical/testdata/factory-traces-17c6d5ba.json)

| Ordering | Interrupted transaction at block 3 | State checked during recovery |
| --- | --- | --- |
| Default multichain | Replacement child on chain 1 | Canonical per-chain callbacks, rows and cursors after replay |
| Isolated | Replacement child on chain 1 | Chain 2’s safe head and rows survive rollback on chain 1 |
| Omnichain | Replacement child on chain 1, or original child on chain 2 during peer replay | Canonical callback sequence in the shared row, peer replay targets, factory births, cached receipts and global finality |

Each of the four cases targets three database processes separately. A SQL read in the callback first sees its own pending insert. Stopping the dedicated PostgreSQL server or the PGlite business process then makes the next SQL operation fail. Stopping the PGlite sync process makes a cache-backed balance read fail. The writer returns an error and stays unready. After the first cold reopen the interrupted transaction's row must be absent and the cursor must precede its checkpoint before any handlers run. The canonical callback is delivered again. A second close and reopen verifies the complete business table and heads on both chains. In Omnichain, the final canonical transcript and both child registrations are also checked again. The fixture uses zero-value transactions. Native-value transfer callbacks and host power loss remain separate verification work.

## Reproduction

Set `PONDER_M45_TEST_ROOT` to a writable test directory, install the pinned PGlite driver and set `PONDER_TEST_POSTGRES_BINDIR` to the PostgreSQL utilities (or configure the repository’s disposable PostgreSQL image). The fault tests start and stop their own database processes. From the Go repository root run the following commands.

```sh
selection='^TestDualStoreMixedAccountEngineRecovery$'
go test -p 1 -count=1 -timeout=1h -v -run "$selection" ./historical
go test -race -p 1 -count=1 -timeout=1h -v -run "$selection" ./historical
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
node --test tools/finite-historical-path-guards.test.mjs
```

To verify the account reference, point `PONDER_UPSTREAM` at the pinned 0.18.2 checkout with the core dependencies installed and run `node historical/testdata/mixed-account-oracle.cjs`. Running it with `--write` regenerates the JSON from the raw fixture. The original upstream database crash recovery, revert, realtime common ancestor and transaction-receipt index selections passed eight cases per backend on PostgreSQL and PGlite, with 62 cases outside the selection. [Reference script](../../../historical/testdata/mixed-account-oracle.cjs)

All 12 engine interruptions in the table passed in ordinary and race builds. The four preceding PostgreSQL factory CALL recovery cases also passed. In two separate negative controls the callback acknowledged delivery while omitting either a replacement account insert or the peer's shared transcript entry. The final business-table comparison caught the missing insert and the shared-order check caught the missing transcript entry. All 51 packages compiled, repository-wide Go vet passed and all 74 historical-path checks passed. After integrating the Swell archive change, we repeated the package compilation, vet and PostgreSQL peer-account interruption successfully.
