// Compare the checked-in transfers with the pinned callTracer adapter and event builder.
const assert = require("node:assert/strict");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const { createRequire } = require("node:module");
const path = require("node:path");

const fixture = JSON.parse(fs.readFileSync(path.join(__dirname, "factory-transfers-17c6d5ba.json")));
const upstream = path.resolve(process.env.PONDER_UPSTREAM);
const git = (...args) => execFileSync("git", ["-C", upstream, ...args], { encoding: "utf8" }).trim();
assert.equal(fixture.source_commit, "17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334");
assert.equal(git("rev-parse", "HEAD"), fixture.source_commit);
git("diff", "--quiet", "HEAD", "--", "packages/core/src");
const core = path.join(upstream, "packages/core");
process.env.TSX_TSCONFIG_PATH = path.join(core, "tsconfig.json");
const req = createRequire(path.join(core, "package.json"));
req("tsx/cjs");
const { debug_traceBlockByHash } = req("./src/rpc/actions.ts");
const { buildEvents, syncBlockToInternal, syncTransactionToInternal, syncTransactionReceiptToInternal, syncTraceToInternal } = req("./src/runtime/events.ts");

async function verify() {
  const factory = { type: "log", id: "Wallet" };
  let count = 0;
  for (const group of fixture.expectedTransfers) {
    const { branch, chainId, block: height } = group;
    const suffix = branch === "old" ? "Old" : "Fresh";
    const block = fixture[branch][height];
    const children = new Map();
    for (const logs of fixture["factoryLogs" + suffix].slice(0, height + 1)) {
      for (const log of logs) children.set("0x" + log.topics[1].slice(-40), Number(log.blockNumber));
    }
    const callbacks = ["to", "from"].map(direction => ({
      name: "transfer:" + direction,
      filter: { type: "transfer", chainId, fromBlock: 1, toBlock: 4,
        [direction + "Address"]: factory, hasTransactionReceipt: true },
    }));
    const traces = await debug_traceBlockByHash(
      { request: async () => structuredClone(fixture["traces" + suffix][height]) },
      [block.hash, { tracer: "callTracer" }],
    );
    const events = buildEvents({
      chainId, eventCallbacks: callbacks, childAddresses: new Map([[factory.id, children]]),
      blocks: [syncBlockToInternal({ block })], logs: [],
      transactions: block.transactions.map(transaction => syncTransactionToInternal({ transaction })),
      transactionReceipts: fixture["receipts" + suffix][height].map(transactionReceipt => syncTransactionReceiptToInternal({ transactionReceipt })),
      traces: traces.map(trace => syncTraceToInternal({
        trace, block, transaction: block.transactions.find(tx => tx.hash === trace.transactionHash),
      })),
    });
    const actual = events.map(({ trace, transaction, transactionReceipt, checkpoint, eventCallbackIndex }) => ({
      name: callbacks[eventCallbackIndex].name, transactionIndex: transaction.transactionIndex,
      transactionHash: transaction.hash, from: trace.from, to: trace.to, value: String(trace.value),
      type: trace.type, traceAddress: trace.traceAddress, checkpoint, receiptStatus: transactionReceipt.status,
    }));
    assert.deepEqual(actual, group.events);
    count += actual.length;
  }
  assert.equal(count, 48);
  console.log("Verified 48 transfer callbacks on the two chains and their branches.");
}

verify().catch(error => { console.error(error); process.exitCode = 1; });
