"""Capture the canonical Base mint and its Ethereum and Optimism peer heads."""
import gzip
import json
import os
from pathlib import Path
import sys

from capture_rpc import DEFAULTS, capture_receipts
from raw_rpc import Endpoint, capture_block, capture_parent, capture_transactions, read, request, write

HERE = Path(__file__).resolve().parent
RANGES = {"base": (10_500_061, 10_500_063), "mainnet": (22_569_546, 22_569_546),
          "optimism": (133_000_000, 133_000_000)}


def capture(cache):
    plan = json.loads((HERE / "plan.json").read_text())
    archive = read(HERE / "archive.json.gz")
    result = {}
    for chain, (start, end) in RANGES.items():
        directory = cache / chain
        directory.mkdir(parents=True, exist_ok=True)
        chain_id = plan["chains"][chain]["id"]
        default, trace_url = DEFAULTS[chain]
        url = os.getenv(f"PONDER_RPC_URL_{chain_id}") or default
        node = Endpoint(url, 0.5)
        tracer = Endpoint(os.getenv(f"PONDER_TRACE_RPC_URL_{chain_id}") or
                          os.getenv(f"PONDER_RPC_URL_{chain_id}") or trace_url or url, 0.5)
        if int(request(node, "eth_chainId", []), 16) != chain_id:
            raise ValueError(f"incorrect {chain} endpoint")
        source = {int(b["header"]["number"], 16): b for b in archive[chain]["blocks"]}
        captured = []
        for n in range(start, end + 1):
            row = source[n]
            header = {**row["header"], "number": n}
            if n == start:
                capture_parent(directory, node, header)
                captured.append({"block": read(directory / f"{n - 1}-header.json.gz")})
            item = {}
            if chain == "mainnet":
                txs = capture_block(directory, (node, tracer), header, timeout=None)
                item["traces"] = read(directory / f"{n}-traces.json.gz")
            else:
                txs = capture_transactions(directory, node, header)
            item["block"] = read(directory / f"{n}-block.json.gz")
            if item["block"]["parentHash"] != captured[-1]["block"]["hash"]:
                raise ValueError(f"disconnected {chain} block {n}")
            capture_receipts(directory, node, header, txs)
            item["receipts"] = read(directory / f"{n}-receipts.json.gz")
            item["logs"] = []
            if chain in ("base", "mainnet"):
                address = plan["contracts"]["c"]["chain"][chain]["address"]
                accounts = {a.lower() for a in (address if isinstance(address, list) else [address])}
                path = directory / f"{n}-contract-logs.json.gz"
                logs = read(path) if path.exists() else request(node, "eth_getLogs", [{"blockHash": header["hash"], "address": address}])
                by_receipt = [log for receipt in item["receipts"] for log in receipt["logs"] if log["address"].lower() in accounts]
                def identity(log):
                    return tuple(log[k] for k in ("blockHash", "transactionHash", "transactionIndex", "logIndex", "address", "data", "topics"))
                if [identity(log) for log in logs] != [identity(log) for log in by_receipt]:
                    raise ValueError(f"contract logs disagree with {chain} receipts at {n}")
                observed = {(l["transactionHash"], int(l["logIndex"], 16)) for l in logs}
                if any((l["transactionHash"], int(str(l["logIndex"]), 0)) not in observed for l in row["logs"]):
                    raise ValueError(f"missing original {chain} log at {n}")
                if not path.exists():
                    write(path, logs)
                item["logs"] = logs
            captured.append(item)
        result[chain] = captured
    return result


if __name__ == "__main__":
    payload = json.dumps(capture(Path(sys.argv[1])), sort_keys=True, separators=(",", ":")).encode()
    Path(sys.argv[2]).write_bytes(gzip.compress(payload, mtime=0))
