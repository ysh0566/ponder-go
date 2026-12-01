import { createRequire } from "node:module";
import path from "node:path";

const upstream = path.resolve(import.meta.dirname, "../../../../../ponder-upstream");
const core = path.join(upstream, "packages/core");
const requireCore = createRequire(path.join(core, "package.json"));
export default {
  root: import.meta.dirname,
  resolve: { alias: {
    "@": path.join(core, "src"),
    "@ponder/client": path.join(upstream, "packages/client/src"),
    "@ponder/utils": path.join(upstream, "packages/utils/src"),
    graphql: requireCore.resolve("graphql"),
  } },
  test: { include: ["oracle.test.mjs"], globals: true, maxWorkers: 1, testTimeout: 90000 },
};
