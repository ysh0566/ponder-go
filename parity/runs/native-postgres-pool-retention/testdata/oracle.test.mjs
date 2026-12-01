import { setTimeout as delay } from "node:timers/promises";
import { context, setupCommon } from "@/_test/setup.js";
import { buildPre } from "@/build/pre.js";
import { createPool, createReadonlyPool } from "@/utils/pg.js";

async function withPool(role, fields, run) {
  setupCommon();
  const address = new URL(process.env.PONDER_TEST_POSTGRES);
  if (address.hostname !== "127.0.0.1" || address.pathname !== "/ponder_test") {
    throw Error("requires a disposable loopback ponder_test database");
  }
  const { logger, options } = context.common;
  const { databaseConfig } = buildPre({
    config: { database: { kind: "postgres", connectionString: address.toString(), poolConfig: fields } },
    options, logger,
  });
  const pool = role === "writer"
    ? createPool(databaseConfig.poolConfig, logger)
    : createReadonlyPool(databaseConfig.poolConfig, logger, "public");
  const held = new Set();
  async function take() {
    const client = await pool.connect();
    held.add(client);
    return client;
  }
  function release(client) {
    held.delete(client);
    client.release();
  }
  try {
    await run(pool, take, release);
  } finally {
    for (const client of held) client.release();
    await pool.end();
  }
}

for (const role of ["writer", "reader"]) {
  test(role + " idle threshold at release", () =>
    withPool(role, { min: 2, idleTimeoutMillis: 75 }, async (pool, take, release) => {
      await pool.query("SELECT 1");
      await delay(200);
      expect(pool.totalCount).toBe(1);
      const first = await take(), second = await take(), third = await take();
      release(third);
      await expect.poll(() => pool.totalCount).toBe(2);
      release(second);
      release(first);
      await delay(200);
      expect(pool.idleCount).toBe(2);
      const again = await take();
      expect(again.processID).toBe(first.processID);
      const batch = [again, await take(), await take()];
      for (const c of batch) release(c);
      await expect.poll(() => pool.totalCount).toBe(0);
    }));

  test(role + " lifetime preserves a transaction and retires its session", () =>
    withPool(role, { min: 2, idleTimeoutMillis: 60000, maxLifetimeSeconds: 0.25 }, async (pool, take, release) => {
      const tx = await take();
      await tx.query("BEGIN");
      release(await take());
      await expect.poll(() => pool.totalCount).toBe(1);
      expect((await tx.query("SELECT pg_backend_pid() AS pid")).rows[0].pid).toBe(tx.processID);
      await tx.query("COMMIT");
      release(tx);
      await expect.poll(() => pool.totalCount).toBe(0);
      expect((await take()).processID).not.toBe(tx.processID);
    }));
}
