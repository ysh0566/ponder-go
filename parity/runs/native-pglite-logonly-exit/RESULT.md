# Omnichain application exits on two log-only chains

The test runs the Go writer in a child process with separate business and sync stores. The child exits with status 83 during a log handler after it writes, or immediately after activation commits. The parent checks the PID, exit status, callback identities and reference fixture digest, then reads the business row before a writer can modify it. Each case opens the same deployment twice with fresh ownership IDs. The second open verifies the final row and both chains’ durable checkpoints again. [Go scenario](../../../historical/live_runtime_omnichain_logonly_crash_test.go) · [Pinned 0.18.2 snapshots](../../../historical/testdata/runtime_omnichain_logonly_source_golden.json)

The business row holds an ordered list of callback keys. Each callback matches a static ABI log and appends its key to the row in the indexing transaction. The two cases below both interrupt callback `1:3:A:1` on chain 1, block 3, log index 1. The database keeps the writes from committed groups.

| Input | Callbacks entered before exit | Committed keys at cold open | Callbacks on first / second restart | Final keys |
| --- | ---: | ---: | --- | ---: |
| Both chains have matching logs (`default_late_failure`) | 27 | 24 | 8 / 0 | 32 |
| Only chain 1 has matching logs (`empty_chain_failure`) | 11 | 8 | 8 / 0 | 16 |

When the empty chain has no callback, its latest, safe and finalized source checkpoints stay at the opening position of block 1 while the active chain reaches the end of block 3. When both chains emit, both finish at block 3. Exiting after activation preserves all 32 or 16 callback keys respectively and both subsequent opens execute zero callbacks. The test compares full checkpoint encodings and the ordered keys inside the business row. [Recovery command](../../../docs/USAGE.md#复现双库-omnichain-日志回调中断)

The two callback prefixes and their committed row contents match observations 06 and 09 in the pinned source record. The archived receipt hashes and the full fixture SHA-256 were checked against the existing oracle. Two supplementary source runs exercised a single active chain and a late callback error in a later merged group. Both selected controls passed on PostgreSQL and on PGlite. [Archived source observations](https://github.com/ysh0566/ponder-go/blob/fe9f4729693c8040340656c6ce49dd2a788ad999/parity/runs/m45-omnichain-logonly-v16-20261103/source-oracle.json) · [Upstream controls](../../../tools/source-runtime-omnichain-sparse.test.ts)

A PGlite negative control deliberately acknowledged the last callback (`1:3:B:3`) without updating the shared row. The activated child reported all 32 callback identities and exited with the expected status. The cold read detected that the last key was missing before reopening the writer.

The native tests used Go 1.25.11 with PostgreSQL 14.24 and disk-backed PGlite 0.2.13. Both the ordinary and race-enabled builds passed all seven real child exits on each engine. All 28 exits had the expected status, recorded callback prefix and durable rows. Each run also checked both cold reopens. No selected native case was skipped.

## Reproduction

Run from the Go repository root with the pinned PGlite driver installed. The combined selection also requires a disposable PostgreSQL database in `PONDER_TEST_POSTGRES`. Use a fresh evidence directory for each build. The test retains process records and the disk-backed PGlite directories there.

```sh
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -count=1 -timeout=1h -run '^TestRuntimeOmnichainLogOnlyApplicationExit$' ./historical
export PONDER_M45_TEST_ROOT="$(mktemp -d)"
go test -race -count=1 -timeout=1h -run '^TestRuntimeOmnichainLogOnlyApplicationExit$' ./historical
```
