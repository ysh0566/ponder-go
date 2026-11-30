# Swell mainnet log-count and range checks

The local Swell archive serves mainnet blocks 6,002,000 through 6,003,000 inclusive. The original unfiltered query returns 58 logs from 15 transactions across 13 blocks. OP Labs proxyd v4.37.0 accepts this range and rejects the original longer query through block 6,003,001. The unchanged upstream `swell.test.ts` passed both assertions, including its original retry-plan checks. The Go success and range cases both passed through the same gateway in ordinary and race builds. [Pinned source file](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/utils/src/_test/swell.test.ts) · [Results](results.json)

The index was collected from the public Swell dRPC endpoint in 11 pages of at most 100 blocks. A second pass read all 1,001 block headers, checked every number and parent link, then fetched all 29 transaction receipts in the 13 blocks with nonzero log blooms. Their logs matched all archived block and transaction hashes, positions, addresses, topics and data in order. Both reads used the same public provider. The digest over all header hashes and both endpoint hashes are recorded with the results. The index also verifies each page digest on opening. [Swell RPC providers](https://build.swellnetwork.io/docs/developer-resources/rpc-providers) · [Archive](../../../testdata/rpc/swell-index.tar.gz)

## Reproduction

On a machine with the pinned dependencies and OP Labs proxyd, start the archive and gateway as described in the historical RPC guide. Put the Swell gateway URL in a JSON file, for example `{"swell":"http://127.0.0.1:18546"}`. From the repository root run the following commands. [Gateway setup and upstream URL adapter](../../../docs/HISTORICAL_LOG_RPC.md#run-original-range-assertions-against-node-software)

```sh
export PONDER_TEST_PROVIDER_POLICY_URLS="$PWD/swell-endpoints.json"
export PONDER_TEST_RANGE_ERROR_URLS="$PONDER_TEST_PROVIDER_POLICY_URLS"
for mode in '' '-race'; do
  go test $mode -count=1 -v -run '^TestUpstreamLiveProviderPolicies$/^51499e4858745db713da$' ./rpc
  go test $mode -count=1 -v -run '^TestUpstreamProviderRangeErrors$/^swell$' ./rpc
done
```

To refresh the index into a new directory, use the supported Node fetch client and the public provider’s page size.

```sh
python3 tools/historical_log_rpc.py collect --node-fetch --rpc-url https://swell.drpc.org \
  --chain 1923 --first 6002000 --last 6003000 --page-width 100 /tmp/new-swell-index
```

The ordinary and race RPC package suites passed, as did package vet, the historical-log Python tests and the JavaScript URL adapter tests. Of the 883 Go ports, 867 currently have a passing execution. The 16 outstanding cases concern service-specific range or response-size policies and retain their recorded outcomes. The previous run used a development chain without these historical logs. [Prior run](../provider-policy-assertions/RESULT.md) · [Case ledger](../../test-ledger.json)
