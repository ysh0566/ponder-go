"""Check historical blocks, filtered logs and matching receipts on a benchmark RPC node."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import sys

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parents[1] / "simulation"))
from raw_rpc import Endpoint, request


def log_rows(entries, sample, transactions):
    rows = []
    for entry in entries:
        index = int(entry["transactionIndex"], 16)
        if (entry["blockHash"] != sample["hash"] or int(entry["blockNumber"], 16) != sample["height"]
                or entry["removed"] or not 0 <= index < len(transactions)
                or entry["transactionHash"] != transactions[index]):
            raise ValueError("log and full transaction block disagree")
        rows.append([int(entry["logIndex"], 16), index, entry["transactionHash"], entry["topics"], entry["data"]])
    return sorted(rows)


def check_block(node, config, sample):
    height = hex(sample["height"])
    block = request(node, "eth_getBlockByNumber", [height, True])
    if (block["hash"] != sample["hash"] or int(block["number"], 16) != sample["height"]
            or int(block["timestamp"], 16) != sample["timestamp"]):
        raise ValueError("header differs from archive")
    transactions = []
    for index, tx in enumerate(block["transactions"]):
        if (tx["blockHash"] != block["hash"] or int(tx["blockNumber"], 16) != sample["height"]
                or int(tx["transactionIndex"], 16) != index):
            raise ValueError("invalid full transaction block")
        transactions.append(tx["hash"])
    if len(transactions) != sample["transactions"] or len(set(transactions)) != len(transactions):
        raise ValueError("transaction inventory differs from recorded block")

    criteria = {"fromBlock": height, "toBlock": height, "address": config["address"], "topics": [config["topics"]]}
    logs = request(node, "eth_getLogs", [criteria])
    if any(log["address"].lower() != config["address"] for log in logs):
        raise ValueError("log address differs from contract")
    rows = log_rows(logs, sample, transactions)
    checksum = hashlib.sha256(json.dumps(rows, separators=(",", ":")).encode()).hexdigest()
    if len(rows) != sample["logs"] or checksum != sample["logsSha256"]:
        raise ValueError("filtered logs differ from archive")

    from_receipts = []
    indexes = sorted({row[1] for row in rows})
    for index in indexes:
        receipt = request(node, "eth_getTransactionReceipt", [transactions[index]])
        if (receipt["blockHash"] != block["hash"] or int(receipt["blockNumber"], 16) != sample["height"]
                or receipt["transactionHash"] != transactions[index] or int(receipt["transactionIndex"], 16) != index):
            raise ValueError("receipt and full transaction block disagree")
        matches = [log for log in receipt["logs"] if log["address"].lower() == config["address"]
                   and log["topics"] and log["topics"][0] in config["topics"]]
        if any(log["transactionHash"] != transactions[index] for log in matches):
            raise ValueError("log belongs to another receipt")
        from_receipts.extend(log_rows(matches, sample, transactions))
    if sorted(from_receipts) != rows:
        raise ValueError("receipt logs differ from archive")
    return {"height": sample["height"], "transactions": len(transactions), "matchingReceipts": len(indexes), "logs": len(rows)}


def main():
    samples = json.loads((HERE / "archive-samples.json").read_text())
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("workload", choices=samples)
    cli.add_argument("--chain-id", help="check just one configured chain")
    args = cli.parse_args()
    chains = samples[args.workload]
    if args.chain_id and args.chain_id not in chains:
        cli.error("chain ID is outside the workload")
    for chain, config in chains.items():
        if args.chain_id and args.chain_id != chain:
            continue
        url = os.environ.get("PONDER_RPC_URL_" + chain)
        if not url:
            cli.exit(1, f"set PONDER_RPC_URL_{chain} for the archive node\n")
        node = Endpoint(url, 0.5)
        context = f"chain {chain}"
        try:
            if int(request(node, "eth_chainId", []), 16) != int(chain):
                raise ValueError("unexpected chain ID")
            for sample in config["blocks"]:
                context = f"chain {chain} height {sample['height']}"
                result = check_block(node, config, sample)
                print(json.dumps({"chainId": int(chain), **result}), flush=True)
        except (OSError, KeyError, IndexError, TypeError, ValueError) as exc:
            cli.exit(1, f"{context}: {exc}\n")


if __name__ == "__main__":
    main()
