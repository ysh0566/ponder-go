"""Capture the fixed super-assessment callback inputs from archive RPC nodes."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import gzip
import hashlib
import json
import os
from pathlib import Path
import sys
import time
import urllib.error
import urllib.request

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from archive_capture import LOG_FIELDS, encoded, message


def rpc(url, method, params):
    req = urllib.request.Request(url, encoded(message(method, params, 1)), headers={
        "Content-Type": "application/json", "User-Agent": "ponder-go/super-assessment"})
    for attempt in range(4):
        try:
            with urllib.request.urlopen(req, timeout=45) as response:
                reply = json.load(response)
            break
        except urllib.error.HTTPError as exc:
            if exc.code not in (408, 429, 502, 503, 504) or attempt == 3:
                raise
            time.sleep(2 ** attempt)
    if reply.get("id") != 1 or reply.get("result") is None:
        raise ValueError(f"{method}: {reply.get('error')}")
    return reply["result"]


def get_logs(url, f):
    topics = [f.get("topic" + str(i)) for i in range(4)]
    permitted = lambda value: value if isinstance(value, list) else [value]
    rows = rpc(url, "eth_getLogs", [{"fromBlock": hex(f["fromBlock"]), "toBlock": hex(f["toBlock"]),
                                     "address": f["address"], "topics": topics}])
    seen = set()
    for row in rows:
        height, index = int(row["blockNumber"], 16), int(row["logIndex"], 16)
        if (row["removed"] or not f["fromBlock"] <= height <= f["toBlock"] or (height, index) in seen
                or row["address"] not in permitted(f["address"]) or any(
                    topic is not None and (len(row["topics"]) <= i or row["topics"][i] not in permitted(topic))
                    for i, topic in enumerate(topics))):
            raise ValueError(f"invalid log at {height}/{index}")
        seen.add((height, index))
    return [{k: r[k] for k in LOG_FIELDS} for r in rows]


def frames(frame, path=()):
    if "error" in frame:
        return
    yield frame, path
    for i, child in enumerate(frame.get("calls", [])):
        yield from frames(child, (*path, i))


def matches(obj, spec):
    for field, key in (("from", "fromAddress"), ("to", "toAddress")):
        if key in spec:
            addr = spec[key]
            if obj.get(field) not in (addr if isinstance(addr, list) else [addr]):
                return False
    return True


def collect_block(url, trace_url, height, filters, raw_logs):
    filters = [f for f in filters if f["fromBlock"] <= height <= f["toBlock"]]
    tx_filters = [f for f in filters if f["type"] == "transaction"]
    trace_filters = [f for f in filters if f["type"] in ("trace", "transfer")]
    # Full transactions supply canonical positions, hashes and account filters.
    full = bool(tx_filters or trace_filters or raw_logs)
    block = rpc(url, "eth_getBlockByNumber", [hex(height), full])
    if int(block["number"], 16) != height:
        raise ValueError(f"wrong block at {height}")
    header = {k: block[k] for k in ("number", "hash", "parentHash", "timestamp")}
    txs = block["transactions"] if full else []
    for i, tx in enumerate(txs):
        if tx["blockHash"] != block["hash"] or int(tx["transactionIndex"], 16) != i:
            raise ValueError(f"invalid transaction at {height}/{i}")
    needed = {i for i, tx in enumerate(txs) if any(matches(tx, f) for f in tx_filters)}
    for log in raw_logs:
        i = int(log["transactionIndex"], 16)
        if block["hash"] != log["blockHash"] or txs[i]["hash"] != log["transactionHash"]:
            raise ValueError(f"noncanonical log at {height}/{i}")
        needed.add(i)
    traces = []
    if trace_filters:
        calls = rpc(trace_url, "debug_traceBlockByNumber", [hex(height), {"tracer": "callTracer"}])
        if len(calls) != len(txs):
            raise ValueError(f"incomplete block trace at {height}")
        for i, (tx, traced) in enumerate(zip(txs, calls)):
            if tx["hash"] != traced["txHash"]:
                raise ValueError(f"trace transaction differs at {height}/{i}")
            for frame, path in frames(traced["result"]):
                kind = frame["type"].upper()
                for f in trace_filters:
                    if not matches(frame, f):
                        continue
                    if f["type"] == "trace" and (kind != f["callType"] or not frame["input"].startswith(f["functionSelector"])):
                        continue
                    if f["type"] == "transfer" and (kind in ("DELEGATECALL", "CALLCODE") or not int(frame.get("value", "0x0"), 16)):
                        continue
                    traces.append({**{k: frame[k] for k in ("from", "to", "input", "output", "value") if k in frame},
                                   "type": kind, "traceAddress": list(path), "transactionIndex": i, "transactionHash": tx["hash"]})
                    needed.add(i)
                    break
    rows = []
    for i in sorted(needed):
        tx = txs[i]
        receipt = rpc(url, "eth_getTransactionReceipt", [tx["hash"]])
        if receipt["blockHash"] != header["hash"] or receipt["transactionHash"] != tx["hash"] or int(receipt["transactionIndex"], 16) != i or receipt["status"] not in ("0x0", "0x1"):
            raise ValueError(f"invalid receipt at {height}/{i}")
        rows.append({"transactionIndex": i, "hash": tx["hash"], "from": tx["from"], "to": tx["to"], "status": receipt["status"]})
    return {"header": header, "transactions": rows, "traces": traces, "logs": raw_logs}


def collect(name, plan, page_dir, workers):
    chain_id = plan["chains"][name]["id"]
    url = os.environ[f"PONDER_RPC_URL_{chain_id}"]
    trace_url = os.environ.get(f"PONDER_TRACE_RPC_URL_{chain_id}", url)
    if any(int(rpc(u, "eth_chainId", []), 16) != chain_id for u in {url, trace_url}):
        raise ValueError(f"wrong chain for {name}")
    filters = [c["filter"] for c in plan["callbacks"][name]]
    heights = sorted({n for f in filters for n in range(f["fromBlock"], f["toBlock"] + 1)})
    if any(isinstance(f.get(k), dict) for f in filters for k in ("address", "fromAddress", "toAddress")):
        raise ValueError("this seed requires static addresses for every active callback")
    logs = {}
    for f in filters:
        if f["type"] == "log":
            for row in get_logs(url, f):
                logs.setdefault(int(row["blockNumber"], 16), []).append(row)
    def one(n):
        cache_file = page_dir / f"{name}-{n}.json.gz" if page_dir else None
        if cache_file and cache_file.exists():
            return json.loads(gzip.decompress(cache_file.read_bytes()))
        block = collect_block(url, trace_url, n, filters, sorted(logs.get(n, []), key=lambda r: int(r["logIndex"], 16)))
        if cache_file:
            partial = cache_file.with_suffix(".tmp")
            partial.write_bytes(gzip.compress(encoded(block), mtime=0))
            partial.replace(cache_file)
        return block
    with ThreadPoolExecutor(workers) as pool:
        blocks = list(pool.map(one, heights))
    for i, b in enumerate(blocks):
        h = b["header"]
        if int(h["number"], 16) != heights[i] or (i and heights[i-1] == heights[i]-1 and h["parentHash"] != blocks[i-1]["header"]["hash"]):
            raise ValueError(f"disconnected headers at {name}/{heights[i]}")
    print(name, len(blocks), "blocks,", sum(len(b["traces"]) for b in blocks), "traces", flush=True)
    return {"blocks": blocks}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--workers", type=int, default=2)
    parser.add_argument("--page-dir", type=Path, help="reuse completed block captures for this plan")
    args = parser.parse_args()
    if args.workers < 1:
        parser.error("--workers must be positive")
    plan = json.loads((HERE / "plan.json").read_text())
    if args.page_dir:
        args.page_dir = args.page_dir / hashlib.sha256(encoded(plan)).hexdigest()
        args.page_dir.mkdir(parents=True, exist_ok=True)
    archive = {name: collect(name, plan, args.page_dir, args.workers) for name in plan["chains"]}
    body = encoded(archive)
    if args.output:
        with args.output.open("xb") as out:
            out.write(gzip.compress(body, mtime=0))
    elif gzip.decompress((HERE / "archive.json.gz").read_bytes()) != body:
        raise SystemExit("capture differs from the checked-in history")
