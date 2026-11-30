import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { gzipSync, gunzipSync } from "node:zlib";
import { encodeCheckpoint, EVENT_TYPES } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import "@app/src/TheCompact.ts";
import { referenceTables } from "../reference-database.mjs";
import { metadataClient } from "./metadata.mjs";

const here = import.meta.dirname;
const require = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
const { decodeEventLog, toEventSelector } = require("viem");
const json = (file) => JSON.parse(fs.readFileSync(path.join(here, file)));
const unarchive = (file) => JSON.parse(gunzipSync(fs.readFileSync(path.join(here, file))));
const quote = (field) => '"' + field.replaceAll('"', '""') + '"';

test("The Compact's original handlers reproduce the historical business tables", async () => {
  const cfg = json("config.json");
  process.env.ORDERING = cfg.ordering;
  const { default: app } = await import("@app/ponder.config.ts");
  const src = app.contracts.TheCompact;
  const decl = cfg.contracts.TheCompact;
  assert.deepEqual(src.chain, decl.chain);
  assert.equal(src.address, decl.address);
  const handlers = new Map(ponder.fns.map(({ name, fn }) => [name, fn]));
  const abi = src.abi.filter((event) => event.type === "event" && handlers.has("TheCompact:" + event.name));
  assert.deepEqual(abi, decl.abi);
  const selectors = new Set(abi.map((entry) => toEventSelector(entry)));
  const archive = unarchive("archive.json.gz");
  const metadata = json("metadata.json");
  assert.deepEqual(Object.keys(archive).sort(), Object.keys(app.chains).sort());
  const events = [];
  for (const [name, { blocks, logs }] of Object.entries(archive)) {
    const chainId = app.chains[name].id;
    assert.equal(cfg.chains[name].id, chainId);
    const headers = new Map(blocks.map((b) => [b.number, b]));
    for (const log of logs) {
      const h = headers.get(log.blockNumber);
      assert.equal(h.hash, log.blockHash);
      const number = BigInt(h.number), timestamp = BigInt(h.timestamp);
      assert.ok(number >= src.chain[name].startBlock && number <= src.chain[name].endBlock);
      if (!selectors.has(log.topics[0])) continue;
      const { args, eventName } = decodeEventLog({ abi, topics: log.topics, data: log.data, strict: true });
      const id = encodeCheckpoint({ chainId, blockNumber: number, blockTimestamp: timestamp,
        transactionIndex: BigInt(log.transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) });
      events.push({ name, eventName, event: { args, id, block: { number, timestamp } } });
    }
  }
  events.sort((a, b) => a.event.id.localeCompare(b.event.id, "en"));
  assert.equal(new Set(events.map(({event}) => event.id)).size, events.length);
  const used = new Set();
  const tables = await referenceTables("compact-reference", cfg.ordering, schemaExports, async (db) => {
    for (const { name, eventName, event } of events) {
      const client = metadataClient(name, async ({ method, params }) => {
        assert.equal(method, "eth_call");
        const record = Object.values(metadata[name]).find((r) => r.height === params[1] && r.data === params[0].data);
        assert.equal(params[0].to.toLowerCase(), record.to.toLowerCase());
        used.add(name + record.data);
        return record.result;
      });
      await handlers.get("TheCompact:" + eventName)({ event, context: { db, chain: { id: app.chains[name].id, name },
        client: { multicall: (options) => client.multicall({ ...options, blockNumber: event.block.number }) } } });
    }
  }, async (client) => {
    const output = {};
    for (const t of json("schema.json").tables) {
      const { fields } = await client.query("SELECT * FROM " + quote(t.name) + " LIMIT 0");
      const columns = t.columns.map((c) => c.name);
      assert.deepEqual(fields.map((f) => f.name).sort(), [...columns].sort());
      const projection = columns.map((name) => quote(name) + "::text AS " + quote(name)).join(", ");
      const keys = t.primaryKey ?? t.columns.filter((c) => c.primary).map((c) => c.name);
      const order = keys.map((name) => quote(name) + '::text COLLATE "C"').join(", ");
      output[t.name] = (await client.query("SELECT " + projection + " FROM " + quote(t.name) + " ORDER BY " + order)).rows;
    }
    return output;
  });
  assert.equal(used.size, Object.values(metadata).reduce((n, rows) => n + Object.keys(rows).length, 0));
  const reference = { callbacks: Object.fromEntries(Object.keys(archive).map((name) => [
    name, events.filter((e) => e.name === name).map((e) => [e.event.id, e.eventName])])),
    tables };
  if (process.env.PONDER_WRITE_REFERENCE === "1") {
    fs.writeFileSync(path.join(here, "tables.json.gz"), gzipSync(JSON.stringify(reference), { level: 9 }));
  } else assert.deepEqual(reference, unarchive("tables.json.gz"));
  console.log(events.length, Object.fromEntries(Object.entries(tables).map(([name, rows]) => [name, rows.length])));
});
