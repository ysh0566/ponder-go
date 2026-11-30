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
