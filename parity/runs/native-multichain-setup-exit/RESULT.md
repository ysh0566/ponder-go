# Writer exits during default multichain setup

The Go writer starts two chains with separate business and sync stores. Each setup handler inserts an account with balance 99. The two block handlers then increment their own accounts at heights 1 and 2. A child writer exits with status 83 on one of the two setup boundaries below. The parent checks the child PID and callback order, then reads the business rows, undo journal and both chains’ persisted checkpoints before restarting the writer. [Go recovery test](../../../historical/live_runtime_setup_crash_test.go) · [Pinned multichain setup transaction](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/runtime/multichain.ts#L248-L292)

| Writer exit | Cold state before indexing resumes | First restart |
| --- | --- | --- |
| Inside chain 2’s setup callback, after a SQL query sees both accounts in the open transaction | Zero business rows, chain checkpoints and undo records | The runner starts fresh (`Recovered == false`), reruns both setup handlers and commits four block callbacks. |
| After setup commits, before the first block callback | Two accounts with balance 99, both chains’ initial latest, safe and finalized checkpoints, zero undo records | The runner recovers the committed batch (`Recovered == true`) and executes just the four block callbacks. |

Both scenarios finish with two setup accounts at 99 and two block accounts at 2. Latest, safe and finalized checkpoints agree at height 2 on both chains. A second cold open reaches readiness with zero additional setup or block callbacks. PostgreSQL stays online while its Go writer exits. The disk-backed PGlite cases reopen the same business and sync directories. The test exercises application exits on a running host. [Usage](../../../docs/USAGE.md#独立业务库与同步库的中断恢复)

With Go 1.25.11, PostgreSQL 14.24 and PGlite 0.2.13, the ordinary and race builds each exercised four writer exits and eight cold reopens. The first ordinary run caught an incorrect expectation in the test. On both engines the pre-commit case returned `Ready == true` and `Recovered == false` after it ran both setups and processed four blocks. The table reflects the committed-batch condition used by recovery. As a control, changing both setup balances to 98 preserved the callback order and the recorded commit. The first cold SQL query detected both wrong values. The six original `processSetupEvents` and `executeSetup` cases also passed separately on each engine. [Pinned setup cases](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/indexing/index.test.ts)

## Reproduce

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL database and install the pinned local PGlite driver. From the Go repository root, run each mode with a new absolute directory for its child records and PGlite databases.

```sh
PONDER_M45_TEST_ROOT="$(mktemp -d)" go test -v -p 1 -count=1 -timeout=45m \
  -run '^TestRuntimeSetupCrash$' ./historical
PONDER_M45_TEST_ROOT="$(mktemp -d)" go test -race -v -p 1 -count=1 -timeout=45m \
  -run '^TestRuntimeSetupCrash$' ./historical
```

For the original setup cases, run the following in the pinned upstream checkout’s `packages/core` directory with its locked dependencies and Anvil 1.8.5 on the path. Run once with `DATABASE_URL` set to a disposable PostgreSQL database and once with that variable unset for PGlite. The name filter selects six tests and excludes the other 17 tests in this file.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 \
  src/indexing/index.test.ts -t '(processSetupEvents|executeSetup)\('
```
