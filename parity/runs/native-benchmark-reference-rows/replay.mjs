import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream, readFileSync } from "node:fs";
import { createRequire, registerHooks } from "node:module";
import path from "node:path";
import { pipeline } from "node:stream/promises";
import { pathToFileURL } from "node:url";
import { createGunzip, gunzipSync } from "node:zlib";

const [chain, archive] = process.argv.slice(2);
const chainIds = { reth: 1, ethereum: 1, unichain: 130, optimism: 10, base: 8453 };
if (!archive || !Object.hasOwn(chainIds, chain)) {
  throw new Error("Usage: node replay.mjs <reth|ethereum|unichain|optimism|base> <archive-directory>");
}
const chainId = chainIds[chain];
const app = chain === "reth" ? "reth" : "uniswap";
const upstream = path.resolve(process.env.PONDER_UPSTREAM ?? "../ponder-upstream");
const git = (...args) => execFileSync("git", ["-C", upstream, ...args], { encoding: "utf8" });
assert.equal(git("rev-parse", "HEAD").trim(), "17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334");
git("diff", "--exit-code", "HEAD", "--", "packages/core", "benchmark/apps/" + app, "pnpm-lock.yaml");
const load = (file) => import(pathToFileURL(path.join(upstream, file)));
const { decodeEventLog, toEventSelector } = createRequire(path.join(upstream, "packages/core/package.json"))("viem");
const { encodeCheckpoint, EVENT_TYPES } = await load("packages/core/src/utils/checkpoint.ts");
const contract = app === "reth" ? "RocketTokenRETH" : "PoolManager";
const eventNames = app === "reth" ? ["Transfer", "Approval"] : ["Initialize", "Swap"];
const abi = (await load(`benchmark/apps/${app}/abis/${contract}.ts`))[contract + "Abi"];
const events = new Map(abi.filter((item) => item.type === "event" && eventNames.includes(item.name))
  .map((item) => [toEventSelector(item), [item]]));

// Only the two virtual modules normally provided by Ponder's project loader are supplied here.
const handlers = new Map();
globalThis.benchmarkRegistry = { on(name, fn) { assert(!handlers.has(name)); handlers.set(name, fn); } };
const modules = {
  "ponder:registry": "export const ponder = globalThis.benchmarkRegistry",
  "ponder:schema": app === "reth"
    ? 'export const account="account", allowance="allowance", transferEvent="transfer_event", approvalEvent="approval_event"'
    : 'export default {pool:"pool", swap:"swap"}',
};
const hook = registerHooks({
  resolve(specifier, context, next) {
    if (!Object.hasOwn(modules, specifier)) return next(specifier, context);
    return { url: "data:text/javascript," + encodeURIComponent(modules[specifier]), shortCircuit: true };
  },
});
try {
  await load(`benchmark/apps/${app}/src/index.ts`);
} finally {
  hook.deregister();
  delete globalThis.benchmarkRegistry;
}
assert.deepEqual([...handlers.keys()].sort(), eventNames.map((name) => contract + ":" + name).sort());

const tables = app === "reth" ? ["account", "allowance", "transfer_event", "approval_event"] : ["pool", "swap"];
const sums = new Map(tables.map((table) => [table, createHash("sha256")]));
const counts = Object.fromEntries(tables.map((table) => [table, 0]));
const storedRows = { account: new Map(), allowance: new Map(), pool: new Map() };
const sqlNames = { isOwner: "is_owner", chainId: "chain_id", poolId: "pool_id", tickSpacing: "tick_spacing", sqrtPriceX96: "sqrt_price_x_96" };

function append(table, record) {
  const row = {};
  for (const [name, value] of Object.entries(record)) {
    let normalized = value;
    if (typeof value === "bigint") normalized = value.toString();
    if (typeof value === "string" && value.startsWith("0x")) normalized = value.toLowerCase();
    row[sqlNames[name] ?? name] = normalized;
  }
  sums.get(table).update(JSON.stringify(row, Object.keys(row).sort()) + "\n");
  counts[table]++;
}

function insert(table, values) {
  if (table === "pool") {
    const key = values.poolId.toLowerCase();
    assert(!storedRows.pool.has(key));
    storedRows.pool.set(key, values);
  } else if (table === "account" || table === "allowance") {
    const key = (table === "account" ? values.address : values.owner + values.spender).toLowerCase();
    return { onConflictDoUpdate(update) {
      const old = storedRows[table].get(key);
      storedRows[table].set(key, old ? { ...old, ...(typeof update === "function" ? update(old) : update) } : values);
    } };
  } else {
    append(table, values);
  }
}

const context = { db: { insert: (table) => ({ values: (values) => insert(table, values) }) }, chain: { id: chainId } };
let previousId = "";
async function applyLog(number, timestamp, index, transactionIndex, topics, data) {
  const { args, eventName } = decodeEventLog({ abi: events.get(topics[0]), topics, data, strict: true });
  const blockTimestamp = BigInt(timestamp);
  const id = encodeCheckpoint({
    blockTimestamp, chainId: BigInt(chainId), blockNumber: BigInt(number),
    transactionIndex: BigInt(transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(index),
  });
  assert(id > previousId, "duplicate or out-of-order event");
  previousId = id;
  await handlers.get(contract + ":" + eventName)({ event: { args, id, block: { timestamp: blockTimestamp } }, context });
}

async function replayRETH() {
  const digest = createHash("sha256");
  for (let start = 18600000; start <= 23200000; start += 10000) {
    const end = Math.min(start + 9999, 23200000);
    const rows = JSON.parse(gunzipSync(readFileSync(path.join(archive, `${start}-${end}.json.gz`))));
    rows.sort((a, b) => Number(a.blockNumber) - Number(b.blockNumber) || Number(a.logIndex) - Number(b.logIndex));
    const input = [];
    for (const log of rows) {
      assert.equal(log.address.toLowerCase(), "0xae78736cd615f374d3085123a210448e74fc6393");
      assert.equal(log.removed, false);
      const height = Number(log.blockNumber);
      assert(height >= start && height <= end && log.blockTimestamp != null);
      input.push([height, Number(log.logIndex), Number(log.transactionIndex), log.blockHash, log.transactionHash, log.topics, log.data]);
      await applyLog(height, log.blockTimestamp, log.logIndex, log.transactionIndex, log.topics, log.data);
    }
    const windowHash = createHash("sha256").update(JSON.stringify(input)).digest("hex");
    digest.update(`${start} ${end} ${windowHash}\n`);
  }
  assert.equal(digest.digest("hex"), "4417df89b55f3f05213ad9a0b6c3b2b79b9aaf5d9d07121d5f4c030a8b9a58b8");
}

async function replayUniswap() {
  const manifest = JSON.parse(readFileSync(new URL(`../native-uniswap-${chain}-input/manifest.json`, import.meta.url)));
  assert.equal(manifest.chainId, chainId);
  for (const window of manifest.windows) {
    const digest = createHash("sha256");
    const file = path.join(archive, `${window.from}-${window.to}.jsonl.gz`);
    let lines = 0;
    await pipeline(createReadStream(file), createGunzip(), async (input) => {
      let pending = "";
      for await (const chunk of input) {
        digest.update(chunk);
        const complete = (pending + chunk.toString("ascii")).split("\n");
        pending = complete.pop();
        for (const line of complete) {
          const record = JSON.parse(line);
          if (lines++ === 0) {
            assert.equal(record[0][0], window.from);
            assert.equal(record[1][0], window.to);
            continue;
          }
          const [height, , timestamp, logs] = record;
          for (const [index, transactionIndex, , topics, data] of logs) {
            await applyLog(height, timestamp, index, transactionIndex, topics, data);
          }
        }
      }
      assert.equal(pending, "");
    });
    assert.equal(lines, window.blocksWithLogs + 1);
    assert.equal(digest.digest("hex"), window.sha256);
  }
}

if (app === "reth") await replayRETH();
else await replayUniswap();
for (const [table, records] of Object.entries(storedRows)) {
  for (const key of [...records.keys()].sort()) append(table, records.get(key));
}
const results = Object.fromEntries(tables.map((table) => [table, { rows: counts[table], sha256: sums.get(table).digest("hex") }]));
const expected = JSON.parse(readFileSync(new URL("results.json", import.meta.url)))[app][String(chainId)];
assert.deepEqual(results, expected);
console.log(JSON.stringify(results, null, 2));
