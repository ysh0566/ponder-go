"""Measure a Go writer with warmed logs and empty business tables, then verify every row."""

import argparse
import json
import math
import os
from pathlib import Path
import re
import secrets
import subprocess
import sys
import tempfile
import urllib.request

from ready import measure


HERE = Path(__file__).resolve().parent
PROOF = HERE.parents[1] / "runs"


def configure(workload, excerpt):
    spec = json.loads((HERE / f"{workload}.json").read_text())
    chains = spec["source"]["chains"]
    contract, = spec["source"]["contracts"].values()
    ranges = {}
    for name, chain in chains.items():
        key = str(chain["id"])
        rpc = os.environ.get("PONDER_RPC_URL_" + key)
        if not rpc:
            raise ValueError(f"set PONDER_RPC_URL_{key} to the archive node for {name}")
        query = json.dumps({"jsonrpc": "2.0", "id": 1, "method": "eth_chainId", "params": []}).encode()
        request = urllib.request.Request(rpc, data=query, headers={"Content-Type": "application/json"})
        with urllib.request.urlopen(request, timeout=30) as response:
            chain_id = json.load(response).get("result")
        if not isinstance(chain_id, str) or int(chain_id, 16) != chain["id"]:
            raise ValueError(f"{name} archive endpoint did not identify as chain {key}")
        chain["rpc"] = rpc
        bounds = contract["chain"][name]
        if excerpt:
            bounds["startBlock"], bounds["endBlock"] = excerpt["inclusiveBlocks"][key]
            chain["reorgWindow"] = 0
            chain["maxRequestsPerSecond"] = 200
        ranges[key] = [bounds["startBlock"], bounds["endBlock"]]
    return spec, ranges


def sql(statement, **variables):
    cmd = ["psql", "-XqAtw", "-v", "ON_ERROR_STOP=1"]
    for name, value in variables.items():
        cmd.extend(["-v", f"{name}={value}"])
    return subprocess.check_output([*cmd, "-f", "-"], input=statement, text=True).strip()


def trial(options):
    if not os.environ.get("PGDATABASE"):
        raise ValueError("set PGDATABASE to the disposable benchmark database name")
    scope = "excerpt" if options.excerpt else "full"
    prefix = f"ponder_go_{options.workload}_{scope}_"
    donor = options.donor or prefix + "d_" + secrets.token_hex(6)
    if not re.fullmatch(prefix + "d_[a-f0-9]{12}", donor):
        raise ValueError("donor must be a donor schema from the same workload and range")
    target = prefix + "t_" + secrets.token_hex(6)
    donor_sync = donor.replace("ponder_go_", "ponder_go_c_", 1)
    target_sync = target.replace("ponder_go_", "ponder_go_c_", 1)
    present = sql("""SELECT nspname FROM pg_namespace WHERE nspname IN
                     (:'donor', :'donor_sync', :'target', :'target_sync');""",
                  donor=donor, donor_sync=donor_sync, target=target, target_sync=target_sync)
    if set(present.splitlines()) != ({donor, donor_sync} if options.donor else set()):
        raise ValueError("expected fresh target schemas and the selected donor schemas")

    sample = None
    if options.excerpt:
        sample = json.loads((PROOF / "native-paired-benchmark-startup/results.json").read_text())["workloads"][options.workload]
    spec, ranges = configure(options.workload, sample)
    os.environ["PORT"] = str(options.port)
    os.environ["GOMAXPROCS"] = "2" if options.workload == "reth" else "1"
    print(f"{scope} {options.workload} donor={donor} target={target} ranges={ranges}", file=sys.stderr, flush=True)
    with tempfile.TemporaryDirectory(prefix="ponder-benchmark-") as directory:
        definition = Path(directory) / "workload.json"
        definition.write_text(json.dumps(spec))
        args = [str(definition), donor, target]
        writer = [str(options.writer.resolve()), options.workload]
        subprocess.run([*writer, "prepare", *args], stdout=sys.stderr, check=True)
        for table in spec["schema"]["tables"]:
            occupied = sql('SELECT EXISTS (SELECT 1 FROM :"namespace".:"table");', namespace=target, table=table["name"])
            if occupied != "f":
                raise ValueError(f"business table {table['name']} must be empty before timing")
        elapsed = measure([*writer, "start", *args], options.port, options.timeout)
    verifier = PROOF / "native-benchmark-reference-rows/verify_rows.py"
    check = [sys.executable, str(verifier), options.workload, target]
    if options.excerpt:
        check.append("--excerpt")
    tables = json.loads(subprocess.check_output(check, text=True))
    return {"workload": options.workload, "scope": scope, "inclusiveBlocks": ranges, "donor": donor,
            "target": target, "secondsToFirstHTTP200": elapsed, "tables": tables}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workload", choices=("reth", "uniswap"))
    parser.add_argument("--writer", type=Path, required=True, help="prebuilt benchmark writer")
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--timeout", type=float, required=True, help="maximum timed startup in seconds")
    parser.add_argument("--donor", help="reuse a donor printed by an earlier run")
    parser.add_argument("--excerpt", action="store_true", help="replay the recorded small ranges")
    options = parser.parse_args()
    if not 1 <= options.port <= 65535 or not math.isfinite(options.timeout) or options.timeout <= 0:
        parser.error("provide a valid TCP port and positive finite timeout")
    try:
        report = trial(options)
    except (OSError, ValueError, RuntimeError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"{error}\n")
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
