import assert from "node:assert/strict";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gzipSync, gunzipSync } from "node:zlib";
import { encodeCheckpoint, EVENT_TYPES } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import "@app/src/index.ts";

import { liveFork } from "./live-fork.mjs";
import { referenceTables } from "../reference-database.mjs";

const here = import.meta.dirname;
const upstream = process.env.PONDER_UPSTREAM;
const req = createRequire(path.join(upstream, "simulation-test/package.json"));
const { decodeEventLog } = req("viem");
const seedrandom = req("seedrandom");
const seed = "75ae0bbb7a3614c3a5a6e2b889f6a03d805a68637cb18244394f8460ce297f5e";
const pick = (choices, tag) => choices[Math.floor(choices.length * seedrandom(seed + tag)())];

test("compare both uniswap-v4 tables with the original indexing store", async () => {
  const cfg = JSON.parse(fs.readFileSync(path.join(here, "config.json")));
  process.env.ORDERING = pick(["multichain", "omnichain"], "ordering");
  const { default: appConfig } = await import("@app/ponder.config.ts");
  const source = appConfig.contracts.PoolManager;
  const capture = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  assert.deepEqual(source.chain, cfg.contracts.PoolManager.chain);
  assert.equal(cfg.ordering, appConfig.ordering);
  assert.deepEqual(Object.keys(capture).sort(), Object.keys(appConfig.chains).sort());
  const events = [];
  for (const [name, { blocks, logs }] of Object.entries(capture)) {
    assert.equal(cfg.chains[name].id, appConfig.chains[name].id);
    assert.equal(cfg.chains[name].reorgWindow, pick([0, 0, 50, 100, 250, 300], "unfinalized-blocks"));
    assert.equal(cfg.chains[name].cacheRpcRequests, pick([true, false], "cache-rpc-requests"));
    const heights = new Map(blocks.map((b) => [b.hash, BigInt(b.timestamp)]));
    for (const log of logs) {
      const decoded = decodeEventLog({ abi: source.abi, topics: log.topics, data: log.data, strict: true });
      const id = encodeCheckpoint({ blockTimestamp: heights.get(log.blockHash), chainId: cfg.chains[name].id, blockNumber: BigInt(log.blockNumber),
        transactionIndex: BigInt(log.transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) });
      events.push({ decoded, id, chain: appConfig.chains[name], time: Number(heights.get(log.blockHash)) });
    }
  }
  events.sort((a, b) => a.id.localeCompare(b.id, "en"));
  assert.equal(new Set(events.map((event) => event.id)).size, events.length);
  const handlers = new Map(ponder.fns.map(({ name, fn }) => [name, fn]));
  const writeTables = (selected) => referenceTables("v4-reference", appConfig.ordering, schemaExports, async (db) => {
    for (const { decoded, id, chain } of selected) {
      await handlers.get("PoolManager:" + decoded.eventName)({ event: { args: decoded.args, id }, context: { db, chain } });
    }
  }, async (client) => {
    const tables = {};
    tables.pool = (await client.query('SELECT * FROM public.pool ORDER BY pool_id COLLATE "C", chain_id')).rows;
    tables.swap = (await client.query('SELECT * FROM public.swap ORDER BY id COLLATE "C"')).rows;
    return tables;
  });
  const tables = await writeTables(events);
  const { fork, interruption } = await liveFork(capture, events, seedrandom, writeTables);
  for (const [name, expected] of [["tables", tables], ["live-fork", fork], ["replay-interruption", interruption]]) {
    const file = path.join(here, name + ".json.gz");
    if (process.env.PONDER_WRITE_REFERENCE === "1") {
      fs.writeFileSync(file, gzipSync(JSON.stringify(expected), { level: 9 }));
    } else {
      assert.deepEqual(expected, JSON.parse(gunzipSync(fs.readFileSync(file))));
    }
  }
});
