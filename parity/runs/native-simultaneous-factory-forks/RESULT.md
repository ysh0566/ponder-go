# Simultaneous factory forks on two Anvil chains

Each chain has a factory and two candidate children that emit the same Ping log at the same heights. Chain 101 uses a persisted RPC cache, and chain 202 reads directly from its node. Both original branches register the child ending in `2222` at height 2. After the writer reaches readiness at height 4, the test restores both Anvil nodes to their snapshots at height 1 and mines two replacement branches before returning control to the runtime. The nodes discard the old blocks.

| Height | Chain 101 with cache | Chain 202 without cache |
| --- | --- | --- |
| 2 | Both candidates emit before registration | The factory registers `3333` and its Ping is accepted |
| 3 | The factory registers `3333` and its Ping is accepted | The registered child emits again |
| 4 | Empty replacement | Empty replacement |
| 5 | The registered child emits again | The registered child emits again |

The expected callback identities come from candidate transaction receipts, including the actual block and transaction hashes. On both databases the shared row begins with four original entries. After the rewind it contains exactly five canonical entries in cross-chain checkpoint order. The process's observed callbacks must consist of the original four followed by the canonical five. Both final cursors agree with the nodes at block 5, the replay targets are empty and the ordered checkpoint is finalized. A cold open verifies the same row without another callback. The persisted factory cache contains just chain 101's replacement registration at height 3. [Go integration test](../../../historical/omnichain_factory_log_fork_test.go) · [Single-chain replacement and archive error controls](../native-omnichain-factory-log-fork/RESULT.md)

## Reproduction

Set `PONDER_M45_TEST_ROOT` to a writable directory and `PONDER_TEST_POSTGRES` to a disposable database. Install Anvil 1.8.5 and the pinned PGlite driver. From the Go repository root run the following commands.

```sh
go test -p 1 -count=1 -v -run '^TestOmnichainLiveFactoryLogFork$' ./historical
go test -race -p 1 -count=1 -v -run '^TestOmnichainLiveFactoryLogFork$' ./historical
```

Both backends passed the simultaneous fork in ordinary and race builds. The two single-chain PostgreSQL cases also passed in each build. A negative control selected the other emitter's real receipt on the uncached chain at height 2. The callback sequence comparison failed at that record. The pinned realtime and database suites passed all six selected tests on each backend, with 42 cases outside the selection. Repository-wide Go vet and all 74 historical inventory checks passed.

## Database exit during log replay

In the same two-fork scenario, chain 202 emits the first accepted replacement Ping at height 2. Chain 101 emits the second at height 3. The callback reads their full identities from the open business transaction before the test stops a database engine. Each identity contains the chain, height, child address, block hash and transaction hash from the Anvil receipts. The PostgreSQL case stops a dedicated server. The PGlite cases stop either the business or the sync process for the test directory. The callback then observes a failed SQL read or, for a sync-engine exit, a failed cached-client balance request. The interrupted run returns an error and reports that it is unavailable for queries. [Go integration test](../../../historical/omnichain_factory_log_engine_test.go)

| Observation | Business data and chain positions |
| --- | --- |
| Database available again, before opening a writer | A fresh connection reads one shared row containing only chain 202's height-2 Ping. Both physical cursors match the new canonical block at height 2, including its hash and parent hash. |
| First cold open, before running | Recovery rewinds both cursors to their genesis blocks, drops the tentative shared row and retains the replay targets. |
| First run to readiness | The shared row contains the five replacement Pings in order, at 202/2, 101/3, 202/3, 101/5 and 202/5. Both cursors match the canonical height-5 blocks, the ordered checkpoint is safe and the replay targets are empty. |
| Second cold open and run | The writer reaches readiness with the same shared row and chain positions and executes zero additional callbacks. The sync cache contains only chain 101's canonical child registration at height 3. |

The initial test expected the first cold run to deliver only the four Pings after the first committed replacement. PostgreSQL and disk-backed PGlite both delivered five. The test now checks the committed row through a fresh connection and checks its rollback when the writer opens at the common safe checkpoint. A separate control acknowledges the chain 101 height-3 Ping on restart while omitting its business write. The callback count and order still match, and the final shared-row comparison detects the missing entry.

Use Go 1.25, Anvil 1.8.5 and the PGlite 0.2.13 driver. The PostgreSQL case requires a disposable PostgreSQL installation in `PONDER_TEST_POSTGRES_BINDIR` or a local test image in `PONDER_TEST_POSTGRES_ENGINE_IMAGE`. Run from the repository root.

```sh
PONDER_M45_TEST_ROOT="$(mktemp -d)" go test -p 1 -count=1 -timeout=45m \
  -run '^TestOmnichainFactoryLogForkEngineExit$' ./historical
PONDER_M45_TEST_ROOT="$(mktemp -d)" go test -race -p 1 -count=1 -timeout=45m \
  -run '^TestOmnichainFactoryLogForkEngineExit$' ./historical
```

Each Go build exercised three engine exits and six subsequent cold opens. The six existing fork scenarios and two missing-header cases also passed in each build. At the pinned upstream revision, all ten selected factory, reorg, revert and crash-recovery cases passed on each backend. The other 49 tests in those files were outside the selection. Run the following from the upstream checkout's `packages/core` directory, once with `DATABASE_URL` set to a disposable PostgreSQL database and once with it unset for PGlite.

```sh
node_modules/.bin/vitest run --maxWorkers=1 --hookTimeout=45000 \
  src/sync-realtime/index.test.ts src/database/index.test.ts src/database/actions.test.ts \
  -t 'handleReorg\(|handleBlock\(\) block event with log factory$|crash recovery|revert\('
```

## Recovery across independent writer processes

The opt-in host trial uses the same fork, five receipt identities, cold row checks and replay assertions as the engine-exit test above. The writer emits a witness while it can read the first two replacement Pings together inside the second Ping's open transaction. The observer retains the trial ID, backend and writer's Linux boot ID. The writer saved the same identity on the test volume before opening the databases. The verifier starts fresh Anvil nodes with the fixed genesis time and compares their canonical hashes with the stored cursors before opening the Go writer. [Holder and verifier](../../../historical/factory_log_power_test.go) · [Operator instructions](../../../docs/USAGE.md#在主机重启前后核对双链恢复)

The local rehearsal interrupted the dedicated PostgreSQL server with immediate shutdown and killed the holder's process group. For disk-backed PGlite it killed the process group containing the writer and both engines. A new process first read just the committed chain 202 Ping at height 2. It checked both height-2 cursors, rewound to the two genesis blocks, replayed all five Pings and reopened again with zero callbacks. PostgreSQL used `fsync=on` and `synchronous_commit=on` in the interrupted transaction. Each case also rejected a same-boot physical verification request and a witness containing a different writer boot ID. A physical power cut on the storage host remains outstanding. [Per-run results](host-rehearsal.json)
