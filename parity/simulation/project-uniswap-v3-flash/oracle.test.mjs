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
  const handler = ponder.fns.find(({ name }) => name === "UniswapV3Pool:Flash").fn;
  const client = { async readContract({ abi, address, functionName, cache }) {
    assert.equal(abi, source.abi);
    assert.equal(cache, "immutable");
    const index = ["token0", "token1"].indexOf(functionName);
    assert.ok(index >= 0);
    return decodeFunctionResult({ abi, functionName, data: capture.tokens[address.toLowerCase()][index] });
  } };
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
      const { args } = decodeEventLog({ abi: source.abi, ...log, strict: true });
      const id = encodeCheckpoint({ blockTimestamp: BigInt(capture.timestamps[log.blockHash]), chainId: capture.chainId,
        blockNumber: BigInt(log.blockNumber), transactionIndex: BigInt(log.transactionIndex),
        eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) });
      await handler({ event: { log, args, id }, context: { db, contracts: app.contracts, client } });
      digest.update([id, log.blockHash, log.transactionHash].join(" ") + "\n");
      events++;
    }
  }, async (db) => {
    const tables = {};
    for (const name of ["token_borrowed", "token_paid"]) {
      tables[name] = (await db.query('SELECT address, amount::text AS amount FROM public.' + name + ' ORDER BY address COLLATE "C"')).rows;
    }
    return tables;
  });
  assert.deepEqual([births.size, capture.candidates.length, events, tables.token_borrowed.length, tables.token_paid.length],
    [40, 322, 318, 37, 37]);
  const result = { events, digest: digest.digest("hex"), tables };
  const file = path.join(import.meta.dirname, "reference.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});
