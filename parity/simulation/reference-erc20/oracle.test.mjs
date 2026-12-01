import assert from "node:assert/strict";
import fs from "node:fs";
import { createHash } from "node:crypto";
import { createRequire } from "node:module";
import path from "node:path";
import { gzipSync, gunzipSync } from "node:zlib";
import { encodeCheckpoint, EVENT_TYPES } from "@/utils/checkpoint.js";
import { ponder } from "ponder:registry";
import * as schemaExports from "@app/ponder.schema.ts";
import "@app/src/index.ts";

import { referenceTables } from "../reference-database.mjs";

const here = import.meta.dirname;
const upstream = process.env.PONDER_UPSTREAM;
const req = createRequire(path.join(upstream, "simulation-test/package.json"));
const { decodeEventLog } = req("viem");
const seedrandom = req("seedrandom");
const seed = "75ae0bbb7a3614c3a5a6e2b889f6a03d805a68637cb18244394f8460ce297f5e";
const pick = (choices, tag) => choices[Math.floor(choices.length * seedrandom(seed + tag)())];

async function replayTables(mainnet, abi, ordering, through) {
  const times = new Map(mainnet.blocks.map((b) => [b.hash, BigInt(b.timestamp)]));
  const handlers = new Map(ponder.fns.map(({ name, fn }) => [name, fn]));
  return referenceTables("erc20-reference", ordering, schemaExports, async (db) => {
    for (const log of mainnet.logs) {
      if (Number(log.blockNumber) > through) continue;
      const { eventName, args } = decodeEventLog({ abi, topics: log.topics, data: log.data, strict: true });
      const blockTimestamp = times.get(log.blockHash);
      const id = encodeCheckpoint({ blockTimestamp, chainId: 1, blockNumber: BigInt(log.blockNumber),
        transactionIndex: BigInt(log.transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) });
      await handlers.get("ERC20:" + eventName)({ event: { args, id, block: { timestamp: blockTimestamp } }, context: { db } });
    }
  }, async (client) => {
    const tables = {};
    const primaryKeys = { account: ["address"], allowance: ["owner", "spender"], transfer_event: ["id"], approval_event: ["id"] };
    for (const [name, keys] of Object.entries(primaryKeys)) {
      const order = keys.map((key) => key + ' COLLATE "C"').join(", ");
      tables[name] = (await client.query("SELECT * FROM public." + name + " ORDER BY " + order)).rows;
    }
    return tables;
  });
}

const sha = (text) => createHash("sha256").update(text).digest("hex");

async function snapshot(mainnet, abi, ordering, height) {
  const tables = await replayTables(mainnet, abi, ordering, height);
  return Object.fromEntries(Object.entries(tables).map(([name, rows]) => {
    const lines = rows.map((row) => JSON.stringify(row, Object.keys(row).sort())).sort();
    return [name, { rows: lines.length, sha256: sha(lines.join("\n")) }];
  }));
}

test("compare four reference-erc20 tables with the original indexing store", async () => {
  const cfg = JSON.parse(fs.readFileSync(path.join(here, "config.json")));
  process.env.ORDERING = pick(["multichain", "omnichain"], "ordering");
  const { default: appConfig } = await import("@app/ponder.config.ts");
  const source = appConfig.contracts.ERC20;
  const { chain, address, startBlock, endBlock } = cfg.contracts.ERC20;
  const range = { chain, address, startBlock, endBlock };
  assert.deepEqual(range, { chain: source.chain, address: source.address,
    startBlock: source.startBlock, endBlock: source.endBlock });
  assert.equal(cfg.chains.mainnet.id, appConfig.chains.mainnet.id);
  assert.equal(cfg.ordering, appConfig.ordering);
  assert.equal(cfg.chains.mainnet.reorgWindow, pick([0, 0, 50, 100, 250, 300], "unfinalized-blocks"));
  assert.equal(cfg.chains.mainnet.cacheRpcRequests, pick([true, false], "cache-rpc-requests"));
  const { mainnet } = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  // rpc-sim.ts uses the serialized request and a per-request nonce. Record
  // each numeric header's initial consecutive failures before its first success.
  const rate = pick([0, 0.02, 0.05], "rpc-error-rate");
  const failures = {};
  for (const header of mainnet.blocks) {
    const id = JSON.stringify({ method: "eth_getBlockByNumber", params: [header.number, true] });
    let nonce = 0;
    while (seedrandom(seed + id + nonce)() < rate) nonce++;
    if (nonce > 0) failures[header.number] = nonce;
  }
  const failureFile = path.join(here, "initial-block-errors.json");
  const tables = await replayTables(mainnet, source.abi, appConfig.ordering, endBlock);
  const file = path.join(here, "tables.json.gz");
  if (process.env.PONDER_WRITE_REFERENCE === "1") {
    fs.writeFileSync(file, gzipSync(JSON.stringify(tables), { level: 9 }));
    fs.writeFileSync(failureFile, JSON.stringify(failures, null, 2) + "\n");
  } else {
    assert.deepEqual(tables, JSON.parse(gunzipSync(fs.readFileSync(file))));
    assert.deepEqual(failures, JSON.parse(fs.readFileSync(failureFile)));
  }
  console.log(Object.fromEntries(Object.entries(tables).map(([name, rows]) => [name, rows.length])));
});

test("derive shallow forks and ERC-20 table snapshots from the published seed", async () => {
  const forkSeed = "fb0b04ef7e6c4675fdfea6e86ecce4e046dc7af754ec98c3150c717dd23b51f3";
  const choice = (options, tag) => options[Math.floor(seedrandom(forkSeed + tag)() * options.length)];
  const ordering = choice(["multichain", "omnichain"], "ordering");
  process.env.ORDERING = ordering;
  const { default: appConfig } = await import("@app/ponder.config.ts");
  assert.equal(appConfig.ordering, ordering);
  const { mainnet } = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const atBlock = Map.groupBy(mainnet.logs, (log) => log.blockNumber);
  const shutdown = choice([0, 0.001, 0.002], "realtime-shutdown-rate");
  const fastForward = choice([0, 0.25, 0.5, 0.75], "realtime-fast-forward-rate");
  const reorg = choice([0, 0.02, 0.05], "realtime-reorg-rate");
  const result = {
    seed: forkSeed, ordering,
    reorgWindow: choice([0, 0, 50, 100, 250, 300], "unfinalized-blocks"),
    cacheRpcRequests: choice([true, false], "cache-rpc-requests"), forks: [],
  };
  // rpc-sim.ts selects the shallow empty header with draws keyed by the next block.
  // Pick the first two such heights that would otherwise emit both application events.
  for (let i = 2; i < mainnet.blocks.length - 2 && result.forks.length < 2; i++) {
    const block = mainnet.blocks[i], next = mainnet.blocks[i + 1];
    const random = seedrandom(forkSeed + 1 + next.number);
    if (random() < shutdown || random() < fastForward) continue;
    const draw = random();
    if (draw < reorg / 2 || draw >= reorg) continue;
    const logs = atBlock.get(block.number) ?? [];
    if (new Set(logs.map((log) => log.topics[0])).size !== 2) continue;
    const height = Number(block.number);
    const ids = logs.map((log) => encodeCheckpoint({ blockTimestamp: BigInt(block.timestamp), chainId: 1,
      blockNumber: BigInt(height), transactionIndex: BigInt(log.transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) }));
    result.forks.push({ height, canonicalHash: block.hash,
      emptyHash: "0x" + sha(forkSeed + "_reorg_1_" + next.number + "_shallow"), ids,
      before: await snapshot(mainnet, appConfig.contracts.ERC20.abi, ordering, height - 1),
      canonical: await snapshot(mainnet, appConfig.contracts.ERC20.abi, ordering, height) });
  }
  assert.equal(result.forks.length, 2);
  const file = path.join(here, "live-forks.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") {
    fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  } else {
    assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
  }
});

test("derive a lower replacement head from the published deep reorg schedule", async () => {
  const forkSeed = "f6ed9fe614a4e988f7274f566a5a98d61028de8f1de5428b9398b0b195177438";
  const choice = (options, tag) => options[Math.floor(seedrandom(forkSeed + tag)() * options.length)];
  const ordering = choice(["multichain", "omnichain"], "ordering");
  process.env.ORDERING = ordering;
  const { default: app } = await import("@app/ponder.config.ts?deep-fork");
  assert.equal(app.ordering, ordering);
  assert.equal(app.chains.mainnet.reorgWindow, undefined);
  const { mainnet } = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const end = app.contracts.ERC20.endBlock;
  const unfinalizedBlocks = choice([0, 0, 50, 100, 250, 300], "unfinalized-blocks");
  const first = end - unfinalizedBlocks + 1;
  const get = (height) => mainnet.blocks[height - Number(mainnet.blocks[0].number)];
  const params = {
    ORDERING: ordering,
    REALTIME_SHUTDOWN_RATE: choice([0, 0.001, 0.002], "realtime-shutdown-rate"),
    REALTIME_FAST_FORWARD_RATE: choice([0, 0.25, 0.5, 0.75], "realtime-fast-forward-rate"),
    REALTIME_REORG_RATE: choice([0, 0.02, 0.05], "realtime-reorg-rate"),
    REALTIME_DEEP_REORG_RATE: choice([0, 0.01, 0.02], "realtime-deep-reorg-rate"),
    REALTIME_BLOCK_HAS_TRANSACTIONS: choice([true, false], "realtime-block-has-transactions"),
  };
  const publications = await referenceTables("erc20-fork-stream", ordering, schemaExports, async () => {}, async (client) => {
    await client.query('CREATE SCHEMA rpc_cache');
    await client.query('CREATE TABLE rpc_cache."eth_getBlock" (chain_id bigint NOT NULL, number bigint NOT NULL, hash text NOT NULL, body jsonb NOT NULL, PRIMARY KEY (chain_id, number))');
    const { drizzle } = req("drizzle-orm/node-postgres");
    // Replace the CLI entry point that normally starts the entire simulation.
    // The pinned generator, its block cache, seed draws and hash derivation execute here.
    vi.doMock(path.join(upstream, "simulation-test/src/index.ts"), () => ({
      DB: drizzle(client, { casing: "snake_case" }), SEED: forkSeed, SIM_PARAMS: params,
      restart: () => assert.fail("unexpected restart before the deep fork"),
    }));
    const { realtimeBlockEngine } = await import("@erc20-rpc-sim");
    const request = async ({ method, params }) => {
      assert.equal(method, "eth_getBlockByNumber");
      assert.equal(params[1], true);
      return get(Number(params[0]));
    };
    const engine = await realtimeBlockEngine(new Map([[1, { request, interval: [first, end] }]]));
    const heads = [];
    for await (const block of engine(1)) {
      const height = Number(block.number);
      heads.push({ height, hash: block.hash });
      // Stop at the first canonical publication following a lower noncanonical head.
      if (heads.length >= 3) {
        const [preceding, alternate, recovered] = heads.slice(-3);
        if (alternate.height < preceding.height && alternate.hash !== get(alternate.height).hash &&
            recovered.height > preceding.height && recovered.hash === get(recovered.height).hash) return heads;
      }
      assert.ok(heads.length <= end - first);
    }
    assert.fail("the simulator completed without publishing a deep fork and recovery");
  });
  const [previous, alternate, restored] = publications.slice(-3);
  assert.equal(alternate.height, first + 1);
  const ids = (through) => mainnet.logs.filter(log => Number(log.blockNumber) > first && Number(log.blockNumber) <= through)
    .map(log => encodeCheckpoint({ blockTimestamp: BigInt(get(Number(log.blockNumber)).timestamp), chainId: 1,
      blockNumber: BigInt(log.blockNumber), transactionIndex: BigInt(log.transactionIndex),
      eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) }));
  const snapshots = {};
  for (const height of [first, previous.height, restored.height]) {
    snapshots[height] = await snapshot(mainnet, app.contracts.ERC20.abi, ordering, height);
  }
  const result = { seed: forkSeed, ordering, unfinalizedBlocks, cacheRpcRequests: choice([true, false], "cache-rpc-requests"),
    ancestor: first, publications, previous, alternate, restored, canonicalReplacementHash: get(alternate.height).hash,
    previousIDs: ids(previous.height), restoredIDs: ids(restored.height), snapshots };
  const file = path.join(here, "deep-fork.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});

test("derive repeated RPC failures and committed ERC-20 rows for a multichain restart", async () => {
  const seed = "f9ecd61178de5a6b2fcdee26f836dd23ed8ffd8b3d50f33f72ee62e84acf97ef";
  const choice = (options, tag) => options[Math.floor(seedrandom(seed + tag)() * options.length)];
  const ordering = choice(["multichain", "omnichain"], "ordering");
  process.env.ORDERING = ordering;
  const { default: app } = await import("@app/ponder.config.ts?repeated-rpc");
  assert.equal(app.ordering, ordering);
  const { mainnet } = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const start = 13_145_877, end = 13_145_975;
  const blocks = mainnet.blocks.filter((block) => Number(block.number) >= start && Number(block.number) <= end);
  assert.equal(blocks.length, end - start + 1);
  const headers = new Map(blocks.map((b) => [b.number, b]));
  const logs = mainnet.logs.filter((log) => headers.has(log.blockNumber));
  const failures = {};
  const appEntry = path.join(upstream, "simulation-test/src/index.ts");
  const errorRate = choice([0, 0.02, 0.05], "rpc-error-rate");
  await referenceTables("erc20-retry-rpc", ordering, schemaExports, async () => {}, async (client) => {
    await client.query('CREATE SCHEMA rpc_cache');
    await client.query('CREATE TABLE rpc_cache."eth_getBlock" (chain_id bigint NOT NULL, number bigint NOT NULL, hash text NOT NULL, body jsonb NOT NULL, PRIMARY KEY (chain_id, number))');
    const { drizzle } = req("drizzle-orm/node-postgres");
    vi.resetModules();
    vi.doMock(appEntry, () => ({
      DB: drizzle(client, { casing: "snake_case" }), SEED: seed, SIM_PARAMS: { RPC_ERROR_RATE: errorRate },
      APP: undefined, IS_REALTIME: true, restart: () => assert.fail("unexpected shutdown"),
    }));
    try {
      const { sim } = await import("@erc20-rpc-sim");
      const transport = sim(() => ({ request: async ({ params }) => headers.get(params[0]) }))({ chain: { id: 1 } });
      for (const block of blocks) {
        const body = { method: "eth_getBlockByNumber", params: [block.number, true] };
        let attempts = 0;
        for (;;) {
          try {
            const result = await transport.request(body);
            assert.equal(result.hash, block.hash);
            break;
          } catch (error) {
            if (!error.message.includes("Simulated error") || ++attempts > 10) throw error;
          }
        }
        if (attempts) failures[block.number] = attempts;
      }
    } finally {
      vi.doUnmock(appEntry);
      vi.resetModules();
    }
  });
  const failedBlock = blocks.find((b) => failures[b.number] === 2 && logs.filter((l) => l.blockNumber === b.number).length >= 4);
  assert.ok(failedBlock);
  const failedLogs = logs.filter((log) => log.blockNumber === failedBlock.number);
  const ids = failedLogs.map((log) => encodeCheckpoint({ blockTimestamp: BigInt(failedBlock.timestamp), chainId: 1,
    blockNumber: BigInt(failedBlock.number), transactionIndex: BigInt(log.transactionIndex), eventType: EVENT_TYPES.logs, eventIndex: BigInt(log.logIndex) }));
  // Inject the SQL fault in the third callback after the node has recovered.
  const committedLogs = logs.slice(0, logs.indexOf(failedLogs[2]));
  const abi = app.contracts.ERC20.abi;
  const result = {
    seed, ordering, start, end, failedHeight: Number(failedBlock.number), errorRate,
    reorgWindow: choice([0, 0, 50, 100, 250, 300], "unfinalized-blocks"),
    cacheRpcRequests: choice([true, false], "cache-rpc-requests"), failures, ids,
    beforeRestart: await snapshot({ blocks, logs: committedLogs }, abi, ordering, end),
    finished: await snapshot({ blocks, logs }, abi, ordering, end),
  };
  const file = path.join(here, "repeated-rpc.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});
