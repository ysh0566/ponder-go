# Historical ERC-20 pagination across the eight published seeds

Each seed starts a fresh RPC client at Ethereum heights 13,145,000 through 13,147,000. The first query requests both Adventure Gold event signatures. The next two query Approval and Transfer separately through the same client, carrying its learned range across requests. Each run returns 4,970, 1,213 and 3,757 ordered logs. The reference and Go runs each check all 24 query results against the archive.

The pinned Ponder 0.18.2 simulator applies its seeded failures and limits using a disposable PostgreSQL cache and a per-block archive transport. Its production requester and paginator choose the intervals. The Go test then feeds the same successes and error messages to its production source client. It checks the filter and bounds at every request, contiguous accepted pages, and every field of every returned log. [Published seeds](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/README.md#notable-seeds) · [Reference comparison](../../simulation/reference-erc20/log-pages.test.mjs) · [Go replay](../../../runtime/simulation_erc20_log_pages_test.go)

| Seed prefix | Combined pages | Approval pages | Transfer pages | Rejected requests across the three filters |
| --- | ---: | ---: | ---: | --- |
| `b821add5` | 4 | 4 | 3 | None |
| `75ae0bbb` | 4 | 4 | 3 | None |
| `4909f758` | 4 | 4 | 3 | None |
| `20ad4bce` | 9 | 9 | 8 | backend response too large × 3 |
| `f9ecd611` | 21 | 21 | 21 | Max range: 100 × 1, Simulated error × 3 |
| `d482923c` | 9 | 9 | 8 | backend response too large × 3 |
| `fb0b04ef` | 4 | 4 | 3 | None |
| `f6ed9fe6` | 4 | 4 | 3 | None |

Each implementation made 180 requests including 170 accepted pages. Repeating the three filters across eight seeds checks 79,520 returned records drawn from the same 4,970 distinct logs. Brand-specific RPC limits require separate endpoint checks. [Full seeds, parameters and request sequences](../../simulation/reference-erc20/log-pages.json) · [Provider-policy results](../provider-policy-assertions/RESULT.md)

All eight Go subtests passed in ordinary and race modes. A negative control changed one transaction hash while preserving the combined result's 4,970 rows. The ordered comparison failed on that result. All five reference ERC-20 tests passed in a read-only run and the fixture digest stayed unchanged.

## Reproduction

Run the native comparison in the repository root with Go 1.25 or newer.

```sh
go test -tags simulation -count=1 -run '^TestSimulationERC20LogPages$' ./runtime
go test -race -tags simulation -count=1 -run '^TestSimulationERC20LogPages$' ./runtime
```

To repeat the reference comparison, set `PONDER_UPSTREAM` to the pinned checkout with its core and simulator dependencies installed. Set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL server on which the tests can create databases.

```sh
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/reference-erc20/oracle.config.mjs --configLoader native
```
