"""Capture the four Base blocks around the first BasePaintBrush Transfer."""
import gzip
import json
import os
from pathlib import Path
import sys

from capture import HERE, encoded, project, rpc

FIRST, TRANSFER, LAST = 2_385_594, 2_385_595, 2_385_596


def capture(endpoint):
    if int(rpc(endpoint, "eth_chainId", []), 16) != 8453:
        raise ValueError("expected Base mainnet")
    contracts = json.loads((HERE / "config.json").read_text())["contracts"]
    paint, brush = (contracts[name]["address"].lower() for name in ("BasePaint", "BasePaintBrush"))
    logs = rpc(endpoint, "eth_getLogs", [{"address": [paint, brush], "fromBlock": hex(FIRST), "toBlock": hex(LAST)}])
    with gzip.open(HERE / "blocks.ndjson.gz", "rt") as historical:
        expected = []
        for line in historical:
            b = json.loads(line)
            if b["number"] > LAST:
                break
            if b["number"] >= FIRST:
                expected.append(b)
    if len(expected) != 1 or expected[0]["number"] != TRANSFER or len(expected[0]["calls"]) != 1:
        raise ValueError("missing first brush transfer and strength read in historical archive")
    call = expected[0]["calls"][0]
    result = rpc(endpoint, "eth_call", [{"to": call["to"], "data": call["data"]}, hex(TRANSFER)])
    if result != call["result"]:
        raise ValueError("wrong historical brush strength")
    blocks = []
    for n in range(FIRST - 1, LAST + 1):
        block = rpc(endpoint, "eth_getBlockByNumber", [hex(n), n >= FIRST])
        if int(block["number"], 16) != n or (blocks and block["parentHash"] != blocks[-1]["hash"]):
            raise ValueError(f"disconnected Base block {n}")
        if n == TRANSFER and (block["hash"], int(block["timestamp"], 16)) != (expected[0]["hash"], expected[0]["timestamp"]):
            raise ValueError("wrong transfer block header")
        if n >= FIRST:
            for i, tx in enumerate(block["transactions"]):
                if int(tx["transactionIndex"], 16) != i or tx["blockHash"] != block["hash"]:
                    raise ValueError("wrong transaction position")
            for log in logs:
                if int(log["blockNumber"], 16) == n and block["transactions"][int(log["transactionIndex"], 16)]["hash"] != log["transactionHash"]:
                    raise ValueError("wrong transaction for contract log")
        blocks.append(block)
    headers = {int(b["number"], 16): (b["hash"], int(b["timestamp"], 16)) for b in blocks}
    if list(project(logs, headers, {TRANSFER: [call]})) != expected:
        raise ValueError("contract logs differ from fixed-history archive")
    return {"blocks": blocks, "logs": logs, "calls": expected[0]["calls"]}


if __name__ == "__main__":
    endpoint = os.getenv("PONDER_RPC_URL_8453") or "https://base.gateway.tenderly.co"
    Path(sys.argv[1]).write_bytes(gzip.compress(encoded(capture(endpoint)), mtime=0))
