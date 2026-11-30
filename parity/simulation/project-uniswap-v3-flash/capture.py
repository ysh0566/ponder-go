"""Capture the pinned simulation's Flash events and the pools that emitted them."""
import argparse
import gzip
import json
import os
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from archive_capture import LOG_FIELDS, encoded, message, request

FACTORY = "0x1f98431c8ad98523631ae4a59f267346ea31f984"
CREATED = "0x783cca1c0412dd0d695e784568c96da2e9c22ff989357a2e8b1d9b2b4e6b7118"
FLASH = "0xbdbdb71d7860376ba52b25a5028beea23581364a40522f6bcfb86bb1f2dca633"
FACTORY_START, START, END = 12369621, 20000000, 20372000


def rpc(url, method, params):
    reply = request(url, message(method, params, 1))
    if reply.get("id") != 1 or "result" not in reply or reply["result"] is None:
        raise ValueError(f"{method} failed: {reply.get('error')}")
    return reply["result"]


def logs(url, start, end, selector, size, address=None):
    previous = None
    for low in range(start, end + 1, size):
        high = min(low + size - 1, end)
        query = {"fromBlock": hex(low), "toBlock": hex(high), "topics": [selector]}
        if address:
            query["address"] = address
        page = rpc(url, "eth_getLogs", [query])
        for row in sorted(page, key=position):
            pos = position(row)
            if (not low <= pos[0] <= high or previous is not None and pos <= previous
                    or row["removed"] or row["topics"][0] != selector
                    or address and row["address"].lower() != address):
                raise ValueError(f"unexpected log at {pos}")
            previous = pos
            yield {field: row[field] for field in LOG_FIELDS}


def position(row):
    return int(row["blockNumber"], 16), int(row["logIndex"], 16)


def word_address(word):
    if len(word) != 64 or word[:24] != "0" * 24:
        raise ValueError("invalid ABI address word")
    return "0x" + word[24:].lower()


def capture(url, page_size):
    if int(rpc(url, "eth_chainId", []), 16) != 1:
        raise ValueError("Ethereum mainnet archive required")
    candidates = list(logs(url, START, END, FLASH, page_size))
    emitters = {row["address"].lower() for row in candidates}
    pools = {}
    total = 0
    for row in logs(url, FACTORY_START, END, CREATED, page_size, FACTORY):
        total += 1
        if len(row["topics"]) != 4 or len(row["data"]) != 130:
            raise ValueError("invalid PoolCreated log")
        pool = word_address(row["data"][-64:])
        if pool in emitters:
            if pool in pools:
                raise ValueError("duplicate factory pool")
            pools[pool] = row
    headers = {}
    for row in candidates:
        block_hash = row["blockHash"]
        if block_hash not in headers:
            block = rpc(url, "eth_getBlockByNumber", [row["blockNumber"], False])
            if block["hash"] != block_hash or block["number"] != row["blockNumber"]:
                raise ValueError("noncanonical Flash log")
            headers[block_hash] = block["timestamp"]
    # The handler uses immutable token getters. Check the stored results against
    # their factory topics at the historical height of the first matching event.
    tokens = {}
    for row in candidates:
        addr = row["address"].lower()
        if addr not in pools or position(row) <= position(pools[addr]):
            continue
        if addr not in tokens:
            tokens[addr] = []
            for i, selector in enumerate(("0x0dfe1681", "0xd21220a7")):
                raw = rpc(url, "eth_call", [{"to": addr, "data": selector}, row["blockNumber"]])
                if word_address(raw.removeprefix("0x")) != word_address(pools[addr]["topics"][i + 1][2:]):
                    raise ValueError("token getter differs from factory discovery")
                tokens[addr].append(raw)
    return {"chainId": 1, "factoryStart": FACTORY_START, "start": START, "end": END,
            "poolCreatedCount": total, "pools": pools, "tokens": tokens,
            "timestamps": headers, "candidates": candidates}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--page-size", type=int, default=500000)
    parser.add_argument("--output", type=Path, help="create a new archive at this path")
    args = parser.parse_args()
    if args.page_size <= 0:
        parser.error("--page-size must be positive")
    result = capture(os.environ["PONDER_RPC_URL_1"], args.page_size)
    body = encoded(result)
    if args.output:
        with args.output.open("xb") as target:
            target.write(gzip.compress(body, mtime=0))
    elif body != gzip.decompress((HERE / "archive.json.gz").read_bytes()):
        raise SystemExit("RPC data differs from the stored capture")
    print(f"{len(result['candidates'])} candidate logs, {len(result['tokens'])} matching pools, "
          f"{result['poolCreatedCount']} factory creations")
