import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gunzipSync } from "node:zlib";
import { buildEvents, decodeEvents } from "@/runtime/events.js";
import { blockToCheckpoint, encodeCheckpoint } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import "@app/src/index.ts";
import { referenceTables } from "../reference-database.mjs";

const here = import.meta.dirname;
const req = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
const { toEventSelector, toFunctionSelector } = req("viem");
const seedrandom = req("seedrandom");
const seed = "8d07d00f53fe5beaf19c06696ea4e00120112ef753404e576372fc1fe18f4d13";

function blockEvents(row, chain, callbacks) {
  const { number, timestamp } = row.header;
  const block = { ...row.header, number: BigInt(number), timestamp: BigInt(timestamp) };
  const transactions = new Map();
  for (const { transactionIndex, transactionHash } of [...row.logs, ...row.calls]) {
    const prev = transactions.get(transactionIndex);
    if (prev) assert.equal(prev.hash, transactionHash);
    transactions.set(transactionIndex, { hash: transactionHash, transactionIndex, blockNumber: number });
  }
  const raw = buildEvents({
    eventCallbacks: callbacks, blocks: [block], chainId: chain.id, childAddresses: new Map(),
    logs: row.logs.map(log => ({ ...log, blockNumber: number, blockHash: block.hash })),
    traces: row.calls.map(call => ({ ...call, blockNumber: number, type: "CALL" })),
    transactions: [...transactions.values()].sort((a, b) => a.transactionIndex - b.transactionIndex),
    transactionReceipts: [],
  });
  const events = decodeEvents({ logger: { debug: assert.fail } }, chain, callbacks, raw);
  assert.equal(events.length, row.logs.length + row.calls.length);
  return events;
}

async function reference(lengths, recordBlocks = false) {
  const options = ["multichain", "omnichain", "experimental_isolated"];
  process.env.ORDERING = options[Math.floor(options.length * seedrandom(seed + "ordering")())];
  const { default: app } = await import("@app/ponder.config.ts");
  const cfg = JSON.parse(fs.readFileSync(path.join(here, "config.json")));
  const source = app.contracts.weth9;
  assert.equal(app.ordering, cfg.ordering);
  assert.deepEqual(source.chain, cfg.contracts.weth9.chain);
  assert.deepEqual(source.abi, cfg.contracts.weth9.abi);
  assert.equal(source.includeCallTraces, cfg.contracts.weth9.includeCallTraces);
  const archive = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  assert.deepEqual(Object.keys(archive).sort(), Object.keys(app.chains).sort());
  const handlers = new Map(ponder.fns.map(({ name, fn }) => [name, fn]));
  const streams = {}, blockStreams = {}, liveStreams = {};
  let interrupted;
  const rows = await referenceTables("assessment", app.ordering, schemaExports, async db => {
    for (const [name, blocks] of Object.entries(archive)) {
      const chain = { name, ...app.chains[name] };
      const spec = source.chain[name];
      const address = spec.address.toLowerCase();
      const context = { db, chain, contracts: { weth9: { ...spec, address } } };
      assert.equal(chain.id, cfg.chains[name].id);
      assert.equal(blocks.length, spec.endBlock - spec.startBlock + 1);
      const common = { chainId: chain.id, fromBlock: spec.startBlock, toBlock: spec.endBlock };
      const callbacks = source.abi.map(abiItem => {
        const log = abiItem.type === "event";
        return { chain, type: "contract", abiItem, name: log ? "weth9:Transfer" : "weth9.transfer()",
          filter: log ? { ...common, type: "log", address, topic0: toEventSelector(abiItem) } :
            { ...common, type: "trace", toAddress: address, functionSelector: toFunctionSelector(abiItem), callType: "CALL" } };
      });
      await handlers.get("weth9:setup")({ context });
      const digest = createHash("sha256");
      const live = recordBlocks ? createHash("sha256") : undefined;
      let logs = 0, calls = 0, previous = "";
      const selected = blocks.slice(0, lengths?.[name] ?? blocks.length);
      for (const [i, row] of selected.entries()) {
        assert.equal(row.header.number, spec.startBlock + i);
        if (i > 0) assert.equal(row.header.parentHash, blocks[i - 1].header.hash);
        const blockDigest = recordBlocks ? createHash("sha256") : undefined;
        const events = blockEvents(row, chain, callbacks);
        let interruptAt = -1;
        if (recordBlocks && name === "optimism" && i === 1) {
          assert.ok(events.length > 2);
          interruptAt = 1 + Math.floor(seedrandom(seed + ":optimism-replay")() * (events.length - 2));
        }
        for (const [j, { event, eventCallback }] of events.entries()) {
          assert.ok(previous < event.id);
          previous = event.id;
          const location = event.log ? event.log.logIndex : JSON.stringify(event.trace.traceAddress);
          const identity = [eventCallback.name, event.id, event.transaction.hash, location].join("|") + "\n";
          digest.update(identity);
          blockDigest?.update(identity);
          if (i > 0) live?.update(identity);
          if (event.log) logs++; else calls++;
          await handlers.get(eventCallback.name)({ event, context });
          if (j === interruptAt) {
            const logs = events.slice(0, j + 1).filter(({ event }) => event.log).length;
            interrupted = { callback: eventCallback.name, eventID: event.id,
              stream: { logs, calls: j + 1 - logs, sha256: blockDigest.copy().digest("hex") } };
          }
        }
        if (blockDigest) {
          (blockStreams[name] ??= []).push({ logs: row.logs.length, calls: row.calls.length, sha256: blockDigest.digest("hex") });
        }
      }
      assert.ok(logs > 0 && calls > 0);
      streams[name] = { logs, calls, sha256: digest.digest("hex") };
      if (live) liveStreams[name] = { logs: logs - blocks[0].logs.length, calls: calls - blocks[0].calls.length, sha256: live.digest("hex") };
    }
  }, async client => (await client.query("SELECT * FROM public.state ORDER BY chain_id")).rows);
  // Preserve declaration order and pin finality to the end of the replayed window.
  const project = structuredClone(cfg);
  const heads = {};
  for (const [name, chain] of Object.entries(project.chains)) {
    Object.assign(chain, { rpc: "http://assessment.invalid/" + name, reorgWindow: 0, cacheRpcRequests: false });
    const range = project.contracts.weth9.chain[name];
    if (lengths) range.endBlock = range.startBlock + lengths[name] - 1;
    const { number, hash, parentHash, timestamp } = archive[name][range.endBlock - range.startBlock].header;
    const block = { number: "0x" + number.toString(16), timestamp: "0x" + timestamp.toString(16) };
    heads[chain.id] = recordBlocks
      ? { hash, parentHash, checkpoint: encodeCheckpoint(blockToCheckpoint(block, chain.id, "up")) }
      : { number, hash };
  }
  return { streams, rows, project, heads, ...(recordBlocks && { blockStreams, liveStreams, interrupted }) };
}

function checkFixture(fileName, result) {
  const file = path.join(here, fileName);
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
}

const first = { mainnet: 1, optimism: 1, base: 1 };
test.each(["reference.json", "reference-first-block.json"])("assessment callback streams and state %s", async fileName => {
  checkFixture(fileName, await reference(fileName === "reference-first-block.json" ? first : undefined));
});

test("assessment state and live Optimism transfer callbacks", async () => {
  const canonical = await reference({ ...first, optimism: 2 }, true);
  const final = await reference({ ...first, optimism: 3 }, true);
  final.project.chains.optimism.reorgWindow = 1;
  checkFixture("live-fork.json", {
    project: final.project,
    canonical: { rows: canonical.rows, streams: canonical.streams, heads: canonical.heads },
    siblingHash: "0x" + createHash("sha256").update("assessment-empty-v1:" + canonical.heads[10].hash).digest("hex"),
    finish: { rows: final.rows, heads: final.heads },
    restored: final.blockStreams.optimism[1],
    interrupted: final.interrupted,
    afterReopen: final.liveStreams,
  });
});
