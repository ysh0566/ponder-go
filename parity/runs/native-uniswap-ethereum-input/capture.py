"""Verify a PoolManager log archive over a pinned Ponder 0.18.2 benchmark range."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import urllib.error

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "simulation"))
from raw_rpc import Endpoint, request

# Chain ID, inclusive range, PoolManager address and public archive endpoint.
NETWORKS = {
    "base": (8453, 25_500_000, 28_500_000, "0x498581ff718922c3f8e6a244956af099b2652b2b",
             "https://base.gateway.tenderly.co"),
    "ethereum": (1, 21_700_000, 22_500_000, "0x000000000004444c5dc75cb358380d2e3de08a90",
                 "https://mainnet.gateway.tenderly.co"),
    "optimism": (10, 131_000_000, 136_000_000, "0x9a13f98cb987694c9f086b1f5eb990eea8264ec3",
                 "https://mainnet.optimism.io"),
    "unichain": (130, 0, 15_500_000, "0x1f98400000000000000000000000000000000004",
                 "https://unichain.gateway.tenderly.co"),
}
INITIALIZE = "0xdd466e674ea557f56295e2d0218a125ea4b4f0f6f3307b95f85e6110838d6438"
SWAP = "0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f"
WORD = re.compile(r"0x[0-9a-f]{64}")
LAYOUT = {
    INITIALIZE: (4, re.compile(r"0x[0-9a-f]{320}")),  # 5 non-indexed ABI words
    SWAP: (3, re.compile(r"0x[0-9a-f]{384}")),        # 6 non-indexed ABI words
}


def record(value):
    return (json.dumps(value, separators=(",", ":")) + "\n").encode()


def fetch(node, method, params):
    for attempt in range(3):
        try:
            return request(node, method, params)
        except urllib.error.HTTPError as err:
            if attempt == 2 or err.code not in (500, 502, 503, 504):
                raise
        except (TimeoutError, ConnectionError):
            if attempt == 2:
                raise
        node.backoff(2 ** (attempt + 1))


def header(node, height):
    block = fetch(node, "eth_getBlockByNumber", [hex(height), False])
    if int(block["number"], 16) != height:
        raise ValueError(f"wrong header for block {height}")
    return [height, block["hash"], block["parentHash"], int(block["timestamp"], 16)]


def get_logs(node, address, lo, hi):
    criteria = {"fromBlock": hex(lo), "toBlock": hex(hi), "address": address, "topics": [list(LAYOUT)]}
    try:
        logs = fetch(node, "eth_getLogs", [criteria])
    except (ValueError, urllib.error.HTTPError) as err:
        reason = str(err)
        if isinstance(err, urllib.error.HTTPError):
            if err.code not in (400, 413):
                raise
            reason = "size" if err.code == 413 else err.read(4096).decode(errors="replace")
        reason = reason.lower()
        capped = any(word in reason for word in ("limit", "size", "range", "too many", "too large", "query returned more than"))
        if lo == hi or not capped:
            raise
    else:
        if len(logs) < 10_000:
            return logs
        if lo == hi:
            raise ValueError(f"cannot verify completeness at {lo}")
    mid = (lo + hi) // 2
    return get_logs(node, address, lo, mid) + get_logs(node, address, mid + 1, hi)


def normalized(node, address, lo, hi):
    groups = {}
    for log in get_logs(node, address, lo, hi):
        height = int(log["blockNumber"], 16)
        if not lo <= height <= hi or log["removed"] is not False or log["address"].lower() != address:
            raise ValueError(f"unexpected log at {height}")
        block_hash, stamp = log["blockHash"], log.get("blockTimestamp")
        if height not in groups:
            if stamp is None:
                _, expected_hash, _, timestamp = header(node, height)
                if expected_hash != block_hash:
                    raise ValueError(f"header differs from log at {height}")
            else:
                timestamp = int(stamp, 16)
            groups[height] = [height, block_hash, timestamp, []]
        block = groups[height]
        if block_hash != block[1] or (stamp is not None and int(stamp, 16) != block[2]):
            raise ValueError(f"inconsistent log header at {height}")
        block[3].append([int(log["logIndex"], 16), int(log["transactionIndex"], 16),
                         log["transactionHash"], log["topics"], log["data"]])
    for height in sorted(groups):
        row = groups[height]
        row[3].sort(key=lambda log: log[0])
        yield row


def summarize(path, lo, hi):
    digest = hashlib.sha256()
    counts = {topic: 0 for topic in LAYOUT}
    blocks = 0
    with gzip.open(path, "rb") as src:
        meta = src.readline()
        digest.update(meta)
        first, last = json.loads(meta)
        for bound, height in [(first, lo), (last, hi)]:
            number, block_hash, parent, timestamp = bound
            if number != height or not WORD.fullmatch(block_hash) or not WORD.fullmatch(parent) or timestamp < 0:
                raise ValueError(f"invalid archive boundary at {height}")
        if lo == hi and first != last:
            raise ValueError(f"mismatched single-block headers at {lo}")
        previous = lo - 1
        for line in src:
            digest.update(line)
            height, block_hash, stamp, logs = json.loads(line)
            if not previous < height <= hi or not WORD.fullmatch(block_hash) or stamp < 0 or not logs:
                raise ValueError(f"invalid archived block at {height}")
            for bound in (first, last):
                if bound[0] == height and [block_hash, stamp] != [bound[1], bound[3]]:
                    raise ValueError(f"events disagree with boundary header at {height}")
            last_index, last_tx, last_hash = -1, -1, None
            for index, tx, tx_hash, topics, data in logs:
                topic_count, payload = LAYOUT[topics[0]]
                if (index <= last_index or tx < max(0, last_tx) or (tx == last_tx and tx_hash != last_hash)
                        or len(topics) != topic_count or not all(WORD.fullmatch(v) for v in [*topics, tx_hash])
                        or not payload.fullmatch(data)):
                    raise ValueError(f"invalid event at {height}/{index}")
                counts[topics[0]] += 1
                last_index, last_tx, last_hash = index, tx, tx_hash
            previous = height
            blocks += 1
    return {"from": lo, "to": hi, "firstParent": first[2], "lastHash": last[1],
            "blocksWithLogs": blocks, "initialize": counts[INITIALIZE], "swap": counts[SWAP],
            "sha256": digest.hexdigest()}


def verify_window(path, lo, hi, expected):
    actual = summarize(path, lo, hi)
    if actual != expected:
        raise ValueError(f"archive differs from published window {lo}-{hi}")
    return actual


def window(node, directory, address, expected, request_blocks):
    lo, hi = expected["from"], expected["to"]
    path = directory / f"{lo}-{hi}.jsonl.gz"
    if node is None or path.exists():
        return verify_window(path, lo, hi, expected)
    first = header(node, lo)
    last = first if lo == hi else header(node, hi)
    with tempfile.NamedTemporaryFile(dir=directory, delete=False) as temp:
        pending = Path(temp.name)
    try:
        with gzip.open(pending, "wb", compresslevel=4) as out:
            out.write(record([first, last]))
            for begin in range(lo, hi + 1, request_blocks):
                for block in normalized(node, address, begin, min(hi, begin + request_blocks - 1)):
                    out.write(record(block))
        result = verify_window(pending, lo, hi, expected)
        pending.replace(path)
        return result
    finally:
        pending.unlink(missing_ok=True)


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("directory", type=Path)
    cli.add_argument("--verify-only", action="store_true", help="verify every window offline against the published manifest")
    cli.add_argument("--chain", choices=NETWORKS, default="ethereum")
    cli.add_argument("--request-blocks", type=int, help="maximum heights per log request")
    args = cli.parse_args()
    if args.request_blocks is not None and args.request_blocks < 1:
        cli.error("--request-blocks must be positive")
    chain_id, first, last, address, default_rpc = NETWORKS[args.chain]
    proof = Path(__file__).resolve().parents[1] / f"native-uniswap-{args.chain}-input"
    manifest = json.loads((proof / "manifest.json").read_text())
    windows = manifest["windows"]
    if (manifest["chainId"] != chain_id or manifest["address"] != address or manifest["topics"] != list(LAYOUT)
            or not windows or windows[0]["from"] != first or windows[-1]["to"] != last
            or any(w["to"] < w["from"] for w in windows)):
        raise ValueError("unexpected benchmark manifest")
    for left, right in zip(windows, windows[1:]):
        if left["to"] + 1 != right["from"] or left["lastHash"] != right["firstParent"]:
            raise ValueError(f"disconnected boundary at {right['from']}")
    node = None
    if not args.verify_only:
        args.directory.mkdir(parents=True, exist_ok=True)
        node = Endpoint(os.environ.get(f"PONDER_RPC_URL_{chain_id}") or default_rpc, 0.4)
        if int(fetch(node, "eth_chainId", []), 16) != chain_id:
            raise ValueError(f"expected chain ID {chain_id}")

    def check(item):
        # Sparse Unichain windows can be fetched with one address-filtered request.
        # Use shorter ranges for dense windows to bound each RPC response.
        total = item["initialize"] + item["swap"]
        span = item["to"] - item["from"] + 1
        request_blocks = args.request_blocks or max(1, span * 1000 // max(total, 1000))
        return window(node, args.directory, address, item, request_blocks)

    with ThreadPoolExecutor(max_workers=2) as pool:
        for item in pool.map(check, windows):
            print(item["from"], item["to"], item["initialize"], item["swap"], flush=True)
    print(f"Verified {len(windows)} windows.")


if __name__ == "__main__":
    main()
