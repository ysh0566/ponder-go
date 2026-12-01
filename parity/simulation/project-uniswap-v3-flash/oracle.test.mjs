import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gunzipSync } from "node:zlib";
import { encodeCheckpoint, EVENT_TYPES } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import "@app/src/index.ts";
import { referenceTables } from "../reference-database.mjs";

const require = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
const { decodeEventLog, decodeFunctionResult, getEventSelector } = require("viem");
const capture = JSON.parse(gunzipSync(fs.readFileSync(path.join(import.meta.dirname, "archive.json.gz"))));
const pos = (log) => [Number(log.blockNumber), Number(log.logIndex)];
const before = ([a, i], [b, j]) => a < b || (a === b && i < j);

function flashHandler(app) {
  const source = app.contracts.UniswapV3Pool;
  const handler = ponder.fns.find(({ name }) => name === "UniswapV3Pool:Flash").fn;
  const client = { async readContract({ abi, address, functionName, cache }) {
    assert.equal(abi, source.abi);
    assert.equal(cache, "immutable");
    const index = ["token0", "token1"].indexOf(functionName);
    assert.ok(index >= 0);
    return decodeFunctionResult({ abi, functionName, data: capture.tokens[address.toLowerCase()][index] });
  } };
  return async (db, log) => {
    const { args } = decodeEventLog({ abi: source.abi, ...log, strict: true });
    const id = encodeCheckpoint({ blockTimestamp: BigInt(capture.timestamps[log.blockHash]), chainId: capture.chainId,
      blockNumber: BigInt(log.blockNumber), transactionIndex: BigInt(log.transactionIndex),
      eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) });
    await handler({ event: { log, args, id }, context: { db, contracts: app.contracts, client } });
    return id;
  };
}

async function readFlashTables(db) {
  const tables = {};
  for (const name of ["token_borrowed", "token_paid"]) {
    tables[name] = (await db.query('SELECT address, amount::text AS amount FROM public.' + name + ' ORDER BY address COLLATE "C"')).rows;
  }
  return tables;
}

test("run the original Flash handler on every discovered pool event", async () => {
  process.env.ORDERING = "multichain";
  const { default: app } = await import("@app/ponder.config.ts");
  const source = app.contracts.UniswapV3Pool;
  const factory = source.address;
  assert.equal(app.chains[source.chain].id, capture.chainId);
  assert.deepEqual([factory.startBlock, factory.endBlock, source.startBlock, source.endBlock],
    [capture.factoryStart, capture.end, capture.start, capture.end]);
  const births = new Map();
  for (const [key, log] of Object.entries(capture.pools)) {
    assert.equal(log.address, factory.address.toLowerCase());
    assert.equal(log.removed, false);
    assert.ok(Number(log.blockNumber) >= factory.startBlock && Number(log.blockNumber) <= factory.endBlock);
    const { args } = decodeEventLog({ abi: [factory.event], ...log, strict: true });
    const child = args[factory.parameter].toLowerCase();
    assert.equal(child, key);
    births.set(child, pos(log));
  }
  const apply = flashHandler(app);
  const digest = createHash("sha256");
  let events = 0;
  const selector = getEventSelector(source.abi.find(({ name }) => name === "Flash"));
  const tables = await referenceTables("v3-flash-reference", app.ordering, schemaExports, async (db) => {
    let previous;
    for (const log of capture.candidates) {
      const position = pos(log);
      assert.ok(!previous || before(previous, position));
      previous = position;
      assert.equal(log.removed, false);
      assert.equal(log.topics[0], selector);
      assert.ok(position[0] >= source.startBlock && position[0] <= source.endBlock);
      const birth = births.get(log.address.toLowerCase());
      if (!birth || !before(birth, position)) continue;
      const id = await apply(db, log);
      digest.update([id, log.blockHash, log.transactionHash].join(" ") + "\n");
      events++;
    }
  }, readFlashTables);
  assert.deepEqual([births.size, capture.candidates.length, events, tables.token_borrowed.length, tables.token_paid.length],
    [40, 322, 318, 37, 37]);
  const result = { events, digest: digest.digest("hex"), tables };
  const file = path.join(import.meta.dirname, "reference.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});

test("compute the Flash tables at each branch of the live Anvil replay", async () => {
  process.env.ORDERING = "multichain";
  const { default: app } = await import("@app/ponder.config.ts");
  const apply = flashHandler(app);
  const seed = "uniswap-v3-flash-live-1";
  const rank = (value) => createHash("sha256").update(seed + "/" + value).digest("hex");
  const events = (pool) => capture.candidates.map((log, i) => ({ log, i }))
    .filter(({ log }) => log.address === pool && before(pos(capture.pools[pool]), pos(log)))
    .sort((a, b) => rank(a.i).localeCompare(rank(b.i)));
  const pools = Object.keys(capture.pools).filter(p => events(p).length >= 3)
    .sort((a, b) => rank(a).localeCompare(rank(b)));
  const a = pools[0];
  const b = pools.find(p => capture.tokens[p].filter(token => capture.tokens[a].includes(token)).length === 1);
  assert.ok(b);
  const [first, replacement] = events(a).slice(0, 2).map(x => x.i);
  const [orphan, beforeBirth, final] = events(b).slice(0, 3).map(x => x.i);
  const snapshots = {};
  for (const [name, indexes] of Object.entries({
    prefix: [first], displaced: [first, orphan], replacement: [first, replacement], final: [first, replacement, final],
  })) {
    snapshots[name] = await referenceTables("v3-flash-fork", app.ordering, schemaExports, async db => {
      for (const i of indexes) await apply(db, capture.candidates[i]);
    }, readFlashTables);
  }
  assert.equal(snapshots.displaced.token_paid.length, 3);
  assert.equal(snapshots.replacement.token_paid.length, 2);
  assert.notDeepEqual(snapshots.prefix, snapshots.replacement);
  assert.notDeepEqual(snapshots.displaced, snapshots.final);
  const faultHeight = 3 + (parseInt(rank("header").slice(0, 2), 16) % 2);
  const result = { seed, faultHeight, first, orphan, replacement, beforeBirth, final, snapshots };
  const file = path.join(import.meta.dirname, "live-fork.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});
