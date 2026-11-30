import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { gunzipSync } from "node:zlib";

const require = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
const { createPublicClient, custom, decodeEventLog, erc20Abi, zeroAddress, toEventSelector } = require("viem");
const networks = require("viem/chains");
const here = import.meta.dirname;
const source = JSON.parse(fs.readFileSync(path.join(here, "config.json"))).contracts.TheCompact;

export function metadataClient(name, request) {
  return createPublicClient({ chain: networks[name], transport: custom({ request }, { retryCount: 0 }) });
}

export async function captureMetadata(name, logs, endpoint) {
  const first = new Map();
  const abi = source.abi.filter((event) => ["Transfer", "ForcedWithdrawalStatusUpdated"].includes(event.name));
  const selectors = new Set(abi.map((event) => toEventSelector(event)));
  for (const log of logs) {
    if (!selectors.has(log.topics[0])) continue;
    const { args } = decodeEventLog({ abi, topics: log.topics, data: log.data, strict: true });
    const address = "0x" + args.id.toString(16).padStart(64, "0").slice(-40);
    if (address !== zeroAddress && !first.has(address)) first.set(address, log.blockNumber);
  }
  const metadata = {};
  for (const [address, height] of first) {
    const client = metadataClient(name, async ({ method, params }) => {
      assert.equal(method, "eth_call");
      assert.equal(params[1], height);
      const response = await fetch(endpoint, { method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params }) });
      if (!response.ok) throw new Error("archive HTTP response " + response.status);
      const reply = await response.json();
      if (reply.error || !/^0x[0-9a-fA-F]+$/.test(reply.result)) throw new Error(JSON.stringify(reply.error ?? "empty response"));
      metadata[address] = { height, to: params[0].to, data: params[0].data, result: reply.result };
      return reply.result;
    });
    await client.multicall({ blockNumber: BigInt(height), allowFailure: true,
      contracts: ["name", "symbol", "decimals"].map((functionName) => ({ abi: erc20Abi, address, functionName })) });
    assert.ok(metadata[address]);
  }
  return metadata;
}

if (process.argv[1] && path.resolve(process.argv[1]) === path.join(here, "metadata.mjs")) {
  const archive = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const result = {};
  for (const [name, chain] of Object.entries(archive)) {
    result[name] = await captureMetadata(name, chain.logs, process.env["PONDER_RPC_URL_" + networks[name].id]);
  }
  const file = path.join(here, "metadata.json");
  if (process.argv.includes("--write")) fs.writeFileSync(file, JSON.stringify(result) + "\n", { flag: "wx" });
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
}
