"""Capture raw RPC responses for the published super-assessment seed."""
import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
import hashlib
import json
import os
from pathlib import Path
import sys
import time

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from raw_rpc import Endpoint, capture_block, capture_parent, capture_transactions, read, request, write

DEFAULTS = {
    "mainnet": ("https://mainnet.gateway.tenderly.co", "https://ethereum-mainnet.gateway.tatum.io"),
    "optimism": ("https://optimism-rpc.publicnode.com", None),
    "base": ("https://base.gateway.tenderly.co", None),
}


def contains(value, choices):
    return value in choices if isinstance(choices, list) else value == choices


def capture_logs(directory, node, f, headers):
    start, end = f["fromBlock"], f["toBlock"]
    # The published seed has a single log filter on each participating chain.
    path = directory / f"{start}-{end}-log-response.json.gz"
    topics = [f.get(f"topic{i}") for i in range(4)]
    while topics and topics[-1] is None:
        topics.pop()
    query = {"fromBlock": hex(start), "toBlock": hex(end), "address": f["address"], "topics": topics}
    if path.exists():
        record = read(path)
        if record["query"] != query:
            raise ValueError("cached log request differs from the seed filter")
        rows = record["logs"]
    else:
        rows = request(node, "eth_getLogs", [query])
    seen = set()
    for row in rows:
        n, i = int(row["blockNumber"], 16), int(row["logIndex"], 16)
        if (not start <= n <= end or row["blockHash"] != headers[n]["hash"] or row["removed"]
                or (n, i) in seen or not contains(row["address"], f["address"])
                or any(want is not None and (k >= len(row["topics"]) or not contains(row["topics"][k], want))
                       for k, want in enumerate(topics))):
            raise ValueError(f"unexpected historical log at {n}/{i}")
        seen.add((n, i))
    if not path.exists():
        write(path, {"query": query, "logs": rows})
    return rows


def capture_receipts(directory, node, header, txs):
    n = header["number"]
    path = directory / f"{n}-receipts.json.gz"
    rows = read(path) if path.exists() else request(node, "eth_getBlockReceipts", [header["hash"]])
    if len(rows) != len(txs):
        raise ValueError(f"incomplete block receipts at {n}")
    for i, (row, tx) in enumerate(zip(rows, txs)):
        if (row["blockHash"] != header["hash"] or int(row["blockNumber"], 16) != n
                or row["transactionHash"] != tx["hash"] or int(row["transactionIndex"], 16) != i
                or row["status"] not in ("0x0", "0x1")):
            raise ValueError(f"incorrect receipt at {n}/{i}")
    if not path.exists():
        write(path, rows)


def capture_digest(paths):
    digest = hashlib.sha256()
    for path in sorted(paths):
        data = json.dumps(read(path), sort_keys=True, separators=(",", ":")).encode()
        digest.update(f"{path.name} {hashlib.sha256(data).hexdigest()}\n".encode())
    return digest.hexdigest()


def capture_chain(root, name, chain_id, callbacks, blocks):
    directory = root / name
    directory.mkdir(parents=True, exist_ok=True)
    headers = {int(row["header"]["number"], 16): {**row["header"], "number": int(row["header"]["number"], 16)}
               for row in blocks}
    filters = [c["filter"] for c in callbacks]
    heights = sorted({n for f in filters for n in range(f["fromBlock"], f["toBlock"] + 1)})
    if list(headers) != heights:
        raise ValueError(f"reference heights differ for {name}")
    default_node, default_tracer = DEFAULTS[name]
    override = os.getenv(f"PONDER_RPC_URL_{chain_id}")
    url = override or default_node
    trace_url = os.getenv(f"PONDER_TRACE_RPC_URL_{chain_id}") or override or default_tracer or url
    node = Endpoint(url, 0.55)
    tracer = node if trace_url == url else Endpoint(trace_url, 0.9)
    fixed_paths = [directory / f"{heights[0] - 1}-header.json.gz"]
    log_filters = [f for f in filters if f["type"] == "log"]
    fixed_paths.extend(directory / f"{f['fromBlock']}-{f['toBlock']}-log-response.json.gz" for f in log_filters)
    for attempt in range(5):
        try:
            capture_parent(directory, node, headers[heights[0]])
            logs = {}
            for f in log_filters:
                for row in capture_logs(directory, node, f, headers):
                    logs.setdefault(int(row["blockNumber"], 16), []).append(row)
            break
        except (ValueError, OSError, KeyError, EOFError):
            if attempt == 4:
                raise
            time.sleep(2 ** attempt)

    def one(n):
        active = [f for f in filters if f["fromBlock"] <= n <= f["toBlock"]]
        header = headers[n]
        # The same full block authenticates trace roots, log transaction positions and receipts.
        traced = any(f["type"] in ("trace", "transfer") for f in active)
        if traced:
            txs = capture_block(directory, (node, tracer), header, timeout=None)
        else:
            txs = capture_transactions(directory, node, header)
        for row in logs.get(n, []):
            index = int(row["transactionIndex"], 16)
            if not 0 <= index < len(txs) or txs[index]["hash"] != row["transactionHash"]:
                raise ValueError(f"log transaction mismatch at {n}/{index}")
        need_receipts = bool(logs.get(n) and any(f["type"] == "log" and f["hasTransactionReceipt"] for f in active))
        for f in active:
            if f["type"] == "transaction" and f["hasTransactionReceipt"]:
                if any(all(k not in f or contains(tx.get(field), f[k]) for field, k in
                           (("from", "fromAddress"), ("to", "toAddress"))) for tx in txs):
                    need_receipts = True
        if need_receipts:
            capture_receipts(directory, node, header, txs)
        return len(txs), traced, need_receipts

    counts = {}
    pending = heights
    for attempt in range(5):
        failed = []
        with ThreadPoolExecutor(max_workers=4) as workers:
            jobs = {workers.submit(one, n): n for n in pending}
            for i, job in enumerate(as_completed(jobs), 1):
                try:
                    counts[jobs[job]] = job.result()
                except (ValueError, OSError, KeyError, EOFError) as exc:
                    print(name, jobs[job], str(exc)[:200], file=sys.stderr, flush=True)
                    failed.append(jobs[job])
                if i % 50 == 0:
                    print(name, i, "/", len(jobs), "in pass", attempt + 1, flush=True)
        if not failed:
            paths = list(fixed_paths)
            for n, (_, traced, receipts) in counts.items():
                paths.append(directory / f"{n}-block.json.gz")
                if traced:
                    paths.append(directory / f"{n}-traces.json.gz")
                if receipts:
                    paths.append(directory / f"{n}-receipts.json.gz")
            print(name, json.dumps({
                "blocks": len(counts), "transactions": sum(row[0] for row in counts.values()),
                "traced_blocks": sum(row[1] for row in counts.values()),
                "trace_roots": sum(row[0] for row in counts.values() if row[1]),
                "receipt_blocks": sum(row[2] for row in counts.values()), "logs": sum(map(len, logs.values())),
                "sha256": capture_digest(paths),
            }), flush=True)
            return
        pending = sorted(failed)
        time.sleep(2 ** attempt)
    raise RuntimeError(f"{name} has {len(pending)} incomplete blocks")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    args = parser.parse_args()
    plan = json.loads((HERE / "plan.json").read_bytes())
    archive = read(HERE / "archive.json.gz")
    with ThreadPoolExecutor(max_workers=len(archive)) as pool:
        jobs = [pool.submit(capture_chain, args.directory, name, plan["chains"][name]["id"],
                            plan["callbacks"][name], chain["blocks"]) for name, chain in archive.items()]
        for job in jobs:
            job.result()


if __name__ == "__main__":
    main()
