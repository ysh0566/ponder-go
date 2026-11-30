"""Collect The Compact's contract logs and canonical timestamps over its four fixed ranges."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import gzip
import json
import os
from pathlib import Path
from urllib.error import URLError
import sys
import time

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from archive_capture import LOG_FIELDS, encoded, message, request


def rpc(url, method, params):
    for attempt in range(3):
        try:
            reply = request(url, message(method, params, 1))
            break
        except (ConnectionResetError, TimeoutError, URLError):
            if attempt == 2:
                raise
            time.sleep(2 ** attempt)
    if reply.get("id") != 1 or reply.get("result") is None:
        raise ValueError(f"{method}: {reply.get('error')}")
    return reply["result"]


def capture(url, chain_id, spec, address, page_size):
    if int(rpc(url, "eth_chainId", []), 16) != chain_id:
        raise ValueError(f"expected chain {chain_id}")
    positions = set()
    logs = []

    def page(lo):
        hi = min(lo + page_size - 1, spec["endBlock"])
        return lo, hi, rpc(url, "eth_getLogs", [{"address": address, "fromBlock": hex(lo), "toBlock": hex(hi)}])

    with ThreadPoolExecutor(3) as pool:
        pages = list(pool.map(page, range(spec["startBlock"], spec["endBlock"] + 1, page_size)))
    for lo, hi, rows in pages:
        for log in rows:
            n, i = int(log["blockNumber"], 16), int(log["logIndex"], 16)
            if (not lo <= n <= hi or (n, i) in positions or log["removed"]
                    or log["address"].lower() != address.lower() or not log["topics"]):
                raise ValueError(f"unexpected log at {chain_id}/{n}/{i}")
            logs.append({key: log[key] for key in LOG_FIELDS})
            positions.add((n, i))
    logs.sort(key=lambda log: (int(log["blockNumber"], 16), int(log["logIndex"], 16)))
    numbers = sorted({int(log["blockNumber"], 16) for log in logs})

    def header(n):
        block = rpc(url, "eth_getBlockByNumber", [hex(n), False])
        if int(block["number"], 16) != n:
            raise ValueError(f"invalid block {n}")
        return {k: block[k] for k in ("number", "hash", "timestamp")}

    with ThreadPoolExecutor(3) as pool:
        headers = list(pool.map(header, numbers))
    hashes = {h["number"]: h["hash"] for h in headers}
    if any(hashes.get(log["blockNumber"]) != log["blockHash"] for log in logs):
        raise ValueError(f"noncanonical log on {chain_id}")
    return {"blocks": headers, "logs": logs}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--page-size", type=int, default=1_000_000, help="maximum eth_getLogs range outside Base")
    parser.add_argument("--base-page-size", type=int, default=1000, help="maximum Base eth_getLogs range")
    args = parser.parse_args()
    if min(args.page_size, args.base_page_size) < 1:
        parser.error("--page-size must be positive")
    config = json.loads((HERE / "config.json").read_text())
    contract = config["contracts"]["TheCompact"]
    archive = {}
    for chain, cfg in config["chains"].items():
        data = capture(os.environ[f"PONDER_RPC_URL_{cfg['id']}"], cfg["id"], contract["chain"][chain], contract["address"],
                       args.base_page_size if chain == "base" else args.page_size)
        archive[chain] = data
        print(chain, len(data["logs"]), "logs in", len(data["blocks"]), "blocks", flush=True)
    body = encoded(archive)
    if args.output:
        with args.output.open("xb") as handle:
            handle.write(gzip.compress(body, mtime=0))
    elif gzip.decompress((HERE / "archive.json.gz").read_bytes()) != body:
        raise SystemExit("capture differs from the checked-in historical logs")
