"""Capture the small contiguous RPC windows used by the four-chain Compact fork."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import gzip
import json
import os
from pathlib import Path

from capture import HERE, LOG_FIELDS, encoded, rpc

# Ethereum's first allocator registration and first ETH deposit, then one empty
# successor. Each peer includes its first allocator registration.
RANGES = {
    "mainnet": (21_131_308, 21_131_316, "https://mainnet.gateway.tenderly.co"),
    "optimism": (128_228_029, 128_228_029, "https://optimism.gateway.tenderly.co"),
    "unichain": (8_736_917, 8_736_917, "https://mainnet.unichain.org"),
    "base": (22_734_115, 22_734_115, "https://base.gateway.tenderly.co"),
}


def capture(name, archive, config, cache):
    first, last, default = RANGES[name]
    chain_id = config["chains"][name]["id"]
    endpoint = os.getenv(f"PONDER_RPC_URL_{chain_id}") or default
    address = config["contracts"]["TheCompact"]["address"]
    if int(rpc(endpoint, "eth_chainId", []), 16) != chain_id:
        raise ValueError(f"wrong chain for {name}")
    logs = rpc(endpoint, "eth_getLogs", [{"address": address, "fromBlock": hex(first), "toBlock": hex(last)}])
    logs = [{k: log[k] for k in LOG_FIELDS} for log in logs]
    expected = [log for log in archive[name]["logs"] if first <= int(log["blockNumber"], 16) <= last]
    if logs != expected:
        raise ValueError(f"{name} live logs differ from the complete historical archive")
    headers = {int(b["number"], 16): b for b in archive[name]["blocks"]}
    blocks = []
    for n in range(first - 1, last + 1):
        path = cache / f"{name}-{n}.json.gz"
        if path.exists():
            block = json.loads(gzip.decompress(path.read_bytes()))
        else:
            block = rpc(endpoint, "eth_getBlockByNumber", [hex(n), n >= first])
            path.write_bytes(gzip.compress(encoded(block), mtime=0))
        if int(block["number"], 16) != n or (blocks and block["parentHash"] != blocks[-1]["hash"]):
            raise ValueError(f"disconnected block {name}/{n}")
        if n in headers and any(block[k] != v for k, v in headers[n].items()):
            raise ValueError(f"wrong canonical head {name}/{n}")
        if n >= first:
            for i, tx in enumerate(block["transactions"]):
                if tx["blockHash"] != block["hash"] or int(tx["transactionIndex"], 16) != i:
                    raise ValueError(f"wrong transaction position {name}/{n}/{i}")
            for log in logs:
                if int(log["blockNumber"], 16) == n:
                    tx = block["transactions"][int(log["transactionIndex"], 16)]
                    if log["blockHash"] != block["hash"] or tx["hash"] != log["transactionHash"]:
                        raise ValueError(f"wrong log transaction on {name}/{n}")
        blocks.append(block)
    return name, blocks


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("cache", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    args.cache.mkdir(exist_ok=True, parents=True)
    cfg = json.loads((HERE / "config.json").read_text())
    archive = json.loads(gzip.decompress((HERE / "archive.json.gz").read_bytes()))
    with ThreadPoolExecutor(max_workers=4) as pool:
        result = dict(pool.map(lambda name: capture(name, archive, cfg, args.cache), RANGES))
    args.output.write_bytes(gzip.compress(encoded(result), mtime=0))
