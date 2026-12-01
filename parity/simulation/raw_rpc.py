"""Shared raw RPC capture for the finalized simulation fixtures."""
import gzip
import json
import pathlib
import tempfile
import threading
import time
import urllib.error
import urllib.request
from email.utils import parsedate_to_datetime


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
    timestamp = header["timestamp"]
    if isinstance(timestamp, str):
        timestamp = int(timestamp, 16)
    if (int(block["number"], 16) != n or int(block["timestamp"], 16) != timestamp
            or block["hash"] != header["hash"] or block["parentHash"] != header["parentHash"]):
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


def capture_block(directory, endpoints, header, *, timeout="120s"):
    node, tracer = endpoints
    txs = capture_transactions(directory, node, header)
    n = header["number"]
    trace_file = directory / f"{n}-traces.json.gz"
    options = {"tracer": "callTracer"}
    if timeout is not None:
        options["timeout"] = timeout
    traces = read(trace_file) if trace_file.exists() else request(
        tracer, "debug_traceBlockByNumber", [hex(n), options])
    if [t["txHash"] for t in traces] != [tx["hash"] for tx in txs] or any(not t.get("result") for t in traces):
        raise ValueError(f"incomplete transaction traces at {n}")
    if not trace_file.exists():
        write(trace_file, traces)
    return txs
