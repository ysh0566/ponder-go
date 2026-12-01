const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { createRequire } = require("node:module");
const path = require("node:path");

const upstream = createRequire(path.resolve("package.json"));
const { createPglite } = upstream("./src/utils/pglite.ts");
const workload = readFileSync(path.join(__dirname, "workload.sql"), "utf8");

async function run() {
  assert.equal(upstream("./package.json").dependencies["@electric-sql/pglite"], "0.2.13");
  const db = createPglite({ dataDir: "memory://" });
  try {
    await db.waitReady;
    await db.exec(`BEGIN;
      CREATE TEMPORARY TABLE timeout_probe(amount bigint) ON COMMIT DROP;
      INSERT INTO timeout_probe VALUES (7);
      SET LOCAL statement_timeout=0;
      SAVEPOINT before_work;`);
    for (const timeout of ["0", "25ms"]) {
      await db.exec(`SET LOCAL statement_timeout='${timeout}'`);
      const setting = await db.query("SELECT current_setting('statement_timeout') AS timeout");
      assert.deepEqual(setting.rows, [{ timeout }]);
      const start = performance.now();
      let outcome = "completed";
      try {
        const { rows } = await db.query(workload);
        assert.deepEqual(rows, [{ total: "4500001500000" }]);
      } catch (error) {
        if (timeout === "0" || error.code !== "57014") throw error;
        outcome = error.code;
      }
      const elapsed = Math.round(performance.now() - start);
      await db.exec("ROLLBACK TO SAVEPOINT before_work");
      const remaining = await db.query("SELECT amount::text AS total FROM timeout_probe");
      assert.deepEqual(remaining.rows, [{ total: "7" }]);
      console.log(JSON.stringify({ engine: "upstream-pglite", timeout, outcome,
        elapsed_ms: elapsed, row_after_rollback: "7" }));
    }
    await db.exec("COMMIT");
    assert.deepEqual((await db.query("SELECT 1::text AS usable")).rows, [{ usable: "1" }]);
  } finally {
    await db.close();
  }
}

run().catch((error) => { console.error(error); process.exitCode = 1; });
