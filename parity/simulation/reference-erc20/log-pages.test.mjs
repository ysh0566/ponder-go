import assert from "node:assert/strict";
import fs from "node:fs";
import { createRequire } from "node:module";
import path from "node:path";
import { gunzipSync } from "node:zlib";
import { context } from "@/_test/setup.js";
import { eth_getLogsWithPagination } from "@/rpc/actions.js";
import { createRpc } from "@/rpc/index.js";
import * as schema from "@app/ponder.schema.ts";
import { referenceTables } from "../reference-database.mjs";

const root = process.env.PONDER_UPSTREAM;
const requireSim = createRequire(path.join(root, "simulation-test/package.json"));
const seedrandom = requireSim("seedrandom");
const { drizzle } = requireSim("drizzle-orm/node-postgres");
const here = import.meta.dirname;

test("paginate all ERC-20 logs under each published simulator seed", async () => {
  const { mainnet } = JSON.parse(gunzipSync(fs.readFileSync(path.join(here, "archive.json.gz"))));
  const archive = Map.groupBy(mainnet.logs, (log) => log.blockNumber);
  const readme = fs.readFileSync(path.join(root, "simulation-test/README.md"), "utf8");
  const seeds = readme.split("## Notable seeds")[1].trim().split(/\s+/);
  assert.equal(seeds.length, 8);
  assert.equal(new Set(seeds).size, seeds.length);
  const { address } = mainnet.logs[0];
  const topics = [...new Set(mainnet.logs.map((log) => log.topics[0]))].sort();
  const filter = { address, topics: [topics], fromBlock: mainnet.blocks[0].number, toBlock: mainnet.blocks.at(-1).number };
  // Fetch both events together, then query each selector with the same RPC client.
  const filters = [filter, ...topics.map((topic) => ({ ...filter, topics: [topic] }))];
  const results = [];
  await referenceTables("erc20-seed-pages", "multichain", schema, async () => {}, async (db) => {
    await db.query("CREATE SCHEMA rpc_cache");
    await db.query('CREATE TABLE rpc_cache."eth_getLogs" (chain_id bigint, block_number bigint, body jsonb NOT NULL, PRIMARY KEY (chain_id, block_number))');
    const entry = path.join(root, "simulation-test/src/index.ts");
    for (const seed of seeds) {
      assert.match(seed, /^[0-9a-f]{64}$/);
      const pick = (values, tag) => values[Math.floor(seedrandom(seed + tag)() * values.length)];
      const blockLimit = pick([100, 1000, 10000, Infinity], "eth-get-logs-block-limit");
      const responseLimit = pick([1000, 10000, Infinity], "eth-get-logs-response-limit");
      const rpcErrorRate = pick([0, 0.02, 0.05], "rpc-error-rate");
      const params = { ETH_GET_LOGS_BLOCK_LIMIT: blockLimit, ETH_GET_LOGS_RESPONSE_LIMIT: responseLimit, RPC_ERROR_RATE: rpcErrorRate };
      vi.resetModules();
      vi.doMock(entry, () => ({ SEED: seed, DB: drizzle(db, { casing: "snake_case" }), APP: undefined, IS_REALTIME: false, SIM_PARAMS: params, restart: () => assert.fail("unexpected simulator restart") }));
      try {
        const { sim } = await import("@erc20-rpc-sim");
        const transport = sim(() => ({ request: async ({ method, params: [query] }) => {
          assert.equal(method, "eth_getLogs");
          assert.equal(query.fromBlock, query.toBlock);
          return archive.get(query.fromBlock) ?? [];
        } }));
        const requests = [];
        const rpc = createRpc({ common: context.common, concurrency: 1, chain: {
          id: 1, name: "mainnet", viemChain: { id: 1 },
          rpc: (options) => {
            const backend = transport(options);
            return { ...backend, request: async (body) => {
              const { fromBlock, toBlock } = body.params[0];
              const attempt = { from: Number(fromBlock), to: Number(toBlock) };
              requests.push(attempt);
              try {
                return await backend.request(body);
              } catch (error) {
                const message = error.details ?? error.message;
                assert.match(message, /^(Simulated error|Max range: \d+|backend response too large)$/);
                attempt.error = message;
                throw error;
              }
            } };
          },
        } });
        const queries = [];
        for (const query of filters) {
          const first = requests.length;
          const rows = [], pages = [];
          for await (const page of eth_getLogsWithPagination(rpc, [query])) {
            pages.push({ from: page.fromBlock, to: page.toBlock });
            rows.push(...page.logs);
          }
          const expected = Array.isArray(query.topics[0]) ? mainnet.logs : mainnet.logs.filter((log) => log.topics[0] === query.topics[0]);
          assert.deepEqual(rows, expected);
          const attempts = requests.slice(first);
          assert.deepEqual(pages, attempts.filter((request) => !request.error));
          queries.push(attempts);
        }
        results.push({ seed, blockLimit: Number.isFinite(blockLimit) ? blockLimit : null,
          responseLimit: Number.isFinite(responseLimit) ? responseLimit : null, rpcErrorRate, queries });
      } finally {
        vi.doUnmock(entry);
        vi.resetModules();
      }
    }
  });
  const result = { filters, logCount: mainnet.logs.length, seeds: results };
  const file = path.join(here, "log-pages.json");
  if (process.env.PONDER_WRITE_REFERENCE === "1") fs.writeFileSync(file, JSON.stringify(result, null, 2) + "\n");
  else assert.deepEqual(result, JSON.parse(fs.readFileSync(file)));
});
