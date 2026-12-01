"""Capture the parent headers and Optimism extension for the local live-fork test."""

import argparse
import gzip
import json
import os
from pathlib import Path

from capture_rpc import DEFAULT_RPC, HERE, Endpoint, capture_block, capture_logs, capture_parent, read, verify_capture


def capture(directory):
    archive = read(HERE / "archive.json.gz")
    config = json.loads((HERE / "config.json").read_text())
    result = {"parents": {}, "optimism": []}
    for name, chain in config["chains"].items():
        dest = directory / name
        dest.mkdir(parents=True, exist_ok=True)
        override = os.getenv(f"PONDER_RPC_URL_{chain['id']}")
        url = override or (DEFAULT_RPC[name][1] if name == "optimism" else DEFAULT_RPC[name][0])
        node = Endpoint(url, 1)
        first = archive[name][0]["header"]
        capture_parent(dest, node, first)
        result["parents"][name] = read(dest / f"{first['number'] - 1}-header.json.gz")
        if name == "optimism":
            tracer = Endpoint(os.getenv("PONDER_TRACE_RPC_URL_10") or url, 1)
            headers = [b["header"] for b in archive[name][1:3]]
            address = config["contracts"]["weth9"]["chain"][name]["address"].lower()
            capture_logs(dest, node, headers, address)
            for header in headers:
                capture_block(dest, (node, tracer), header)
                result[name].append({key: read(dest / f"{header['number']}-{key}.json.gz")
                                     for key in ("block", "logs", "traces")})
            verify_capture(dest, headers)
    return gzip.compress(json.dumps(result, sort_keys=True, separators=(",", ":")).encode(), mtime=0)


if __name__ == "__main__":
    args = argparse.ArgumentParser(description=__doc__)
    args.add_argument("cache", type=Path)
    args.add_argument("output", type=Path)
    opts = args.parse_args()
    opts.output.write_bytes(capture(opts.cache))
