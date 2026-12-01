# Assessment recovery after a failed Optimism replay

The Go writer indexes archived Ethereum, Optimism and Base blocks on PostgreSQL and disk-backed PGlite. Optimism block 136,213,301 is first replaced by an empty sibling. A request for the new head receives HTTP 503 before it succeeds. The writer stops on the sibling and reopens on the original branch. [Archived RPC and fork schedule](../native-assessment-live-fork/RESULT.md)

The pinned assessment seed with suffix `:optimism-replay` selects an interior callback from the six events in the original Optimism block. The pinned Ponder event decoder and handlers give the selected event ID and the SHA-256 of all callback identities up to that event. Here the first callback writes the WETH transfer at transaction 11, log index 8. The second callback checks the matching `transfer()` call trace. The test injects a SQL division by zero after that check. [Reference generator](../../simulation/assessment/oracle.test.mjs) · [Event ID and prefix digest](../../simulation/assessment/live-fork.json) · [Go test](../../../historical/simulation_assessment_live_fork_test.go)

| Observation | Expected Optimism state |
| --- | --- |
| Writer stopped on the empty sibling | Scan head at the sibling, business row at 136,213,300 |
| New connection after the failed replay | Scan head and business row at the common parent, 136,213,300. Readiness is false and one recovery has been recorded. |
| Next writer finishes the canonical block | Three transfers and three matching calls delivered in order at 136,213,301 |
| End of the configured range | Six transfers and five calls since the successful reopen. The scan head and last transfer are at 136,213,302. |

Ethereum and Base retain all fields of their business rows and their scan heads. They receive zero callbacks during the interrupted replay and the successful reopen. The replay checks the ordered identities of the attempted callbacks separately from the committed rows.

## Reproduce

Use the pinned PGlite driver, a disposable PostgreSQL database in `PONDER_TEST_POSTGRES` and a new fixture directory. The Go test reads the recorded RPC responses locally.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationAssessmentInterruptedForkReplay$' ./historical
go test -race -tags simulation -p 1 -count=1 -timeout=20m -run '^TestSimulationAssessmentInterruptedForkReplay$' ./historical
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/assessment/oracle.config.mjs --configLoader native
```

The Go test passed on PostgreSQL 14.24 and PGlite 0.2.13 in ordinary and race modes. All three pinned assessment reference cases passed, including the 753-block historical comparison. All 57 simulation-tagged packages built and passed vet with Go 1.25.11.

Two PostgreSQL negative controls exercised the failure boundary. Expecting all six callback identities after the interruption failed with only one log and one call observed. Moving the injection to the matching call in transaction 13 while keeping the original expected prefix failed with three logs and three calls observed. Both controls failed at the callback comparison during cold inspection.
