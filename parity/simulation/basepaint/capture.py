"""Collect BasePaint's Base logs, block timestamps and block-scoped contract reads."""
import argparse
import collections
import gzip
import hashlib
import json
import os
from pathlib import Path
import sys
import tempfile

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from archive_capture import encoded, message, request

TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
STARTED = "0x006e0c97de781a7389d44ba8fd35d1467cabb17ed04d038d166d34ab819213f3"
STRENGTHS = "0xef77c186"
EPOCH_DURATION = "0x4ff0876a"
LOG_COLUMNS = ("address", "topics", "data", "logIndex", "transactionHash", "transactionIndex")


def rpc(url, method, params):
    reply = request(url, message(method, params, 1))
    if reply.get("id") != 1 or reply.get("result") is None:
        raise ValueError(f"{method} returned {reply.get('error')}")
    return reply["result"]


def calls_for(log, paint, brush):
    address, topic = log["address"].lower(), log["topics"][0]
    if address == paint and topic == STARTED:
        return paint, EPOCH_DURATION
    if address == brush and topic == TRANSFER:
        if len(log["topics"]) != 4:
            raise ValueError("invalid ERC-721 Transfer topics")
        return brush, STRENGTHS + log["topics"][3][2:]


def project(logs, headers, calls):
    blocks = {}
    ordered = sorted(logs, key=lambda log: (int(log["blockNumber"], 16), int(log["logIndex"], 16)))
    for log in ordered:
        n = int(log["blockNumber"], 16)
        block_hash, timestamp = headers[n]
        if log["removed"] or log["blockHash"] != block_hash:
            raise ValueError(f"noncanonical log at {n}")
        if n not in blocks:
            blocks[n] = {"number": n, "hash": block_hash, "timestamp": timestamp,
                         "logs": [], "calls": sorted(calls.get(n, []), key=lambda c: (c["to"], c["data"]))}
        rows = blocks[n]["logs"]
        if rows and int(rows[-1]["logIndex"], 16) == int(log["logIndex"], 16):
            raise ValueError(f"duplicate log at {n}")
        rows.append({k: log[k] for k in LOG_COLUMNS})
    return blocks.values()


def fetch_page(url, lo, hi, paint, brush):
    logs = rpc(url, "eth_getLogs", [{"address": [paint, brush], "fromBlock": hex(lo), "toBlock": hex(hi)}])
    headers, required = {}, set()
    for log in logs:
        n = int(log["blockNumber"], 16)
        if not lo <= n <= hi or log["address"].lower() not in (paint, brush) or not log["topics"]:
            raise ValueError(f"unexpected contract log at {n}")
        if n not in headers and log.get("blockTimestamp") is None:
            b = rpc(url, "eth_getBlockByNumber", [hex(n), False])
            if int(b["number"], 16) != n:
                raise ValueError(f"wrong block at {n}")
            headers[n] = b["hash"], int(b["timestamp"], 16)
        if log.get("blockTimestamp") is not None:
            header = log["blockHash"], int(log["blockTimestamp"], 16)
            if headers.setdefault(n, header) != header:
                raise ValueError(f"conflicting header at {n}")
        read = calls_for(log, paint, brush)
        if read:
            required.add((n, *read))
    calls = collections.defaultdict(list)
    items = sorted(required)
    for offset in range(0, len(items), 20):
        chunk = items[offset:offset + 20]
        batch = [message("eth_call", [{"to": to, "data": data}, hex(n)], i) for i, (n, to, data) in enumerate(chunk, 1)]
        replies = request(url, batch)
        if not isinstance(replies, list) or len(replies) != len(chunk):
            raise ValueError("incomplete historical eth_call batch")
        by_id = {reply["id"]: reply.get("result") for reply in replies}
        for i, (n, to, data) in enumerate(chunk, 1):
            result = by_id.get(i)
            if not isinstance(result, str) or not result.startswith("0x") or len(result) != 66:
                raise ValueError(f"invalid historical contract result at {n}, {to}, {data}")
            int(result, 16)
            calls[n].append({"to": to, "data": data, "result": result})
    return project(logs, headers, calls)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, help="write the capture to a new gzip file")
    parser.add_argument("--page-size", type=int, default=1000)
    options = parser.parse_args()
    if options.page_size < 1:
        parser.error("page size must be positive")
    if options.output and options.output.exists():
        parser.error("output file already exists")
    url = os.environ["PONDER_RPC_URL_8453"]
    if int(rpc(url, "eth_chainId", []), 16) != 8453:
        raise ValueError("expected Base mainnet")
    source = json.loads((HERE / "config.json").read_text())["contracts"]
    paint, brush = source["BasePaint"], source["BasePaintBrush"]
    lo, hi = paint["startBlock"], paint["endBlock"]
    if (lo, hi) != (brush["startBlock"], brush["endBlock"]):
        raise ValueError("mismatched source ranges")
    digest = hashlib.sha256()
    directory = options.output.parent if options.output else None
    with tempfile.NamedTemporaryFile(dir=directory) as tmp:
        with gzip.GzipFile(fileobj=tmp, filename="", mode="wb", compresslevel=6, mtime=0) as output:
            for n in range(lo, hi + 1, options.page_size):
                for block in fetch_page(url, n, min(hi, n + options.page_size - 1),
                                        paint["address"].lower(), brush["address"].lower()):
                    line = encoded(block) + b"\n"
                    digest.update(line)
                    output.write(line)
        if options.output:
            tmp.flush()
            os.link(tmp.name, options.output)
        else:
            with gzip.open(HERE / "blocks.ndjson.gz", "rb") as existing:
                if hashlib.file_digest(existing, "sha256").digest() != digest.digest():
                    raise SystemExit("recaptured BasePaint history differs")


if __name__ == "__main__":
    main()
