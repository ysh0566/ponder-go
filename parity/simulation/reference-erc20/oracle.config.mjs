import { execFileSync } from "node:child_process";
import path from "node:path";
import { createRequire } from "node:module";
import { oracleConfig } from "../oracle-config.mjs";

const config = await oracleConfig("reference-erc20", import.meta.dirname);
config.test.include.push("log-pages.test.mjs", "block-reads.test.mjs");
const root = path.resolve(process.env.PONDER_UPSTREAM);
execFileSync("git", ["-C", root, "diff", "--quiet", "HEAD", "--", "simulation-test/src", "simulation-test/README.md", "simulation-test/schema.ts"]);
const deps = createRequire(path.join(root, "simulation-test/package.json"));
const core = createRequire(path.join(root, "packages/core/package.json"));
// The original simulator resolves these three core modules through its own tsconfig.
config.resolve.alias.unshift(
  { find: /^drizzle-orm$/, replacement: core.resolve("drizzle-orm") },
  { find: /^drizzle-orm\/pg-core$/, replacement: core.resolve("drizzle-orm/pg-core") },
  { find: /^seedrandom$/, replacement: deps.resolve("seedrandom") },
  { find: /^viem$/, replacement: deps.resolve("viem") },
  { find: "@erc20-rpc-sim", replacement: path.join(root, "simulation-test/src/rpc-sim.ts") },
  { find: /^@ponder\/(sync-realtime\/bloom|utils\/queue|utils\/promiseWithResolvers)\.js$/,
    replacement: path.join(root, "packages/core/src/$1.ts") },
);
export default config;
