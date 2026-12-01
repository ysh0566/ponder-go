import { setTimeout as delay } from "node:timers/promises";
import { context, setupCommon } from "@/_test/setup.js";
import { buildPre } from "@/build/pre.js";
import { createPool } from "@/utils/pg.js";

test("project idle expiry frees pooled connections and preserves a checkout", async () => {
  setupCommon();
  const connectionString = process.env.PONDER_TEST_POSTGRES;
  if (!connectionString) throw new Error("task-owned PostgreSQL required");
  for (const configured of [100, 0, undefined]) {
    const poolConfig = configured === undefined ? {} : { idleTimeoutMillis: configured };
    const { databaseConfig } = buildPre({
      config: { database: { kind: "postgres", connectionString, poolConfig } },
      options: context.common.options,
      logger: context.common.logger,
    });
    const pool = createPool({ ...databaseConfig.poolConfig, max: 4 }, context.common.logger);
    try {
      expect(pool.options.idleTimeoutMillis).toBe(configured ?? 10000);
      const held = await pool.connect();
      try {
        const idle = await Promise.all([pool.connect(), pool.connect(), pool.connect()]);
        for (const client of idle) client.release();
        expect(pool.idleCount).toBe(3);
        if (configured === 0) {
          await delay(1500);
          expect(pool.idleCount).toBe(3);
        } else {
          await expect.poll(() => pool.totalCount, { timeout: 20000 }).toBe(1);
        }
        expect((await held.query("SELECT 1 AS n")).rows[0].n).toBe(1);
        expect((await pool.query("SELECT 1 AS n")).rows[0].n).toBe(1);
      } finally {
        held.release();
      }
    } finally {
      await pool.end();
    }
  }
});
