# Assessment live fork and recovery on three chains

The native Go assessment indexer ran from a cold start against three loopback HTTP RPC endpoints. Ethereum block 22,547,400 and Base block 30,618,000 each supplied the entire configured range for that chain. Optimism started at 136,213,300 and used a one-second finality window. The first three-chain block set comes from the existing assessment HTTP recording. The extension contains the three predecessor headers and two more canonical Optimism blocks with all 39 transactions, callTracer results and the six matching WETH Transfer logs. The uncompressed extension has SHA-256 `920174a1e0e839909c32c5d2964a06be5d8f3b5e04e90af76928a7c7330c07f3`. [First recording](../../simulation/assessment/rpc-first-block.json.gz) · [Extension](../../simulation/assessment/rpc-live-fork.json.gz) · [Optional capture script](../../simulation/assessment/capture_live_fork.py)

The HTTP replay substitutes an empty sibling at Optimism height 136,213,301. The first request for the replacement tip receives HTTP 503. The pinned Ponder 0.18.2 application supplied the expected state rows and callback identities by processing the corresponding canonical events against fresh PostgreSQL databases. The upstream block checkpoint encoder supplied the expected end-of-block positions. Both engines ran the Go dual-store writer with RPC caching disabled on all three chains. [Go test](../../../historical/simulation_assessment_live_fork_test.go) · [Original-handler comparison](../../simulation/assessment/oracle.test.mjs) · [Expected snapshots](../../simulation/assessment/live-fork.json)

| Observation | Optimism scan head | Last Optimism transfer in the business table | Optimism callbacks |
| --- | --- | --- | --- |
| Original branch | 136,213,301 | Block 136,213,301, log 18 | 6 logs and 6 calls since startup |
| Empty branch after retry | 136,213,301, replacement hash | Block 136,213,300 | No additional callbacks |
| New database connection before recovery | Same replacement hash | Block 136,213,300 | Writer closed |
| Original branch restored | 136,213,301, original hash | Block 136,213,301, log 18 | 3 logs and 3 calls after reopen |
| Range complete | 136,213,302 | Block 136,213,302, log 48 | 6 logs and 5 calls after reopen |

Ethereum processed 29 logs and 27 calls, and Base processed 114 logs and 90 calls. Neither chain delivered callbacks in the second run. The test compares every field of the three business rows, each chain's callback count and ordered identity digest, and the three stored headers including checkpoint, hash and parent hash. A separate connection inspects the committed business rows and durable control record before a new Go writer opens the same deployment. This schedule exercises a controlled fork and orderly writer restart on PostgreSQL and disk-backed PGlite. [Complete 753-block historical comparison](../native-assessment-rpc-range/RESULT.md)

## Reproduction

Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL database, install the PGlite driver and set `PONDER_UPSTREAM` to the pinned checkout with its dependencies. The reference runner needs permission to create and drop its own temporary databases.

```sh
export PONDER_M44_TEST_ROOT="$(mktemp -d)"
go test -tags simulation -p 1 -count=1 -v -timeout=12m -run '^TestSimulationAssessment(RPC|LiveFork)$' ./historical
go test -tags simulation -p 1 -race -count=1 -v -timeout=12m -run '^TestSimulationAssessment(RPC|LiveFork)$' ./historical
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/assessment/oracle.config.mjs
go test -tags simulation -p 1 -run '^$' ./...
go vet -tags simulation -p 1 ./...
```

On Go 1.25.11, the live-fork and archived first-block cases passed on PostgreSQL 14.24 and PGlite 0.2.13 in ordinary and race modes. All three upstream reference cases passed, including the original 753-block comparison. All 55 packages in the simulation build compiled, and tagged vet passed. A temporary Go overlay changed only the reported call-trace path on the last Optimism block. The test failed the final callback digest comparison while still observing six logs and five calls. The module-wide production regression is tracked separately.
