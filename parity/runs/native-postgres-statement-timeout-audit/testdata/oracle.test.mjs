import { buildPre } from "@/build/pre.js";
import { createPool, createReadonlyPool } from "@/utils/pg.js";
import { context, setupCommon } from "@/_test/setup.js";

test("session timeouts on project writer and reader pools", async () => {
  setupCommon();
  const connectionString = process.env.PONDER_TEST_POSTGRES;
  const url = new URL(connectionString);
  if (url.hostname !== "127.0.0.1" || url.pathname !== "/ponder_test") {
    throw Error("a dedicated loopback ponder_test database is required");
  }

  const { options, logger } = context.common;
  for (const role of ["writer", "reader"]) {
    for (const configured of [false, true]) {
      const poolConfig = configured
        ? { statement_timeout: 75, connectionTimeoutMillis: 1000 }
        : {};
      const { databaseConfig } = buildPre({
        config: { database: { kind: "postgres", connectionString, poolConfig } },
        options,
        logger,
      });
      const pool = role === "writer"
        ? createPool(databaseConfig.poolConfig, logger)
        : createReadonlyPool(databaseConfig.poolConfig, logger, "public");
      try {
        const { rows: [settings] } = await pool.query(`
          SELECT current_setting('statement_timeout') AS statement,
                 current_setting('lock_timeout') AS lock,
                 current_setting('idle_in_transaction_session_timeout') AS idle
        `);
        const defaultTimeout = role === "writer" ? "2min" : "30s";
        expect(settings.statement).toBe(configured ? "75ms" : defaultTimeout);
        expect(settings.lock).toBe(role === "reader" ? "500ms" : "0");
        expect(settings.idle).toBe(role === "writer" ? "1h" : "0");
        if (configured) {
          await expect(pool.query("SELECT pg_sleep(0.25)")).rejects.toMatchObject({ code: "57014" });
        } else {
          await pool.query("SELECT pg_sleep(0.25)");
        }
      } finally {
        await pool.end();
      }
    }
  }
});
