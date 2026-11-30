# Resuming a bounded Omnichain job before every end is final

A Go dual-store application can set `RuntimeOptions.OmnichainFinalizedPrefix` to commit the portion of a finite range that is final across all participating chains. The runner limits event extraction using the authenticated block headers. The business store independently enforces the common checkpoint on partial openings. A fresh opening of the same deployment can advance the prefix. Once all configured ends reach their local finality, the writer can commit the remaining events in global order and activate. [Usage](../../../docs/USAGE.md#分次回填双库-omnichain)

The block fixture gives both chains the same timestamp at each height. Chain 1 first reaches block 1 while chain 2 has reached block 4. Only chain 1's first callback is eligible. Reopening at the same heads adds no rows. Advancing the first chain to block 3, then block 4, commits the remaining callbacks in order. Each opening checks the business row, the physical and logical cursors, readiness and the activation callback. Attempts to activate the store directly while a range is incomplete are rejected.

The two-chain log fixture has four events per emitting block and two registered handlers per event. One chain reads events from its node and the other uses the sync cache. A handler error after a business write in the next prefix leaves the first eight callbacks committed. On reopening, the next eight commit. The final opening brings the durable sequence to all 32 reference callbacks and publishes the validated scan heads. The test compares callback IDs, hashes and amounts with the pinned event fixture. [Regression tests](../../../historical/omnichain_finalized_prefix_test.go)

This option runs once against an opening snapshot. Continuously ordered unfinalized writes and cross-chain rollback in the dual-store runner remain open.

## Reproduction

Run the database selections with fresh PostgreSQL 14.24 schemas and persistent PGlite 0.2.13 directories. The PGlite run uses the same directories across successive openings within a case. Set the test environment as described in the repository's database test instructions.

```bash
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 -run '^TestRuntimeOmnichain(FinalizedPrefix(Logs)?|FinalizedOrderAndReopen|FinalityWait)$' ./historical
  go test $mode -p 1 -count=1 -run '^(TestRuntimeOmnichainFinalizedPrefixAdmission|TestRuntimeOmnichainFinalityWaitAdmission|TestRuntimeOmnichainPreflightBoundary|TestOmnichainFinalizedPrefixActivation|TestOmnichainAtomicSafeReceiptBinding|TestLegacyLiveRejectsOmnichainWireFields)$' ./historical ./store
done
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
# In the pinned upstream packages/core directory
node_modules/.bin/vitest run --maxWorkers=1 src/runtime/historical.test.ts -t 'getHistoricalEvents\(\) omnichain'
```

For an independent guard check, a Go test overlay made all authenticated headers eligible for extraction. In the PostgreSQL block fixture the first callback committed. The business store then rejected the fast chain's next block with `omnichain block exceeds common finalized checkpoint`. The unmodified fixture uses the same timestamps, query size and database path through the public runner.

The selections above passed the same 64 distinct Go cases in ordinary and race modes. The selected original Ponder 0.18.2 historical Omnichain case passed on local Anvil and PostgreSQL. All 51 Go packages compiled and passed vet. The verification tools passed 503 Node checks and 43 Python checks. The complete module's ordinary and race suites are tracked separately.
