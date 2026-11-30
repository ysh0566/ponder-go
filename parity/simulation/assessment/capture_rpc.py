"""Capture raw RPC inputs for the three finalized assessment ranges."""
import argparse
import concurrent.futures
import gzip
import hashlib
import json
import os
import pathlib
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from email.utils import parsedate_to_datetime

HERE = pathlib.Path(__file__).resolve().parent
TOPIC = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
DEFAULT_RPC = {
    "mainnet": ("https://ethereum-rpc.publicnode.com", "https://eth.drpc.org"),
    "optimism": ("https://optimism-rpc.publicnode.com", "https://optimism.drpc.org"),
    "base": ("https://mainnet.base.org", "https://base-mainnet.gateway.tatum.io"),
}


class Endpoint:
    """Share rate limits across capture workers for a single endpoint."""
    def __init__(self, url, interval):
        self.url = url
        self.interval = interval
        self.next_request = 0
        self.lock = threading.Lock()

    def wait(self):
        while True:
            with self.lock:
                delay = self.next_request - time.monotonic()
                if delay <= 0:
                    self.next_request = time.monotonic() + self.interval
                    return
            time.sleep(delay)

    def backoff(self, delay):
        with self.lock:
            self.next_request = max(self.next_request, time.monotonic() + delay)


def request(endpoint, method, params):
    body = json.dumps({"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).encode()
    req = urllib.request.Request(endpoint.url, body, {"Content-Type": "application/json", "User-Agent": "ponder-go-assessment"})
    for attempt in range(3):
        endpoint.wait()
        try:
            with urllib.request.urlopen(req, timeout=65) as res:
                payload = json.load(res)
        except urllib.error.HTTPError as exc:
            if exc.code != 429:
                raise
            retry_after = exc.headers.get("Retry-After")
            if retry_after is None:
                delay = 15 * (attempt + 1)
            elif retry_after.isdigit():
                delay = int(retry_after)
            else:
                delay = max(0, parsedate_to_datetime(retry_after).timestamp() - time.time())
            endpoint.backoff(delay)
            if attempt == 2:
                raise
            continue
        if payload.get("id") != 1 or payload.get("error") or payload.get("result") is None:
            raise ValueError(f"{method}: {payload.get('error', 'missing result')}")
        return payload["result"]


def read(path):
    with gzip.open(path, "rt") as f:
        return json.load(f)


def write(path, value):
    # Interrupted captures can be resumed without exposing a partial block.
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        tmp = pathlib.Path(f.name)
    try:
        with gzip.open(tmp, "wb", compresslevel=3) as f:
            f.write(json.dumps(value, separators=(",", ":")).encode())
        tmp.replace(path)
    finally:
        tmp.unlink(missing_ok=True)


def capture_parent(directory, node, first):
    n = first["number"] - 1
    path = directory / f"{n}-header.json.gz"
    header = read(path) if path.exists() else request(node, "eth_getBlockByNumber", [hex(n), False])
    if int(header["number"], 16) != n or header["hash"] != first["parentHash"]:
        raise ValueError(f"incorrect predecessor at {n}")
    if not path.exists():
        write(path, header)


def capture_transactions(directory, node, header):
    n = header["number"]
    block_file = directory / f"{n}-block.json.gz"
    block = read(block_file) if block_file.exists() else request(node, "eth_getBlockByNumber", [hex(n), True])
    if (int(block["number"], 16), block["hash"], block["parentHash"]) != (n, header["hash"], header["parentHash"]):
        raise ValueError(f"noncanonical block at {n}")
    txs = block["transactions"]
    hashes = set()
    for i, tx in enumerate(txs):
        if (tx["blockHash"] != block["hash"] or int(tx["blockNumber"], 16) != n
                or int(tx["transactionIndex"], 16) != i or tx["hash"] in hashes):
            raise ValueError(f"wrong transaction position at {n}/{i}")
        hashes.add(tx["hash"])
    if not block_file.exists():
        write(block_file, block)
    return txs


def capture_block(directory, endpoints, header):
    node, tracer = endpoints
    txs = capture_transactions(directory, node, header)
    n = header["number"]
    trace_file = directory / f"{n}-traces.json.gz"
    traces = read(trace_file) if trace_file.exists() else request(
        tracer, "debug_traceBlockByNumber", [hex(n), {"tracer": "callTracer", "timeout": "120s"}])
    if [t["txHash"] for t in traces] != [tx["hash"] for tx in txs] or any(not t.get("result") for t in traces):
        raise ValueError(f"incomplete transaction traces at {n}")
    if not trace_file.exists():
        write(trace_file, traces)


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
