# WebSocket notifications in native indexers

Go 1.25.11, Anvil 1.8.5, PostgreSQL 14.24 and PGlite 0.2.13 exercised the public Go runtime. The direct chain configuration and the compiled source configuration both carry the optional `WS` endpoint.

The test gateway relays actual Anvil header notifications. HTTP RPC for indexed data remains available independently. With a 60-second poll interval, the worker reached readiness while the subscription handshake returned HTTP 503. A block mined during this outage was acquired when the first subscription succeeded. The next block was indexed on notification. The test then cut the WebSocket, observed a rejected reconnection and mined a third block. The fourth block's notification after reconnect caused the worker to acquire both missing blocks. Each assertion had a 12-second deadline.

Changing only the subscription endpoint preserved the identity of processed ranges. With regular polling set to 40 milliseconds and the subscription unavailable, the worker still indexed block 5. The test also rejected an HTTP URL in the WebSocket field.

- `go test -count=1 -run '^(TestHeadNotifications|TestIsolatedIndexer|TestIsolatedBoundedCompletion|TestContinuousFinality|TestApplicationRPCRecovery|TestSourceConfigurationRuntime)$' ./runtime`, also with `-race`
- `go test -count=1 -run '^(TestSubscriptionReconnect|TestSubscriptionPermanentPolicyClose)$' ./rpc`, also with `-race`
- `go test -run '^$' ./...` and `go vet ./...`

The native supplements leave upstream case counts unchanged.

## Multichain scheduling audit

The audit uses Go product revision `4d9ff8ecb40d` and Ponder 0.18.2 at `17c6d5ba0648`. The two-chain test sets a 60-second polling interval, connects both chains to local Anvil WebSocket endpoints, and mines four new blocks on alternating chains. It reads the committed business rows after each block. The default multichain runner publishes the new block. Omnichain advances the shared watermark and publishes the earlier block on the peer. Each assertion has a 12-second deadline. [Go test](../../../runtime/head_notifications_test.go) · [Ordered scheduler](../../../runtime/ordered_indexer.go)

The dual-store probe used two source declarations with polling intervals of 230 and 710 milliseconds and separate subscription paths at a counting loopback HTTP server. The instrumented `RuntimeLiveOptions.Wait` recorded each requested delay and used a short cancellable timer to run the fixture. In `TestRuntimeContinuousFutureEnd`, the writer requested one second with default options. In the completed branch of `TestRuntimeIsolatedLiveReorg`, it requested the configured runner interval of 17 milliseconds. Both scenarios reached their original assertions on PostgreSQL and PGlite. The server observed zero WebSocket handshakes. These measurements refer to the requested scheduling delay. [Dual-store loop](../../../historical/live_runtime_continuous.go) · [Upstream per-chain subscription](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/rpc/index.ts#L716-L753)

Both notification tests passed in ordinary and race builds on PostgreSQL 14.24 and PGlite 0.2.13. As a negative control, removing the second chain’s WS setting caused the PostgreSQL test to time out waiting for the second B block in default ordering and for the second A block in Omnichain. All 51 Go packages compiled and vet passed.

```sh
go test -count=1 -run '^Test(OrderedHeadNotifications|HeadNotifications)$' ./runtime
go test -race -count=1 -run '^Test(OrderedHeadNotifications|HeadNotifications)$' ./runtime
go test -run '^$' ./...
go vet ./...
```
