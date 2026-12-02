import assert from "node:assert/strict";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gunzipSync } from "node:zlib";
import * as schema from "@app/ponder.schema.ts";
import { referenceTables } from "../reference-database.mjs";

const upstream = process.env.PONDER_UPSTREAM;
const requireSim = createRequire(path.join(upstream, "simulation-test/package.json"));
const seedrandom = requireSim("seedrandom");
const { drizzle } = requireSim("drizzle-orm/node-postgres");
const here = import.meta.dirname;

test("reread the same ERC-20 blocks with each published seed", async () => {
  const { mainnet } = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const { start, end } = JSON.parse(fs.readFileSync(path.join(here, "repeated-rpc.json")));
  const blocks = mainnet.blocks.filter(b => Number(b.number) >= start && Number(b.number) <= end);
  assert.equal(blocks.length, end - start + 1);
  const headers = new Map(blocks.map(b => [b.number, b]));
  const readme = fs.readFileSync(path.join(upstream, "simulation-test/README.md"), "utf8");
  const seeds = readme.split("## Notable seeds")[1].trim().split(/\s+/);
  assert.equal(seeds.length, 8);
  assert.equal(new Set(seeds).size, 8);
  const entry = path.join(upstream, "simulation-test/src/index.ts");
  const results = [];
  await referenceTables("erc20-block-rereads", "multichain", schema, async () => {}, async db => {
    await db.query('CREATE SCHEMA rpc_cache');
    await db.query('CREATE TABLE rpc_cache."eth_getBlock" (chain_id bigint NOT NULL, number bigint NOT NULL, hash text NOT NULL, body jsonb NOT NULL, PRIMARY KEY (chain_id, number))');
    for (const seed of seeds) {
      assert.match(seed, /^[0-9a-f]{64}$/);
      const pick = (values, tag) => values[Math.floor(seedrandom(seed + tag)() * values.length)];
      const errorRate = pick([0, 0.02, 0.05], "rpc-error-rate");
      vi.resetModules();
      vi.doMock(entry, () => ({ SEED: seed, DB: drizzle(db, { casing: "snake_case" }),
        APP: undefined, IS_REALTIME: true, SIM_PARAMS: { RPC_ERROR_RATE: errorRate },
        restart: () => assert.fail("unexpected simulator shutdown") }));
      try {
        const { sim } = await import("@erc20-rpc-sim");
        const transport = sim(() => ({ request: async ({ method, params }) => {
          assert.equal(method, "eth_getBlockByNumber");
          assert.equal(params[1], true);
          assert(headers.has(params[0]));
          return headers.get(params[0]);
        } }))({ chain: { id: 1 } });
        const failures = [{}, {}];
        for (const round of failures) {
          for (const block of blocks) {
            const body = { method: "eth_getBlockByNumber", params: [block.number, true] };
            let errors = 0;
            for (;;) {
              try {
                const result = await transport.request(body);
                for (const field of ["number", "hash", "parentHash", "timestamp", "logsBloom"]) {
                  assert.equal(result[field], block[field]);
                }
                break;
              } catch (error) {
                if ((error.cause?.message ?? error.message) !== "Simulated error" || ++errors > 10) throw error;
              }
            }
            if (errors) round[block.number] = errors;
          }
        }
        results.push({ seed, ordering: pick(["multichain", "omnichain"], "ordering"),
          cacheRpcRequests: pick([true, false], "cache-rpc-requests"), errorRate, failures });
      } finally {
        vi.doUnmock(entry);
        vi.resetModules();
      }
    }
  });
  const result = { start, end, seeds: results };
  const file = path.join(here, "block-reads.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});
