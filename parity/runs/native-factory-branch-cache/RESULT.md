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

## Verification results

The product revision is `cb8ec6ed65129a0fcbf65847163a452d9cedf8c4`. All 53 packages built and passed `go vet -p 1 ./...`. Ordinary and race runs of `^TestManagedFactory` each passed 34 leaf cases. Both backends and both ordering modes passed the new two-chain recovery check in both runs.

Across the runtime and database selections, 50 leaf cases passed in ordinary mode and the same 50 passed with the race detector. Each backend contributed eight database cases covering both bounded orderings, live reorgs with caching enabled and disabled, failed acquisition of a header or a log, and invalid recovery ancestry. The host killed PGlite processes under memory pressure in earlier attempts. The completed PGlite cases ran serially.

A separate request-identity probe kept the block hashes fixed and changed the chain ID, parent address and topic in turn. Each change requested three blocks again. Switching back to the previously warmed request made zero additional log calls in both modes.

Two temporary source overlays checked the sensitivity of the runtime test. Bypassing a warm cache hit failed the node-read assertion. Disabling the retry after a cached registration failed to decode failed the child-set assertion. The original implementation passed both checks.

The pinned upstream command below passed all nine selected sync-store cases on PostgreSQL and all nine on PGlite. Vitest excluded the other 29 cases in that file with the name filter.

```sh
cd ../ponder-upstream/packages/core
node_modules/.bin/vitest run --maxWorkers=1 src/sync-store/index.test.ts -t 'ChildAddresses|RpcRequestResult'
```
