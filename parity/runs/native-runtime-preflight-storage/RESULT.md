# Runtime validation before the first PostgreSQL connection

At `fcbb256b`, four Isolated cases and eight other runtime preflight cases stopped at PostgreSQL connection-string parsing. Both test fixtures passed invalid strings. This prevented the tests from reaching the invalid schema, callbacks, cache policy or block ranges they were designed to exercise.

The fixtures now supply a valid URL for a test-owned TCP listener. Each case checks its original runtime error, and the listener fails the test if any connection arrives. All twelve cases passed without a connection. A separate build overlay deliberately called `store.OpenPostgres` on the listener and produced the expected test failure. [Go runtime preflight](../../../historical/live_runtime_preflight_test.go) · [Isolated preflight](../../../historical/isolated_finalized_test.go)

Using a disposable PostgreSQL instance for the successful pool-budget control, the following selection passed 25 leaf cases in ordinary mode and 25 with the race detector. The pool-budget control opens a valid two-chain project and checks indexing and readiness. All Go packages compiled and passed vet.

```sh
go test -p 1 -count=1 -v -run '^(TestRuntimeIsolatedPreflight|TestRuntimePreflightRejectsUnsupported|TestRuntimeSetupPreflight|TestRuntimeRejectsHistoricalOptions|TestRuntimeLiveHeaderCapacityPreflight|TestRuntimeInvalidSyncBudget|TestRuntimePostgresPoolBudget)$' ./historical
# Repeat the command with -race.
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```
