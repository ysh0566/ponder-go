# New-head notifications for dual-store Go indexers

The continuous default multichain and Isolated runners subscribe to each participating chain's configured WebSocket endpoint and read canonical blocks through its configured RPC. Each worker polls at its own source interval (one second by default). A positive job-level polling interval overrides those intervals. Fetch retries retain their separate backoff. A custom cancellable clock can observe the effective delay and is joined before a notification starts the next read.

The two-chain fixture assigns a five-minute polling interval to the first chain and 150 milliseconds to the second. The second subscription completes its handshake and closes with a policy error. The second chain still commits heights 2, 3 and 4 as they arrive. The first chain receives a notification advertising height 255. Its HTTP source has actually advanced from 1 to 4. The runner acquires and commits exactly heights 2 through 4, completes the bounded job and reports readiness. On both backends the test reopens the business database and checks the eight chain and height pairs. PostgreSQL also records both requested delays with a custom clock. PGlite exercises the built-in timers. [Go test](../../../historical/live_heads_test.go) · [Configuration and override](../../../docs/USAGE.md#用-websocket-通知追块)

A separate probe exercised `createRpc.subscribe` in Ponder 0.18.2 at `17c6d5ba0648`. A 300,000-millisecond chain using local Anvil WebSocket notifications received the first newly mined block. Two HTTP subscriptions scheduled their distinct 230- and 710-millisecond intervals and both delivered canonical heads. [Pinned subscription implementation](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/rpc/index.ts#L716-L814)

## Verification

The notification and clock cases passed in ordinary and race builds. With notification wakeups disabled in a temporary negative control, both PostgreSQL ordering modes timed out waiting for chain one. The ordinary regressions covered Isolated RPC outages, factory block and log acquisition retries, and unbounded indexing with a custom retry clock. The unbounded retry also passed with the race detector on both databases. The single-store notification and RPC reconnection cases passed in both builds. Repository checks passed 503 Node and 43 Python cases.

```sh
go test -p 1 -count=1 -run '^TestRuntime(HeadSchedule|HeadNotifications|ContinuousInfiniteRetry|FactoryAcquisitionRetry|IsolatedLiveOutage)$' ./historical
go test -race -p 1 -count=1 -run '^TestRuntime(HeadSchedule|HeadNotifications|ContinuousInfiniteRetry)$' ./historical
go test -count=1 -run '^Test(HeadNotifications|OrderedHeadNotifications|SubscriptionReconnect|SubscriptionPermanentPolicyClose)$' ./runtime ./rpc
go test -race -count=1 -run '^Test(HeadNotifications|OrderedHeadNotifications|SubscriptionReconnect|SubscriptionPermanentPolicyClose)$' ./runtime ./rpc
go test -run '^$' ./...
go vet ./...
```
