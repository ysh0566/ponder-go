# Database restart between mixed-source Go callbacks

After a two-chain indexer switches RPC providers, the replacement branch on chain 101 registers a different factory child. Its second transaction triggers four Go callbacks in order. Each callback writes one business row. The test stops the actual database engine after the selected write and before its transaction commits. It inspects the reopened store before any Go handler resumes. [Recovery checks](../../../runtime/mixed_source_engine_recovery_test.go) · [Anvil branches and handler assertions](../../../runtime/mixed_source_reorg_test.go)

| Interrupted replacement callback | Committed replacement rows on chain 101 | Durable checkpoint |
| --- | --- | --- |
| Incoming account transaction | None | End of block 1 |
| Child contract log | Incoming transaction | Transaction index 1 in block 2 |
| Child contract CALL | Incoming transaction and log | Log index 1 for transaction 1 |
| Incoming native transfer | Incoming transaction, log and CALL | Trace index 0 for transaction 1 |
| Dependent peer log on chain 202 | All four | End of block 2 on chain 101 |

The CALL and the transfer have the same checkpoint. The recovered writer executes the interrupted transfer and keeps the committed CALL. The test checks the replacement header and the two factory filters before recovery. It then checks every business row, the invocation order on each chain and the final checkpoints. A second cold reopen preserves the results. [Event receipts and atomic writes](../../../store/store.go) · [Previous CALL and peer-log interruption tests](../native-mixed-engine-recovery/RESULT.md)

Isolated keeps the peer’s committed observation of 23 throughout the fork. Default multichain and Omnichain roll back the peer and replay its log against the replacement value, producing `23/11`. Default multichain also clears its pending replay marker after catch-up. A peer-log interruption applies only to those two global orderings.

## Verification

Go 1.25.11 ran the matrix against Anvil 1.8.5, PostgreSQL 14.24 and PGlite 0.2.13. Each mode covered 14 PostgreSQL and 14 PGlite cases. The worker uses the ordinary application launcher. After the engine stops, a bounded query on the same in-flight transaction verifies that the transaction has failed. The test permits the other chain to observe the database exit first and cancel its worker.

```sh
for backend in postgres pglite
do
  cases="^TestMixedSourceEngineRecovery$/.*/^${backend}$"
  go test -p 1 -count=1 -timeout=30m -run "$cases" ./runtime
  go test -race -p 1 -count=1 -timeout=30m -run "$cases" ./runtime
done
```

A negative control deliberately acknowledged the transfer on reopen without executing its writes. The multichain PostgreSQL case detected the missing business row. At the pinned upstream revision, six matching crash-recovery and revert tests passed on disposable PostgreSQL. The name filter excluded the other 23 tests in those files. [Upstream reproduction command](../native-mixed-engine-recovery/RESULT.md#reproduction)

These tests exercise abrupt database-process exits during a provider switch and a fork. Physical power loss remains a separate acceptance task.
