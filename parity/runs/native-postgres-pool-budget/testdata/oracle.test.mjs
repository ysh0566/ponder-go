import { context, setupCommon } from "@/_test/setup.js";
import { buildSchema } from "@/build/schema.js";
import { createDatabase } from "@/database/index.js";

for (const [command, max, limit] of [
  ["start", 14, 4], ["start", 32, 10], ["serve", 14, 12], ["serve", 32, 30],
]) {
  test(`${command} budget ${max} admits ${limit}`, async () => {
    const address = process.env.PONDER_TEST_POSTGRES;
    if (!address) throw new Error("explicit task PostgreSQL required");
    setupCommon();
    const common = { ...context.common, options: { ...context.common.options, command } };
    const preBuild = {
      ordering: "multichain",
      databaseConfig: { kind: "postgres", poolConfig: { max, connectionString: address } },
    };
    const { statements } = buildSchema({ schema: {}, preBuild });
    const { driver } = createDatabase({
      common, namespace: { schema: "pool_budget" }, preBuild,
      schemaBuild: { schema: {}, statements },
    });
    const held = [];
    try {
      const pool = command === "serve" ? driver.readonly : driver.user;
      expect(driver.admin.options.max).toBe(2);
      expect(pool.options.max).toBe(limit);
      for (let i = 0; i < limit; i++) held.push(await pool.connect());
      const waiter = pool.connect();
      expect(pool.waitingCount).toBe(1);
      held.pop().release();
      (await waiter).release();
      expect(pool.waitingCount).toBe(0);
    } finally {
      for (const client of held) client.release();
      await Promise.all([driver.admin, driver.user, driver.readonly, driver.sync].map(pool => pool.end()));
    }
  });
}
