"""Capture raw RPC inputs for the three finalized assessment ranges."""
import argparse
import concurrent.futures
import hashlib
import json
import os
import pathlib
import sys
import time

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from raw_rpc import Endpoint, capture_block, capture_parent, read, request, write

TOPIC = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
DEFAULT_RPC = {
    "mainnet": ("https://ethereum-rpc.publicnode.com", "https://eth.drpc.org"),
    "optimism": ("https://optimism-rpc.publicnode.com", "https://optimism.drpc.org"),
    "base": ("https://mainnet.base.org", "https://base-mainnet.gateway.tatum.io"),
}


def capture_logs(directory, url, headers, address):
    start, end = headers[0]["number"], headers[-1]["number"]
    files = [directory / f"{n}-logs.json.gz" for n in range(start, end + 1)]
    refresh = not all(p.exists() for p in files)
    if not refresh:
        groups = [read(p) for p in files]
    else:
        query = {"fromBlock": hex(start), "toBlock": hex(end), "topics": [TOPIC], "address": address}
        logs = request(url, "eth_getLogs", [query])
        groups = [[] for _ in headers]
        for log in logs:
            n = int(log["blockNumber"], 16)
            if not start <= n <= end:
                raise ValueError(f"out-of-range log at {n}")
            groups[n - start].append(log)
    for header, path, group in zip(headers, files, groups):
        indices = set()
        for log in group:
            idx = int(log["logIndex"], 16)
            if (log["blockHash"] != header["hash"] or int(log["blockNumber"], 16) != header["number"]
                    or log["address"].lower() != address or log["topics"][0] != TOPIC or log["removed"] or idx in indices):
                raise ValueError(f"unexpected log at {header['number']}/{idx}")
            indices.add(idx)
        if refresh:
            write(path, group)


def verify_capture(directory, headers):
    digest = hashlib.sha256()
    totals = {"blocks": len(headers), "transactions": 0, "logs": 0}
    for header in headers:
        n = header["number"]
        values = {}
        for kind in ("block", "logs", "traces"):
            data = read(directory / f"{n}-{kind}.json.gz")
            # A content digest independent of JSON key order and gzip metadata.
            payload = json.dumps(data, sort_keys=True, separators=(",", ":")).encode()
            digest.update(f"{n} {kind} {hashlib.sha256(payload).hexdigest()}\n".encode())
            if kind != "traces":
                values[kind] = data
        txs = values["block"]["transactions"]
        for log in values["logs"]:
            index = int(log["transactionIndex"], 16)
            if not 0 <= index < len(txs) or txs[index]["hash"] != log["transactionHash"]:
                raise ValueError(f"log points at the wrong transaction in {n}")
        totals["transactions"] += len(txs)
        totals["logs"] += len(values["logs"])
    return {**totals, "sha256": digest.hexdigest()}


def capture_chain(name, chain_id, spec, root, headers):
    directory = root / name
    directory.mkdir(parents=True, exist_ok=True)
    default_node, default_tracer = DEFAULT_RPC[name]
    override = os.getenv(f"PONDER_RPC_URL_{chain_id}")
    url = override or default_node
    trace_url = os.getenv(f"PONDER_TRACE_RPC_URL_{chain_id}") or override or default_tracer
    node = Endpoint(url, 0.9)
    tracer = node if trace_url == url else Endpoint(trace_url, 1.5)
    jobs = [(capture_logs, (directory, node, headers[i:i + 10], spec["address"].lower())) for i in range(0, len(headers), 10)]
    jobs.append((capture_parent, (directory, node, headers[0])))
    jobs.extend((capture_block, (directory, (node, tracer), h)) for h in headers)
    # Work on other heights while a gateway is unavailable for an individual block.
    for attempt in range(5):
        pending = []
        with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
            submitted = {pool.submit(fn, *args): (fn, args) for fn, args in jobs}
            for i, future in enumerate(concurrent.futures.as_completed(submitted), 1):
                try:
                    future.result()
                except (OSError, ValueError, KeyError, EOFError) as exc:
                    fn, args = submitted[future]
                    item = args[2]
                    n = item[0]["number"] if isinstance(item, list) else item["number"]
                    print(f"{name} {n} {fn.__name__}: {str(exc)[:220]}", file=sys.stderr, flush=True)
                    pending.append((fn, args))
                if i % 40 == 0:
                    print(f"{name} pass {attempt + 1}: {i}/{len(jobs)} requests grouped by range or block, {len(pending)} pending", flush=True)
        if not pending:
            print(name, json.dumps(verify_capture(directory, headers)), flush=True)
            return
        jobs = pending
        time.sleep(min(30, 2 ** attempt))
    raise RuntimeError(f"{name}: {len(jobs)} incomplete block or log range captures")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=pathlib.Path)
    args = parser.parse_args()
    cfg = json.loads((HERE / "config.json").read_text())
    archive = read(HERE / "archive.json.gz")
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        futures = []
        for name, spec in cfg["contracts"]["weth9"]["chain"].items():
            headers = [record["header"] for record in archive[name]]
            if [h["number"] for h in headers] != list(range(spec["startBlock"], spec["endBlock"] + 1)):
                raise ValueError(f"incomplete reference headers for {name}")
            futures.append(pool.submit(capture_chain, name, cfg["chains"][name]["id"], spec, args.directory, headers))
        for future in futures:
            future.result()


if __name__ == "__main__":
    main()
