# Repeated ERC-20 block reads under the eight published seeds

Two fresh Go deployments index the same Adventure Gold history on Ethereum, from block 13,145,877 through 13,145,975 inclusive. They share a provider that remembers how many times each numeric full-block request has succeeded. Each deployment opens empty business tables and applies the seed's ordering and RPC cache setting. The chain tip is fixed at the end of the range and its reorg window is zero for this historical comparison. [Go test](../../../runtime/simulation_erc20_block_reads_test.go) · [Reference application](https://github.com/ponder-sh/ponder/tree/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/simulation-test/apps/reference-erc20)

The pinned simulator received each of the 99 requests twice per seed, retrying failures through the next successful reply. This produced 1,584 successful reads, 14 errors before the first success and 14 before the second success. The table gives the number of errors, including repeated errors at one height.

| Seed prefix | Ordering | RPC caching | First read | Second read |
| --- | --- | --- | ---: | ---: |
| `b821add5` | Omnichain | on | 3 | 2 |
| `75ae0bbb` | Omnichain | off | 1 | 2 |
| `4909f758` | Omnichain | on | 0 | 0 |
| `20ad4bce` | Multichain | off | 0 | 0 |
| `f9ecd611` | Multichain | off | 10 | 10 |
| `d482923c` | Multichain | on | 0 | 0 |
| `fb0b04ef` | Omnichain | off | 0 | 0 |
| `f6ed9fe6` | Multichain | on | 0 | 0 |

The Go transport replays the errors recorded for the first two successful reads of each height. Later reads receive the canonical response. For seed `f9ecd611`, the first read of block 13,145,889 succeeded immediately. The next read failed three times before succeeding. The test checks that both reads succeeded at all 99 heights and that every scheduled failure occurred. [Reference test](../../simulation/reference-erc20/block-reads.test.mjs) · [Schedules by height](../../simulation/reference-erc20/block-reads.json)

Each completed deployment reached block 13,145,975. The original handlers' four table digests matched on PostgreSQL and PGlite after each deployment, covering 46 accounts, 16 allowances, 108 transfers and 22 approvals. The ordinary and race builds each checked 32 deployments. In a separate control the provider suppressed just the second-read failures for seed `f9ecd611`. Both deployments still matched all four tables, and the test failed on the missing errors. [Expected row digests](../../simulation/reference-erc20/repeated-rpc.json)

The first ordinary PGlite invocation reached its 12-minute deadline during the eighth seed. The first seven seed groups had passed, including both deployments and their fault assertions. The eighth seed was rerun with two fresh deployments and passed. The reproduction commands below allow an hour for each build.

After the 16 PostgreSQL deployments, the disposable database contained zero schemas with the simulation prefix, matching the count before the run. The helper removes each deployment's business, sync and RPC cache schemas. [Database setup and cleanup](../../../runtime/simulation_archive_test.go)

## Reproduction

From the repository root, set `PONDER_TEST_POSTGRES` to a disposable PostgreSQL service and install the pinned PGlite driver. The capture uses the public Tenderly Ethereum node by default. Set `PONDER_RPC_URL_1` to use another archive node.

```sh
export PONDER_ERC20_BLOCK_READ_ARCHIVE="$(mktemp -d)"
python3 parity/simulation/reference-erc20/capture_live.py "$PONDER_ERC20_BLOCK_READ_ARCHIVE" --window block-reads
go test -tags 'simulation erc20blockarchive' -p 1 -count=1 -timeout=1h -run '^TestSimulationERC20SeededBlockRereads$' ./runtime
go test -race -tags 'simulation erc20blockarchive' -p 1 -count=1 -timeout=1h -run '^TestSimulationERC20SeededBlockRereads$' ./runtime
```

The 99 indexed heights and their immediate predecessor contain 20,611 transactions. The ordered digest of the 100 full-block captures was `e53063fa1e23e8e104357c19450113a4d0982d23c8a802680dad84c087783f43`. The collector compares the block number, hash, parent, timestamp and bloom with the archived header. It also checks each transaction’s block identity, position and hash uniqueness. Optional RPC fields can vary between providers. At height 13,145,889, a separate BlockPi lookup by block hash returned the same 360 transaction hashes in the same order. Their lowercase hex strings, one per line with a terminating LF, have SHA-256 `db1beb6b778d2afd8dddf102316c829d65b4c2d50e34f4f8c27368a105ff2e0e`. [Block on Etherscan](https://etherscan.io/block/13145889) · [Collector](../../simulation/reference-erc20/capture_live.py)

With Node 24 and the pinned upstream checkout and its dependencies available, run the six ERC-20 reference tests using a local PostgreSQL account that can create temporary databases.

```sh
"$PONDER_UPSTREAM/packages/core/node_modules/.bin/vitest" run --config parity/simulation/reference-erc20/oracle.config.mjs --configLoader native
```
