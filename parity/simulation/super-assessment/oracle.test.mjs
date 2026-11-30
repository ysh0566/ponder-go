import assert from "node:assert/strict";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gunzipSync, gzipSync } from "node:zlib";
import { setupCommon, context } from "@/_test/setup.js";
import { buildConfig, buildIndexingFunctions } from "@/build/config.js";
import { buildEvents, decodeEvents } from "@/runtime/events.js";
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

test("compare all six super-assessment tables for the published seed", async () => {
  process.env.SEED = plan.seed;
  process.env.ORDERING = pick(["multichain", "omnichain"], "ordering");
  const { default: app } = await import("@app/ponder.config.ts");
  await import("@app/src/index.ts");
  assert.equal(app.ordering, plan.ordering);
  for (const key of ["contracts", "accounts", "blocks"]) {
    assert.deepEqual(JSON.parse(JSON.stringify(app[key])), plan[key]);
  }
  const { chains, callbacks } = await compile(app);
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
  }, async db => {
    const tables = {};
    for (const name of ["checkpoints", "blocks", "transactions", "transaction_receipts", "traces", "logs"]) {
      const order = name === "checkpoints" ? "chain_id" : 'name COLLATE "C", id COLLATE "C"';
      tables[name] = (await db.query('SELECT row_to_json(t)::text AS row FROM public.' + name + ' AS t ORDER BY ' + order)).rows.map(r => JSON.parse(r.row));
    }
    return tables;
  });
  const counts = Object.fromEntries(Object.entries(tables).map(([k, v]) => [k, v.length]));
  assert.deepEqual(counts, { checkpoints: 2, blocks: 10847, transactions: 10841, transaction_receipts: 13, traces: 10828, logs: 5 });
  const file = path.join(here, "tables.json.gz");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, gzipSync(JSON.stringify(tables), { level: 9 }));
  else assert.deepEqual(tables, JSON.parse(gunzipSync(fs.readFileSync(file))));
});
