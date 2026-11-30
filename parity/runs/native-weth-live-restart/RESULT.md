# Three-chain WETH live restart

The Go indexer processes 11,756 Ethereum, Optimism and Base deposits in Omnichain order. The archive contains the 251 contiguous headers and matching logs for each chain used by the pinned Ponder 0.18.2 simulation. The original application handler ran against a temporary PostgreSQL table to produce both the final account balances and an independent snapshot immediately before the interrupted event.

| Stage | Expected result |
| --- | --- |
| Peers advance with Optimism behind | Ethereum and Base advance 36 seconds after readiness. Optimism holds their common indexing boundary at timestamp 1748025467. Exactly 1,913 deposits can be committed. The first request for Base's live head fails and retries. |
| Seeded numeric RPC errors | The upstream seed selects 16 initial full-header read failures over the three captured ranges. Seven are on Ethereum, three on Optimism and six on Base. The test consumes the complete schedule across both indexing runs. |
| Handler failure | The second deposit in Optimism block 136,213,357 updates the recipient's balance, then its callback runs a statement that fails with SQLSTATE `22012`. The preceding deposit in the block was already committed. |
| Cold reopen | A new connection or PGlite process opens the same deployment. Ethereum has processed block 22,547,403, Optimism has committed its first deposit in the interrupted block, and Base is still at block 30,618,071. All 79 account balances after 2,289 deposits match the upstream snapshot. The shared recipient has 1,513,764,240,017,259,853 wei. |
| Resume and finish | A newly constructed Go indexer retries the interrupted Optimism deposit first, then dispatches Base block 30,618,072 at the same timestamp. The RPC exposes the ends of the ranges after readiness. The count on each chain, the SHA-256 of the complete ordered sequence of chain IDs, block hashes and log indices, and all 332 final account balances match the reference. |

The scenario moves the head of each recorded canonical chain. It uses the upstream seed's zero-block reorg window and disabled RPC cache. The lagging head, failed Base head request, SQL error and cold reopen are additional deterministic faults. Other restart schedules and simulated forks remain open.

## Verification

Go 1.25.11 passed the new live scenario and the historical control on PostgreSQL 14.24 and PGlite 0.2.13, in both ordinary and race builds. Each final live replay consumed all 16 seeded header failures. The pinned upstream handler reproduced the 79-row recovery snapshot, the ordered log digest and the 332 final balances in a fresh reference run. Two deliberate regressions tested different assertions on PostgreSQL. Ignoring the lagging peer allowed 2,521 callbacks before Optimism caught up, exceeding the expected 1,913. Crediting one earlier Optimism deposit twice preserved both the 79-row count and the watched recipient’s balance. The checksum of all intermediate balances detected the extra credit.

All 51 Go packages compiled, vet passed with the simulation tag, and repository checks passed 503 Node and 43 Python cases. The ERC-20 historical control passed its four table comparisons on PostgreSQL after sharing the simulated header failure code. The module-wide ordinary and race regressions are tracked separately.

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL instance. Use the pinned PGlite driver and, for the original application comparison, point `PONDER_UPSTREAM` to the Ponder 0.18.2 checkout with its simulation dependencies installed.

```sh
go test -tags simulation -p 1 -count=1 -timeout=1h -v -run '^TestSimulationFeatureMultichain(LiveRestart)?$' ./runtime
go test -race -tags simulation -p 1 -count=1 -timeout=1h -v -run '^TestSimulationFeatureMultichain(LiveRestart)?$' ./runtime
node parity/simulation/feature-multichain/oracle.cjs
```

[Go live simulation](../../../runtime/simulation_weth_live_test.go) · [Original handler comparison](../../simulation/feature-multichain/oracle.cjs) · [Recovery snapshot and ordered log digest](../../simulation/feature-multichain/live-restart.json) · [Archive provenance](../native-seeded-multichain/RESULT.md)
