import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { createRequire } from "node:module";
import { createInterface } from "node:readline";
import { createGunzip } from "node:zlib";
import { encodeCheckpoint, EVENT_TYPES } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import "@app/src/BasePaint.ts";
import "@app/src/BasePaintBrush.ts";
import { referenceTables } from "../reference-database.mjs";

const here = import.meta.dirname;
const require = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
const { createPublicClient, custom, decodeEventLog, toEventSelector } = require("viem");
const { base } = require("viem/chains");
const json = (file) => JSON.parse(fs.readFileSync(path.join(here, file)));
const quote = (field) => '"' + field.replaceAll('"', '""') + '"';

test("BasePaint's original store reproduces all eight historical table digests", { timeout: 1_800_000 }, async () => {
  const cfg = json("config.json");
  process.env.ORDERING = cfg.ordering;
  const { default: app } = await import("@app/ponder.config.ts");
  assert.equal(app.chains.base.id, 8453);
  assert.equal(cfg.chains.base.id, app.chains.base.id);
  const handlers = new Map(ponder.fns.map(({ name, fn }) => [name, fn]));
  assert.equal(handlers.size, 8);
  const byAddress = new Map();
  for (const [name, decl] of Object.entries(cfg.contracts)) {
    const src = app.contracts[name];
    for (const field of ["chain", "address", "startBlock", "endBlock"]) assert.equal(src[field], decl[field]);
    const events = src.abi.filter((entry) => entry.type === "event" && handlers.has(name + ":" + entry.name));
    const read = name === "BasePaint" ? "epochDuration" : "strengths";
    assert.deepEqual(decl.abi, src.abi.filter((entry) => events.includes(entry) || (entry.type === "function" && entry.name === read)));
    byAddress.set(src.address.toLowerCase(), { name, abi: events, topics: new Set(events.map((e) => toEventSelector(e))) });
  }
  const calls = createHash("sha256");
  let reads = 0, blocks = 0, logs = 0, previous = 0;
  const callbackCounts = {};
  const tables = await referenceTables("basepaint-history", cfg.ordering, schemaExports, async (db) => {
    const context = { db, contracts: app.contracts, chain: { name: "base", id: base.id } };
    await handlers.get("BasePaint:setup")({ context });
    const source = createInterface({ input: fs.createReadStream(path.join(here, "blocks.ndjson.gz")).pipe(createGunzip()), crlfDelay: Infinity });
    for await (const line of source) {
      const b = JSON.parse(line);
      assert.ok(b.number > previous && b.number >= cfg.contracts.BasePaint.startBlock && b.number <= cfg.contracts.BasePaint.endBlock);
      previous = b.number;
      blocks++;
      const number = BigInt(b.number), timestamp = BigInt(b.timestamp);
      const used = new Set();
      const client = b.calls.length && createPublicClient({ chain: base, transport: custom({ request: async ({ method, params }) => {
        assert.equal(method, "eth_call");
        assert.equal(params[1], "0x" + number.toString(16));
        const call = b.calls.find((c) => c.to === params[0].to.toLowerCase() && c.data === params[0].data);
        assert.ok(call, "unexpected block-scoped eth_call at " + b.number);
        used.add(call);
        return call.result;
      } }, { retryCount: 0 }) });
      context.client = { readContract: (options) => client.readContract({ ...options, blockNumber: number }) };
      for (const log of b.logs) {
        logs++;
        const decl = byAddress.get(log.address.toLowerCase());
        assert.ok(decl);
        if (!decl.topics.has(log.topics[0])) continue;
        const { args, eventName } = decodeEventLog({ abi: decl.abi, data: log.data, topics: log.topics, strict: true });
        const name = decl.name + ":" + eventName;
        const id = encodeCheckpoint({ chainId: base.id, blockNumber: number, blockTimestamp: timestamp,
          transactionIndex: BigInt(log.transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) });
        await handlers.get(name)({ event: { args, id, block: { number, timestamp }, transaction: { hash: log.transactionHash } }, context });
        calls.update([id, name, log.transactionHash].join("\t") + "\n");
        callbackCounts[name] = (callbackCounts[name] ?? 0) + 1;
      }
      assert.equal(used.size, b.calls.length);
      reads += used.size;
    }
  }, async (client) => {
    const result = {};
    for (const table of json("schema.json").tables) {
      const { fields } = await client.query("SELECT * FROM " + quote(table.name) + " LIMIT 0");
      const columns = table.columns.map((c) => c.name);
      assert.deepEqual(fields.map((f) => f.name).sort(), [...columns].sort());
      const keys = table.primaryKey ?? table.columns.filter((c) => c.primary).map((c) => c.name);
      const primary = await client.query(
        "SELECT a.attname FROM pg_index i CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY k(num, pos) " +
        "JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.num " +
        "WHERE i.indrelid = $1::regclass AND i.indisprimary AND k.pos <= i.indnkeyatts ORDER BY k.pos",
        [quote(table.name)],
      );
      assert.deepEqual(primary.rows.map((r) => r.attname), keys);
      const projected = columns.map((c) => quote(c) + "::text").join(", ");
      const order = keys.map((c) => quote(c) + '::text COLLATE "C"').join(", ");
      const sql = "SELECT count(*)::text AS count, encode(sha256(convert_to(coalesce(string_agg(json_build_array(" +
        projected + ")::text, chr(10) ORDER BY " + order + "), ''), 'UTF8')), 'hex') AS sha256 FROM " + quote(table.name);
      result[table.name] = (await client.query(sql)).rows[0];
    }
    return result;
  });
  assert.equal(blocks, 62641);
  assert.equal(logs, 98495);
  assert.equal(reads, 2789);
  const result = { blocks, logs, reads, callbackCounts, callbackSHA256: calls.digest("hex"), tables };
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(path.join(here, "reference.json"), JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, json("reference.json"));
});
