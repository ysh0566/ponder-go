import { readFileSync } from "node:fs";
import { context, setupCommon } from "@/_test/setup.js";
import { buildPre } from "@/build/pre.js";
import { createPool } from "@/utils/pg.js";

test("project URL and inline client certificates reach the PostgreSQL driver", async () => {
  setupCommon();
  const config = JSON.parse(readFileSync(process.env.PONDER_TLS_PROJECT, "utf8"));
  const { databaseConfig } = buildPre({ config, options: context.common.options, logger: context.common.logger });
  expect(databaseConfig.poolConfig.connectionTimeoutMillis).toBe(1200);
  const pool = createPool({ ...databaseConfig.poolConfig, max: 1 }, context.common.logger);
  try {
    const { rows } = await pool.query("SELECT ssl, client_dn FROM pg_stat_ssl WHERE pid=pg_backend_pid()");
    expect(rows[0].ssl).toBe(true);
    expect(rows[0].client_dn).toContain("CN=project_user");
    const held = await pool.connect();
    try {
      await expect(pool.connect()).rejects.toThrow(/timeout/i);
      expect(pool.waitingCount).toBe(0);
    } finally {
      held.release();
    }
    expect((await pool.query("SELECT 1 AS n")).rows[0].n).toBe(1);
  } finally {
    await pool.end();
  }
});
