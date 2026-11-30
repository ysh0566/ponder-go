"""Compare the assessment archive with the finalized SQD block stream."""
import argparse
import gzip
import json
import pathlib
import time
import urllib.error
import urllib.request

HERE = pathlib.Path(__file__).resolve().parent
DATASETS = {"mainnet": "ethereum-mainnet", "optimism": "optimism-mainnet", "base": "base-mainnet"}
TRANSFER = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
SELECTOR = "0xa9059cbb"


def fields(*names):
    return dict.fromkeys(names, True)


def fetch(dataset, start, end, address):
    query = {
        "type": "evm", "fromBlock": start, "toBlock": end, "includeAllBlocks": True,
        "fields": {
            "block": fields("hash", "number", "parentHash", "timestamp"),
            "log": fields("address", "logIndex", "transactionIndex", "topics", "data"),
            "trace": fields("transactionIndex", "traceAddress", "type", "error", "callType",
                            "callFrom", "callTo", "callInput", "callResultOutput"),
            "transaction": fields("transactionIndex", "hash", "status"),
        },
        "logs": [{"address": [address], "topic0": [TRANSFER], "transaction": True}],
        "traces": [{"callTo": [address], "callSighash": [SELECTOR], "parents": True, "transaction": True}],
    }
    for attempt in range(7):
        route = "stream" if attempt % 2 else "finalized-stream"
        url = f"https://portal.sqd.dev/datasets/{dataset}/{route}"
        headers = {"Content-Type": "application/json", "User-Agent": "ponder-go-assessment"}
        req = urllib.request.Request(url, json.dumps(query).encode(), headers)
        try:
            with urllib.request.urlopen(req, timeout=60) as response:
                return [json.loads(line) for line in response if line.strip()]
        except urllib.error.HTTPError as exc:
            if exc.code not in (429, 502, 503, 504, 529) or attempt == 6:
                raise
        time.sleep(min(16, 2 ** attempt))


def project(block, address):
    txs = {tx["transactionIndex"]: tx for tx in block.get("transactions", [])}
    logs, calls = [], []
    for log in sorted(block.get("logs", []), key=lambda row: row["logIndex"]):
        tx = txs[log["transactionIndex"]]
        if tx["status"] != 1 or log["address"] != address or log["topics"][0] != TRANSFER:
            raise ValueError("unexpected Transfer log")
        if logs and log["logIndex"] == logs[-1]["logIndex"]:
            raise ValueError("duplicate log index")
        logs.append(dict(log, transactionHash=tx["hash"]))

    # A reverted ancestor discards all of its descendants, including successful
    # child frames. Keep the original sibling indices for the callback transcript.
    traces = block.get("traces", [])
    frames = {(row["transactionIndex"], tuple(row["traceAddress"])): row for row in traces}
    if len(traces) != len(frames):
        raise ValueError("duplicate trace path")
    for (index, path), frame in sorted(frames.items()):
        if frame["type"] != "call":
            continue
        action = frame["action"]
        if action["type"].lower() != "call" or action.get("to") != address or not action["input"].startswith(SELECTOR):
            continue
        tx = txs[index]
        if tx["status"] != 1 or any(frames[index, path[:d]].get("error") for d in range(len(path) + 1)):
            continue
        calls.append({"transactionIndex": index, "transactionHash": tx["hash"], "traceAddress": list(path),
                      "from": action["from"], "to": action["to"], "input": action["input"],
                      "output": frame["result"]["output"]})
    return {"header": block["header"], "logs": logs, "calls": calls}


def capture(name, spec):
    number, end = spec["startBlock"], spec["endBlock"]
    address = spec["address"].lower()
    blocks = []
    while number <= end:
        last = min(number + 1, end)
        page = fetch(DATASETS[name], number, last, address)
        if not page:
            raise ValueError(f"empty page at {name} {number}")
        for raw in page:
            block = project(raw, address)
            header = block["header"]
            if number > last or header["number"] != number or (blocks and header["parentHash"] != blocks[-1]["header"]["hash"]):
                raise ValueError(f"disconnected headers at {name} {number}")
            blocks.append(block)
            number += 1
    return blocks


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=pathlib.Path, help="write the archive to a new file")
    args = parser.parse_args()
    cfg = json.loads((HERE / "config.json").read_text())
    result = {name: capture(name, spec) for name, spec in cfg["contracts"]["weth9"]["chain"].items()}
    data = json.dumps(result, sort_keys=True, separators=(",", ":")).encode()
    if args.output:
        with args.output.open("xb") as output:
            output.write(gzip.compress(data, mtime=0))
    elif data != gzip.decompress((HERE / "archive.json.gz").read_bytes()):
        raise SystemExit("SQD returned different headers, logs or call frames")
    else:
        print("All headers, Transfer logs and WETH transfer() calls match.")
