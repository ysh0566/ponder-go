import { buildPre } from "@/build/pre.js";
import { context, setupCommon } from "@/_test/setup.js";
import { buildSchema } from "@/build/schema.js";
import { createDatabase } from "@/database/index.js";

for (const role of ["writer", "reader"]) {
  test(role + " session options and connection reuse", async () => {
    const url = new URL(process.env.PONDER_TEST_POSTGRES);
    if (url.hostname !== "127.0.0.1" || url.pathname !== "/ponder_test") {
      throw Error("use a disposable loopback ponder_test database");
    }
    setupCommon();
    const command = role === "writer" ? "start" : "serve";
    const common = { ...context.common, options: { ...context.common.options, command } };
    const preBuild = buildPre({
      config: { database: { kind: "postgres", connectionString: url.toString(),
        poolConfig: { maxUses: 1, application_name: "ponder_audit" } } },
      options: common.options, logger: common.logger,
    });
    const { statements } = buildSchema({ schema: {}, preBuild });
    const { driver } = createDatabase({
      common, namespace: { schema: "pool_audit" }, preBuild, schemaBuild: { schema: {}, statements },
    });
    const pool = role === "writer" ? driver.user : driver.readonly;
    try {
      if (role === "writer") {
        for (const [pool, name] of [[driver.admin, "pool_audit_internal"], [driver.sync, "ponder_sync"]]) {
          const { rows: [row] } = await pool.query("SELECT current_setting('application_name') AS app");
          expect(row.app).toBe(name);
        }
      }
      const results = [];
      for (let i = 0; i < 2; i++) {
        const { rows: [row] } = await pool.query(`SELECT pg_backend_pid() AS pid,
          current_setting('application_name') AS app, current_setting('lock_timeout') AS lock,
          current_setting('idle_in_transaction_session_timeout') AS idle,
          current_setting('synchronous_commit') AS sync, current_setting('work_mem') AS work_mem`);
        results.push(row);
        expect(row).toMatchObject({ app: role === "writer" ? "pool_audit_user" : "pool_audit_readonly",
          lock: role === "reader" ? "500ms" : "0",
          idle: role === "writer" ? "1h" : "0", sync: role === "writer" ? "off" : "on",
          work_mem: role === "reader" ? "512MB" : "4MB" });
      }
      expect(results[0].pid).toBeGreaterThan(0);
      expect(results[0].pid).not.toBe(results[1].pid);
    } finally {
      await Promise.all([driver.admin, driver.user, driver.readonly, driver.sync].map((p) => p.end()));
    }
  });
}
