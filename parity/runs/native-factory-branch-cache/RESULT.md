# Reusing factory logs during branch recovery

A managed Go writer recovers its factory child set from the authenticated branch at a historical cursor or during live startup and replay. A cache-enabled restore records verified `eth_getLogs` responses under the RPC request for the chain, explicit block hash, addresses and topics. It records the height for finalized deployment imports and preserves empty results. The next restore still reads the blocks and walks the parent hashes. Each reused log must match the selected block and transaction. A replacement hash gets its own lookup. [Recovery](../../../runtime/source_managed_factory.go) · [Cache validation](../../../runtime/source_managed_factory_logs.go) · [Usage](../../../docs/USAGE.md#恢复时复用按区块哈希查询的工厂日志)

## Checks

The two-chain test reopens the donor at its durable cursor, then imports its finalized discovery intervals and RPC responses into a fresh deployment. Before either chain starts on the recipient, the test reads three hash-addressed entries from its sync database. Heights 1 and 3 have empty arrays and height 2 contains the expected registration. The target closes, backfills with an intentionally incomplete parent interval, and closes again. A second reopen reconstructs its cursor. The cached chain makes zero hash-addressed factory log requests and the uncached chain reads all three discovery heights. The business table contains exactly six rows, three per chain, across registration and the configured discovery end. [Database test](../../../historical/finalized_factory_bounded_test.go)

The runtime test warms a branch and changes the hash at height 3. It checks that warm restores still read headers, the new branch triggers a fresh log request, a removed response and a registration missing its child address both remain uncached, and a subsequent valid response replaces the orphan child in the restored set. An unusable cached result triggers a node read. [Runtime tests](../../../runtime/source_managed_factory_test.go)

Run the following selections with the repository's test databases.

```sh
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 -run '^TestManagedFactory' ./runtime
  go test $mode -p 1 -count=1 \
    -run '^(TestSeedBoundedFactoryDiscovery|TestRuntimeFactoryReorg|TestRuntimeFactoryAcquisitionRetry|TestRuntimeFactoryForgedRecoveryRoot)$' ./historical
done
```
