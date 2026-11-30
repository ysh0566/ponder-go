// Derive the account events on the same branches used by the factory CALL fixture.
const assert = require("node:assert/strict");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const { createRequire } = require("node:module");
const path = require("node:path");

const fixture = JSON.parse(fs.readFileSync(path.join(__dirname, "factory-traces-17c6d5ba.json")));
const upstream = path.resolve(process.env.PONDER_UPSTREAM);
const git = (...args) => execFileSync("git", ["-C", upstream, ...args], { encoding: "utf8" }).trim();
assert.equal(fixture.source_commit, "17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334");
assert.equal(git("rev-parse", "HEAD"), fixture.source_commit);
git("diff", "--quiet", "HEAD", "--", "packages/core/src");
const core = path.join(upstream, "packages/core");
process.env.TSX_TSCONFIG_PATH = path.join(core, "tsconfig.json");
const req = createRequire(path.join(core, "package.json"));
req("tsx/cjs");
const { buildEvents, syncBlockToInternal, syncTransactionToInternal, syncTransactionReceiptToInternal } = req("./src/runtime/events.ts");

const accounts = [];
for (const branch of ["old", "fresh"]) {
  const suffix = branch === "old" ? "Old" : "Fresh";
  for (const chainId of [1, 2]) {
    const children = new Map();
    const factory = { id: "Wallet", type: "log" };
    const filter = { type: "transaction", chainId, fromBlock: 1, toBlock: 4,
      toAddress: factory, hasTransactionReceipt: true };
    for (const block of fixture[branch].slice(1)) {
      const height = Number(block.number);
      for (const log of fixture["factoryLogs" + suffix][height]) {
        children.set("0x" + log.topics[1].slice(-40), height);
      }
      const events = buildEvents({
        chainId, childAddresses: new Map([[factory.id, children]]), eventCallbacks: [{ filter }],
        blocks: [syncBlockToInternal({ block })], logs: [], traces: [],
        transactions: block.transactions.map(transaction => syncTransactionToInternal({ transaction })),
        transactionReceipts: fixture["receipts" + suffix][height].map(transactionReceipt => syncTransactionReceiptToInternal({ transactionReceipt })),
      });
      for (const { transaction, transactionReceipt, checkpoint } of events) {
        assert.equal(transactionReceipt.status, "success");
        accounts.push({ branch, chainId, height, checkpoint, tx: transaction.hash, to: transaction.to });
      }
    }
  }
}
const file = path.join(__dirname, "mixed-account-events.json");
if (process.argv.includes("--write")) fs.writeFileSync(file, JSON.stringify(accounts, null, 2) + "\n");
else assert.deepEqual(accounts, JSON.parse(fs.readFileSync(file)));
console.log("Verified factory account transactions:", accounts.length);
