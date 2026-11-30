# Polled-head samples before a canonical commit

The atomic indexer records head arrival and processing latency when it commits the observed canonical head. The regression test exercises an abandoned tip, a replacement at the same height, an earlier block, repeated polls, peer replay and a finite end. The metrics registry also publishes a zero-observation SQL duration histogram. Testing for a completely empty Prometheus response made the pre-commit check fail even when both head histograms were absent.

The test now checks the realtime metric family prefix before commit. It still verifies one observation in each latency histogram after the canonical commit and verifies the arrival timestamp recorded on the first poll. The handler-failure integration test uses the same prefix to check a rejected head. [Regression tests](../../../runtime/polled_heads_test.go)

From the repository root run the following commands. The handler-failure test needs Anvil, the pinned PGlite driver and a disposable PostgreSQL database in `PONDER_TEST_POSTGRES`.

```sh
go test -p 1 -count=15 -run '^TestAtomicPolledHeads$' ./runtime
go test -race -p 1 -count=15 -run '^TestAtomicPolledHeads$' ./runtime
go test -p 1 -count=1 -run '^TestAtomicHandlerFailureHasNoHeadSample$' ./runtime
go test -race -p 1 -count=1 -run '^TestAtomicHandlerFailureHasNoHeadSample$' ./runtime
```

Both ordinary and race builds passed 15 repetitions of the polled-head test and the rejected-handler checks on PostgreSQL and PGlite. A negative control acknowledged the replacement head before the first assertion. It failed with a realtime latency count of one. The metrics package passed ordinary and race tests. All 51 packages compiled and Go vet passed.
