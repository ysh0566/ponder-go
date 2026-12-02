import assert from "node:assert/strict";
import { createHash } from "node:crypto";

function callbacks(events) {
  const digest = createHash("sha256");
  for (const { id } of events) digest.update(id + "\n");
  return { count: events.length, sha256: digest.digest("hex") };
}

// Use original block times, logs and handler output for all three chains.
// Only the empty replacement for the Base block is synthesized.
export async function liveFork(capture, events, seedrandom, writeTables) {
  const seed = "uniswap-v4-pool-and-swaps-v1";
  const choose = (items, tag) => items[Math.floor(seedrandom(seed + tag)() * items.length)];
  const blocks = capture.base.blocks;
  const candidates = blocks.filter((b) => {
    const names = events.filter((e) => e.chain.id === 8453 && e.time === Number(b.timestamp))
      .map((e) => e.decoded.eventName);
    return names.includes("Initialize") && names.includes("Swap");
  });
  const sibling = choose(candidates, "fork");
  assert.ok(sibling, "need a Base block containing both handlers");
  const time = Number(sibling.timestamp);
  const parentTime = Number(blocks.find((b) => b.hash === sibling.parentHash).timestamp);
  const cut = time + choose([8, 10, 12], "canonical-suffix");
  const window = 24, start = time - 24, end = time + 24;
  const ranges = {};
  for (const [name, { blocks: headers }] of Object.entries(capture)) {
    const after = (t) => Number(headers.find((b) => Number(b.timestamp) > t).number);
    const through = (t) => Number(headers.findLast((b) => Number(b.timestamp) <= t).number);
    ranges[name] = {
      start: after(start - 1), end: through(end), finalHead: after(end + window),
      initialHead: name === "base" ? through(cut) : after(cut),
      initialProgress: through(cut), emptyProgress: through(time),
    };
  }
  const selected = events.filter((e) => e.time >= start && e.time <= end);
  const initial = selected.filter((e) => e.time <= cut);
  const empty = selected.filter((e) => e.time < time || (e.time === time && e.chain.id < 8453));
  const afterParent = (e) => e.time > parentTime;
  assert.ok(initial.length > empty.length && selected.length > initial.length);
  assert.equal(new Set(selected.map((e) => e.chain.id)).size, 3);
  assert.ok(initial.some((e) => e.time > time && e.chain.id !== 8453), "expect peer writes on displaced suffix");
  const restored = initial.filter(afterParent);
  const fork = {
    ranges, window, canonicalHash: sibling.hash,
    emptyHash: "0x" + createHash("sha256").update(seed + ":" + sibling.hash).digest("hex"),
    callbacks: { initial: callbacks(initial), empty: callbacks(empty.filter(afterParent)),
      restored: callbacks(restored), finish: callbacks(selected.filter((e) => e.time > cut)) },
    snapshots: { initial: await writeTables(initial), empty: await writeTables(empty), finish: await writeTables(selected) },
  };
  const swaps = restored.filter((e) => e.time === time && e.chain.id === 8453 && e.decoded.eventName === "Swap");
  const failed = swaps[1];
  assert.ok(failed, "need a second Swap in the restored Base block");
  const split = restored.indexOf(failed);
  const committed = restored.slice(0, split);
  assert.deepEqual(committed.map((e) => [e.chain.id, e.decoded.eventName]), [[8453, "Swap"], [8453, "Initialize"]]);
  const resumed = restored.slice(split);
  assert.equal(new Set(resumed.map((e) => e.chain.id)).size, 3);
  const interruption = {
    failed: failed.id, committed: committed.map((e) => e.id), resumed: callbacks(resumed),
    tables: await writeTables(initial.filter((e) => e.id < failed.id)),
  };
  return { fork, interruption };
}
