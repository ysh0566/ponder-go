import { createRequire } from "node:module";
import path from "node:path";
import { oracleConfig } from "../oracle-config.mjs";

const config = await oracleConfig("super-assessment", import.meta.dirname);
const require = createRequire(path.join(process.env.PONDER_UPSTREAM, "simulation-test/package.json"));
config.resolve.alias.push({ find: /^seedrandom$/, replacement: require.resolve("seedrandom") });
export default config;
