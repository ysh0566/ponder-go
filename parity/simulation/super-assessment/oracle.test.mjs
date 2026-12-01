import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gunzipSync, gzipSync } from "node:zlib";
import { setupCommon, context } from "@/_test/setup.js";
import { buildConfig, buildIndexingFunctions } from "@/build/config.js";
import { buildEvents, decodeEvents } from "@/runtime/events.js";
import { blockToCheckpoint, encodeCheckpoint } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import { referenceTables } from "../reference-database.mjs";

const here = import.meta.dirname;
const require = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
const rng = require("seedrandom");
const plan = JSON.parse(fs.readFileSync(path.join(here, "plan.json")));
const pick = (values, tag) => values[Math.floor(values.length * rng(plan.seed + tag)())];

async function compile(app) {
  setupCommon();
  try {
    const configBuild = buildConfig({ common: context.common, config: app });
    // These sources all have numeric bounds. Supply a captured header for the compiler's head lookup.
    const heads = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "../uniswap-v4/archive.json.gz"))));
    configBuild.rpcs = configBuild.chains.map(chain => ({ async request(req) {
      assert.equal(req.method, "eth_getBlockByNumber");
      assert.deepEqual(req.params, ["latest", false]);
      return { ...heads[chain.name].blocks.at(-1), transactions: [] };
    } }));
    for (const chain of configBuild.chains) chain.reorgWindow = 0;
    const built = await buildIndexingFunctions({ common: context.common, config: app, indexingFunctions: ponder.fns, configBuild });
    const random = rng(plan.seed + "_super_assessment_filter");
    const rate = pick([0, 0.25, 0.5], "super-assessment-filter-rate");
    const callbacks = built.eventCallbacks.map(group => group.filter(() => random() >= rate));
    for (const [i, chain] of built.chains.entries()) {
      const declarations = callbacks[i].map(({ name, filter: { include, ...filter } }) => ({ name, filter }));
      assert.deepEqual(JSON.parse(JSON.stringify(declarations)), plan.callbacks[chain.name]);
    }
    return { chains: built.chains, callbacks };
  } finally {
    await context.common.shutdown.kill();
  }
}

function decode(row, chain, callbacks) {
  const blockNumber = Number(row.header.number);
  const block = { ...row.header, number: BigInt(blockNumber), timestamp: BigInt(row.header.timestamp) };
  const transactions = row.transactions.map(({ status, ...tx }) => ({ ...tx, blockNumber }));
  const transactionReceipts = row.transactions.map(({ hash, transactionIndex, status }) => ({
    transactionHash: hash, transactionIndex, blockNumber, status: status === "0x1" ? "success" : "reverted" }));
  const logs = row.logs.map(log => ({ ...log, blockNumber, logIndex: Number(log.logIndex), transactionIndex: Number(log.transactionIndex) }));
  const traces = row.traces.map(trace => ({ ...trace, blockNumber, value: BigInt(trace.value ?? 0) }));
  const raw = buildEvents({ blocks: [block], chainId: chain.id, childAddresses: new Map(), eventCallbacks: callbacks,
    transactions, transactionReceipts, traces, logs });
  return decodeEvents({ logger: { debug: assert.fail } }, chain, callbacks, raw);
}

async function readTables(db) {
  const tables = {};
  for (const name of ["checkpoints", "blocks", "transactions", "transaction_receipts", "traces", "logs"]) {
    const order = name === "checkpoints" ? "chain_id" : 'name COLLATE "C", id COLLATE "C"';
    tables[name] = (await db.query('SELECT row_to_json(t)::text AS row FROM public.' + name + ' AS t ORDER BY ' + order)).rows.map(r => JSON.parse(r.row));
  }
  return tables;
}

async function project() {
  process.env.SEED = plan.seed;
  process.env.ORDERING = pick(["multichain", "omnichain"], "ordering");
  const { default: app } = await import("@app/ponder.config.ts");
  await import("@app/src/index.ts");
  assert.equal(app.ordering, plan.ordering);
  for (const key of ["contracts", "accounts", "blocks"]) {
    assert.deepEqual(JSON.parse(JSON.stringify(app[key])), plan[key]);
  }
  return { app, ...await compile(app) };
}

test("compare all six super-assessment tables for the published seed", async () => {
  const { app, chains, callbacks } = await project();
  const archive = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const tables = await referenceTables("super-assessment", app.ordering, schemaExports, async db => {
    for (const [i, chain] of chains.entries()) {
      assert.equal(chain.id, plan.chains[chain.name].id);
      const heights = new Set();
      for (const { filter } of callbacks[i]) {
        for (let n = filter.fromBlock; n <= filter.toBlock; n++) heights.add(n);
      }
      const rows = archive[chain.name].blocks;
      assert.deepEqual(rows.map(r => Number(r.header.number)), [...heights].sort((a, b) => a - b));
      for (const row of rows) {
        for (const { event, eventCallback } of decode(row, chain, callbacks[i])) {
          await eventCallback.fn({ event, context: { db, chain } });
        }
      }
    }
  }, readTables);
  const counts = Object.fromEntries(Object.entries(tables).map(([k, v]) => [k, v.length]));
  assert.deepEqual(counts, { checkpoints: 2, blocks: 10847, transactions: 10841, transaction_receipts: 13, traces: 10828, logs: 5 });
  const file = path.join(here, "tables.json.gz");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, gzipSync(JSON.stringify(tables), { level: 9 }));
  else assert.deepEqual(tables, JSON.parse(gunzipSync(fs.readFileSync(file))));
});

test("six original tables across a Base mint fork with two peer chains", async () => {
  const { app, chains, callbacks } = await project();
  const load = name => JSON.parse(gunzipSync(fs.readFileSync(path.join(here, name))));
  const archive = load("archive.json.gz"), capture = load("live-blocks.json.gz");
  const windows = { mainnet: [22_569_546, 22_569_546], optimism: [133_000_000, 133_000_000], base: [10_500_061, 10_500_063] };
  const mint = 10_500_062;
  const projectConfig = structuredClone(plan);
  delete projectConfig.seed;
  const selected = {};
  for (const [name, [start, end]] of Object.entries(windows)) {
    projectConfig.chains[name].reorgWindow = name === "base" ? 1 : 0;
    selected[name] = plan.callbacks[name].filter(({ filter }) => start <= filter.toBlock && end >= filter.fromBlock)
      .map(({ name, filter }) => ({ name, filter: { ...filter, fromBlock: start, toBlock: end } }));
  }
  delete projectConfig.callbacks;
  for (const group of ["contracts", "accounts", "blocks"]) {
    for (const [source, declaration] of Object.entries(projectConfig[group])) {
      for (const [chain, overrides] of Object.entries(declaration.chain)) {
        if (!selected[chain].some(cb => cb.filter.sourceId === source)) delete declaration.chain[chain];
        else [overrides.startBlock, overrides.endBlock] = windows[chain];
      }
      if (Object.keys(declaration.chain).length === 0) delete projectConfig[group][source];
    }
  }
  async function snapshot(empty) {
    const events = {};
    const tables = await referenceTables("super-live", app.ordering, schemaExports, async db => {
      for (const [i, chain] of chains.entries()) {
        events[chain.name] = [];
        const [start, end] = windows[chain.name];
        const blocks = archive[chain.name].blocks.filter(b => start <= Number(b.header.number) && Number(b.header.number) <= end);
        assert.equal(blocks.length, end - start + 1);
        for (const [j, row] of blocks.entries()) {
          const b = capture[chain.name][j + 1].block;
          assert.deepEqual([row.header.hash, row.header.timestamp, b.parentHash], [b.hash, b.timestamp, capture[chain.name][j].block.hash]);
          if (empty && chain.name === "base" && Number(b.number) === mint) continue;
          for (const { event, eventCallback } of decode(row, chain, callbacks[i])) {
            await eventCallback.fn({ event, context: { db, chain } });
            events[chain.name].push([eventCallback.name, event.id]);
          }
        }
      }
    }, readTables);
    return { tables, events };
  }
  const canonical = await snapshot(false), empty = await snapshot(true);
  const counts = rows => Object.fromEntries(Object.entries(rows).map(([name, r]) => [name, r.length]));
  assert.deepEqual(counts(canonical.tables), { checkpoints: 2, blocks: 4, transactions: 4, transaction_receipts: 1, traces: 3, logs: 1 });
  assert.deepEqual(counts(empty.tables), { checkpoints: 1, blocks: 3, transactions: 3, transaction_receipts: 0, traces: 3, logs: 0 });
  const heads = {}, finish = {};
  for (const chain of chains) {
    const blocks = capture[chain.name];
    const head = b => ({ hash: b.hash, parentHash: b.parentHash, checkpoint: encodeCheckpoint(blockToCheckpoint(b, chain.id, "up")) });
    finish[chain.id] = head(blocks.at(-1).block);
    heads[chain.id] = head(blocks.at(chain.name === "base" ? -2 : -1).block);
  }
  const expected = { project: projectConfig, selected, canonical, empty, heads, finish,
    siblingHash: "0x" + createHash("sha256").update("super-mint-empty-v1:" + heads[8453].hash).digest("hex") };
  const file = path.join(here, "live-fork.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(expected, null, 2) + "\n");
  else assert.deepEqual(expected, JSON.parse(fs.readFileSync(file)));
});
