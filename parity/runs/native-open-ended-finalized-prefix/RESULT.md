# Reopening a finalized Omnichain snapshot with open-ended Go sources

A Go application using separate business and sync stores can omit `endBlock` on event sources when it sets `OmnichainFinalizedPrefix`. The original filters still identify cache entries. Each run scans up to its authenticated finalized snapshot, commits eligible events in global checkpoint order, then returns. An open-ended subscription keeps readiness false and the deployment views unpublished. Another run with the same configuration and a fresh `OpenID` can advance the index. Continuous unfinalized indexing and cross-chain fork replay in the dual-store runner remain open. [Usage](../../../docs/USAGE.md#分次回填双库-omnichain)

## Two-chain recovery test

Chain 1 subscribes to every block from height 1 with no end. Chain 2 registers two handlers on the same contract log. One has no end and one ends at block 1. Each handler checks the checkpoint, block hash, timestamp and decoded value against the original Ponder 0.18.2 event fixture, then appends its identity to one shared business row. The test compares the entire persisted row after each close. The PostgreSQL run uses cached logs and the persistent PGlite run reads logs from the node. Historical metrics are enabled. [Test](../../../historical/omnichain_open_ended_prefix_test.go) · [Pinned event fixture](../../../historical/testdata/runtime_omnichain_logs_source_golden.json)

| Opening | Finalized height on chain 1 | Finalized height on chain 2 | Newly committed callbacks | Total |
| --- | ---: | ---: | ---: | ---: |
| First snapshot | 3 | 1 | 8 | 8 |
| Same heads after restart | 3 | 1 | 0 | 8 |
| Peer advances | 3 | 3 | 6 | 14 |
| Peer passes the time of chain 1's third block | 3 | 4 | 1 | 15 |

Every opening returned with readiness and completion false. The durable safe ordinal matched the journal tail. The ended log handler ran only at height 1. Restoring the code from parent `2676994f` while retaining this test rejected the omitted end before indexing on each backend. The storage tests also cover an open-ended factory with a finite child subscription, unbounded child subscriptions, and the distinction between the largest supported block and an omitted end. [Range checks](../../../store/managed_live_log_ranges_test.go)

## Reproduction

```bash
for mode in '' '-race'; do
  go test $mode -p 1 -count=1 -run '^(TestRuntimeOmnichainOpenEndedPrefix|TestRuntimeOmnichainFinalizedPrefix|TestRuntimeOmnichainFinalizedPrefixAdmission|TestRuntimeOmnichainFinalizedTailRecovery|TestRuntimeOmnichainLogOnlyPhysicalRange)$' ./historical
  go test $mode -p 1 -count=1 -run '^(TestOmnichainOpenEndedFilterBounds|TestLogOnlyRangeCoverage|TestLogFactoryScanEvidence|TestOmnichainFinalizedPrefixActivation)$' ./store
done
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
# From the pinned upstream packages/core directory
node_modules/.bin/vitest run --maxWorkers=1 src/runtime/historical.test.ts -t 'getHistoricalEvents\(\) omnichain'
```

The Go selections passed the same 37 leaf cases in ordinary and race modes. All 51 packages compiled, module-wide vet passed and 77 repository verification-tool tests passed. The original historical Omnichain test passed on Anvil and PostgreSQL. The name filter selected one of the fourteen tests in its file. The Go regressions use PostgreSQL 14.24 and PGlite 0.2.13. The complete module regression is tracked separately.
