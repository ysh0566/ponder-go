# Cross-chain replay of overlapping ABI callbacks

Two chains register the same contract at the same address. On each chain a single transaction creates four callback deliveries. One log matches both indexed layouts of `Marked(uint256,uint256)`. The root CALL matches both `burn(uint256)` and `collate_propagate_storage(bytes16)`, which share selector `0x42966c68`. Each handler records its decoded arguments, receipt block hash and event checkpoint. Each chain B handler also reads its corresponding chain A row. [Go test](../../../runtime/callback_provider_reorg_test.go) · [Single-chain ABI reference](../native-callback-overlap/RESULT.md)

The primary provider for chain A serves a log with indexed word 7 and data word 11. During an outage both configured providers reject requests and all eight business rows retain their original values. The standby subsequently serves a sibling block with data word 13 and different calldata. Chain B keeps its original block and data word 23.

| Interrupted chain A delivery on the replacement fork | Committed chain A rows before resuming | Durable checkpoint | Committed chain B rows before resuming |
| --- | --- | --- | ---: |
| Second log layout | First log layout | Log index 0 | 0 |
| Second CALL signature | Both log layouts and the first CALL signature | Trace index 0 | 0 |

Each interruption happens after the selected handler issues its business write. The handler returns an error and the worker exits. The test reads the reopened database before resuming. Recovery retries the interrupted delivery, completes the remaining chain A handlers, then replays all four chain B handlers. The test checks all eight row keys, block hashes, decoded payloads, event IDs and the callback invocation order, including across a second cold restart. Both log callbacks share a checkpoint, as do both CALL callbacks.

The second log row on B changes from `23/7@11/7` to `23/7@13/7` while B's hash and checkpoint stay the same. A negative control kept the stale peer value after recovery with all eight rows present. The comparison detected the incorrect payload.

## Reproduction

Use Go 1.25.11, a disposable PostgreSQL instance, the pinned PGlite driver and Anvil on PATH. This run used PostgreSQL 14.24, PGlite 0.2.13 and Anvil 1.8.5. The eight combinations of ordering, database and interrupted delivery passed in ordinary and race modes.

```sh
go test -count=1 -p 1 -timeout=10m -run '^TestCrossChainOverlappingCallbacks$' ./runtime
go test -race -count=1 -p 1 -timeout=10m -run '^TestCrossChainOverlappingCallbacks$' ./runtime
```

The original runtime events file passed all 11 cases at the pinned upstream revision. The native cross-chain scenario adds recovery coverage outside that file's case count. Run the reference command in the pinned checkout's `packages/core` directory.

```sh
./node_modules/.bin/vitest run --maxWorkers=1 src/runtime/events.test.ts
```
