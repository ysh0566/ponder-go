"""Check the business tables of a PostgreSQL benchmark deployment against the reference replay."""

import argparse
import hashlib
import json
from pathlib import Path
import subprocess
import sys


TABLE_KEYS = {
    "reth": {
        "account": ("address",),
        "allowance": ("owner", "spender"),
        "transfer_event": ("id",),
        "approval_event": ("id",),
    },
    "uniswap": {"pool": ("chain_id", "pool_id"), "swap": ("chain_id", "id")},
}
DECIMAL_FIELDS = {"amount", "balance", "amount0", "amount1", "liquidity", "sqrt_price_x_96"}
CHAIN_IDS = ("1", "10", "130", "8453")


def row_bytes(row):
    for column, value in row.items():
        if column in DECIMAL_FIELDS and value is not None:
            row[column] = str(value)
        elif isinstance(value, str) and value.startswith(("\\x", "0x")):
            row[column] = "0x" + value[2:].lower()
    return (json.dumps(row, sort_keys=True, separators=(",", ":")) + "\n").encode()


def read_tables(workload, namespace, combined=False):
    tables = TABLE_KEYS[workload]
    groups = ("all",) if combined else (CHAIN_IDS if workload == "uniswap" else ("1",))
    digests = {group: {table: hashlib.sha256() for table in tables} for group in groups}
    counts = {group: dict.fromkeys(tables, 0) for group in groups}
    commands = ["BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;", "SET LOCAL bytea_output = 'hex';"]
    for table, keys in tables.items():
        # PostgreSQL deployments can represent hex keys as bytea or text.
        order = ", ".join(
            "chain_id" if key == "chain_id" else f'lower(t."{key}"::text) COLLATE "C"'
            for key in keys
        )
        commands.append(f"""SELECT '{table}', row_to_json(t)::text FROM :"namespace"."{table}" AS t ORDER BY {order};""")
    commands.append("COMMIT;")
    # FETCH_COUNT keeps psql's result buffer bounded for multi-million-row tables.
    command = ["psql", "-XqAtw", "-F", "\t", "-v", "ON_ERROR_STOP=1", "-v", "FETCH_COUNT=2000",
               "-v", f"namespace={namespace}", "-f", "-"]
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf-8") as psql:
        try:
            psql.stdin.write("\n".join(commands) + "\n")
            psql.stdin.close()
            for line in psql.stdout:
                table, data = line.split("\t", 1)
                row = json.loads(data, parse_float=str)
                group = str(row["chain_id"]) if workload == "uniswap" else "1"
                if combined and group in CHAIN_IDS:
                    group = "all"
                if group not in counts:
                    raise ValueError(f"unexpected chain ID {group} in {table}")
                counts[group][table] += 1
                digests[group][table].update(row_bytes(row))
            if psql.wait() != 0:
                raise RuntimeError("psql failed while reading the benchmark tables")
        finally:
            if psql.poll() is None:
                psql.terminate()
    results = {}
    for group, hashes in digests.items():
        results[group] = {
            table: {"rows": counts[group][table], "sha256": digest.hexdigest()}
            for table, digest in hashes.items()
        }
    return results


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workload", choices=TABLE_KEYS)
    parser.add_argument("namespace", help="PostgreSQL schema containing the business tables")
    reference = parser.add_mutually_exclusive_group()
    reference.add_argument("--excerpt", action="store_true", help="compare the recorded small benchmark ranges")
    reference.add_argument("--expected", type=Path, default=Path(__file__).with_name("results.json"))
    args = parser.parse_args()
    if args.excerpt:
        sample = Path(__file__).parents[1] / "native-paired-benchmark-startup" / "results.json"
        expected = {"all": json.loads(sample.read_text())["workloads"][args.workload]["tables"]}
    else:
        expected = json.loads(args.expected.read_text())[args.workload]
    actual = read_tables(args.workload, args.namespace, combined=args.excerpt)
    print(json.dumps(actual, indent=2))
    if actual != expected:
        for group in sorted(set(actual) | set(expected)):
            for table in sorted(set(actual.get(group, {})) | set(expected.get(group, {}))):
                if actual.get(group, {}).get(table) != expected.get(group, {}).get(table):
                    print(f"{args.workload} chain {group} table {table} differs", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
