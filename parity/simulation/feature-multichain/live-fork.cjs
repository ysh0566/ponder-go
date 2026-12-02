// Select a seeded Base sibling where both peers have real deposits at its timestamp.
const assert = require("node:assert/strict");
const { createHash } = require("node:crypto");

function describeEvents(events) {
  const digest = createHash("sha256");
  const counts = {};
  for (const { chain, log } of events) {
    counts[chain] = (counts[chain] ?? 0) + 1;
    digest.update(chain + ":" + log.blockHash + ":" + log.logIndex + "\n");
  }
  return { counts, sha256: digest.digest("hex") };
}

function liveFork(archive, events, seedrandom) {
  const seed = "fb0b04ef7e6c4675fdfea6e86ecce4e046dc7af754ec98c3150c717dd23b51f3";
  const choice = (options, tag) => options[Math.floor(seedrandom(seed + tag)() * options.length)];
  const ordering = choice(["multichain", "omnichain"], "ordering");
  const reorgWindow = choice([0, 0, 50, 100, 250, 300], "unfinalized-blocks");
  const cacheRpcRequests = choice([true, false], "cache-rpc-requests");
  const shutdown = choice([0, 0.001, 0.002], "realtime-shutdown-rate");
  const fastForward = choice([0, 0.25, 0.5, 0.75], "realtime-fast-forward-rate");
  const reorg = choice([0, 0.02, 0.05], "realtime-reorg-rate");
  const blocks = archive.base.blocks;
  for (let i = 1; i < blocks.length - 1; i++) {
    const block = blocks[i], next = blocks[i + 1];
    const random = seedrandom(seed + 8453 + next.number);
    if (random() < shutdown || random() < fastForward) continue;
    const draw = random();
    if (draw < reorg / 2 || draw >= reorg) continue;
    const time = Number(block.timestamp);
    const tied = events.filter((e) => e.time === time);
    if (new Set(tied.map((e) => e.chain)).size !== 3) continue;
    const parentTime = Number(blocks[i - 1].timestamp);
    const cut = Number(archive.mainnet.blocks.find((b) => Number(b.timestamp) > time).timestamp);
    const canonical = events.filter((e) => e.time <= cut);
    const empty = events.filter((e) => e.time < time || (e.time === time && e.chain < 8453));
    const replay = empty.filter((e) => e.time > parentTime);
    const lastPeer = replay.at(-1);
    assert.equal(lastPeer.chain, 10);
    assert.equal(lastPeer.time, time);
    assert.ok(replay.slice(0, -1).every((e) => e.chain === 1));
    return {
      seed, ordering, reorgWindow, cacheRpcRequests, height: Number(block.number), time, cut,
      canonicalHash: block.hash, emptyHash: "0x" + createHash("sha256")
        .update(seed + "_reorg_8453_" + next.number + "_shallow").digest("hex"),
      canonical: describeEvents(canonical),
      emptyReplay: describeEvents(replay),
      restoredReplay: describeEvents(canonical.filter((e) => e.time > parentTime)),
      finish: describeEvents(events.filter((e) => e.time > cut)),
      emptyPrefixLength: empty.length, canonicalPrefixLength: canonical.length,
      interruptedPeer: {
        blockHash: lastPeer.log.blockHash, logIndex: lastPeer.log.logIndex,
        committed: describeEvents(replay.slice(0, -1)), resumed: describeEvents([lastPeer]),
      },
    };
  }
  assert.fail("expected a seeded shallow Base fork with deposits on both peers");
}

async function accountSnapshot(pg) {
  const { rows } = await pg.query('SELECT address,balance FROM pg_temp.account ORDER BY address COLLATE "C"');
  const digest = createHash("sha256");
  for (const { address, balance } of rows) digest.update(address + ":" + balance + "\n");
  return { rows: rows.length, sha256: digest.digest("hex") };
}

module.exports = { liveFork, accountSnapshot };
