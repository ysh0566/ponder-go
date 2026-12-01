import { buildPre } from "@/build/pre.js";
import { context, setupCommon } from "@/_test/setup.js";
import { createPool, createReadonlyPool } from "@/utils/pg.js";

for (const role of ["writer", "reader"]) {
  for (const maxUses of [0, 1, 2]) {
    test(role + " maxUses=" + maxUses + " counts returns", async () => {
      const url = new URL(process.env.PONDER_TEST_POSTGRES);
      if (url.hostname !== "127.0.0.1" || url.pathname !== "/ponder_test") {
        throw Error("use a disposable loopback ponder_test database");
      }
      setupCommon();
      const { options, logger } = context.common;
      const { databaseConfig } = buildPre({
        config: { database: { kind: "postgres", connectionString: url.toString(), poolConfig: { maxUses, min: 1 } } },
        options, logger,
      });
      const pool = role === "writer" ? createPool(databaseConfig.poolConfig, logger)
        : createReadonlyPool(databaseConfig.poolConfig, logger, "public");
      try {
        let previous;
        for (let checkout = 0; checkout < 5; checkout++) {
          const client = await pool.connect();
          try {
            await client.query("BEGIN");
            const { rows: [{ pid }] } = await client.query("SELECT pg_backend_pid() AS pid");
            const { rows: [again] } = await client.query("SELECT pg_backend_pid() AS pid");
            await client.query("COMMIT");
            expect(again.pid).toBe(pid);
            if (checkout > 0) {
              expect(pid !== previous).toBe(maxUses > 0 && checkout % maxUses === 0);
            }
            previous = pid;
          } finally { client.release(); }
        }
      } finally { await pool.end(); }
    });
  }
}
