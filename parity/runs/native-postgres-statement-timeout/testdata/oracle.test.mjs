import { context, setupCommon } from "@/_test/setup.js";
import { buildPre } from "@/build/pre.js";
import { createPool, createReadonlyPool } from "@/utils/pg.js";

const cases = [
  { name: "default", fields: {}, writer: "2min", reader: "30s" },
  { name: "explicit", fields: { statement_timeout: 75 }, timeout: "75ms", cancels: true },
  { name: "zero", fields: { statement_timeout: 0 }, timeout: "3s" },
  { name: "false", fields: { statement_timeout: false }, timeout: "3s" },
  { name: "URL wins", fields: { statement_timeout: 60000 }, urlTimeout: "75", timeout: "75ms", cancels: true },
  { name: "URL disables", fields: { statement_timeout: 75 }, urlTimeout: "0", timeout: "0" },
];

for (const role of ["writer", "reader"]) {
  for (const item of cases) {
    test(`${role} / ${item.name}`, async () => {
      setupCommon();
      const address = new URL(process.env.PONDER_TEST_POSTGRES);
      if (address.hostname !== "127.0.0.1" || address.pathname !== "/ponder_test") {
        throw Error("a dedicated loopback ponder_test database is required");
      }
      address.searchParams.set("options", "-c statement_timeout=3s");
      if (item.urlTimeout !== undefined) address.searchParams.set("statement_timeout", item.urlTimeout);
      const { options, logger } = context.common;
      const { databaseConfig } = buildPre({
        config: { database: { kind: "postgres", connectionString: address.toString(), poolConfig: item.fields } },
        options,
        logger,
      });
      const pool = role === "writer"
        ? createPool(databaseConfig.poolConfig, logger)
        : createReadonlyPool(databaseConfig.poolConfig, logger, "public");
      try {
        const { rows } = await pool.query("SHOW statement_timeout");
        expect(rows[0].statement_timeout).toBe(item.timeout ?? item[role]);
        const wait = pool.query("SELECT pg_sleep(0.25)");
        if (item.cancels) {
          await expect(wait).rejects.toMatchObject({ code: "57014" });
        } else {
          await wait;
        }
        expect((await pool.query("SELECT 1 AS n")).rows[0].n).toBe(1);
      } finally {
        await pool.end();
      }
    });
  }
}
