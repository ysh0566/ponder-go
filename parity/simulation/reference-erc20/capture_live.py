"""Capture canonical full RPC blocks for ERC-20 fork or repeated-read tests."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import sys
import time

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent))
from raw_rpc import Endpoint, capture_transactions, read


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--window", choices=("deep-fork", "block-reads"), default="deep-fork")
    args = parser.parse_args()
    args.directory.mkdir(parents=True, exist_ok=True)
    blocks = read(HERE / "archive.json.gz")["mainnet"]["blocks"]
    if args.window == "deep-fork":
        schedule = json.loads((HERE / "deep-fork.json").read_bytes())
        first = int(blocks[-1]["number"], 16) - schedule["unfinalizedBlocks"]
        assert first + 1 == schedule["ancestor"]
        blocks += json.loads((HERE / "completion-headers.json").read_bytes())
        last = int(blocks[-1]["number"], 16)
    else:
        schedule = json.loads((HERE / "block-reads.json").read_bytes())
        first, last = schedule["start"] - 1, schedule["end"]
    headers = [dict(h, number=int(h["number"], 16)) for h in blocks if first <= int(h["number"], 16) <= last]
    if [h["number"] for h in headers] != list(range(first, last + 1)):
        raise ValueError("incomplete captured header range")
    node = Endpoint(os.environ.get("PONDER_RPC_URL_1") or "https://mainnet.gateway.tenderly.co", 0.6)

    def capture(header):
        for attempt in range(5):
            try:
                txs = capture_transactions(args.directory, node, header)
                break
            except (OSError, ValueError, KeyError, EOFError):
                if attempt == 4:
                    raise
                time.sleep(2 ** attempt)
        path = args.directory / f"{header['number']}-block.json.gz"
        block = read(path)
        if "logsBloom" in header and block["logsBloom"] != header["logsBloom"]:
            raise ValueError(f"unexpected block bloom at {header['number']}")
        canonical = json.dumps(block, sort_keys=True, separators=(",", ":")).encode()
        return len(txs), hashlib.sha256(canonical).hexdigest()

    with ThreadPoolExecutor(max_workers=3) as pool:
        rows = list(pool.map(capture, headers))
    digest = hashlib.sha256("".join(f"{h['number']} {sha}\n" for h, (_, sha) in zip(headers, rows)).encode())
    print(f"{len(rows)} blocks, {sum(n for n, _ in rows)} transactions, SHA-256 {digest.hexdigest()}")


if __name__ == "__main__":
    main()
