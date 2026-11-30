import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { createRequire } from "node:module";
import path from "node:path";
import { context, setupCommon } from "@/_test/setup.js";
import { buildSchema } from "@/build/schema.js";
import { createDatabase } from "@/database/index.js";
import { createIndexingCache } from "@/indexing-store/cache.js";
import { createIndexingStore } from "@/indexing-store/index.js";

const { Client } = createRequire(path.join(process.env.PONDER_UPSTREAM, "packages/core/package.json"))("pg");

export async function referenceTables(appName, ordering, schemaExports, runHandlers, readTables) {
  const dbName = "ponder_go_reference_" + randomUUID().replaceAll("-", "");
  assert.ok(process.env.PONDER_TEST_POSTGRES, "set PONDER_TEST_POSTGRES to a test server with CREATEDB");
  const admin = new Client({ connectionString: process.env.PONDER_TEST_POSTGRES });
  const url = new URL(process.env.PONDER_TEST_POSTGRES);
  url.pathname = "/" + dbName;
  setupCommon();
  await admin.connect();
  let created = false;
  try {
    await admin.query('CREATE DATABASE "' + dbName + '"');
    created = true;
    const databaseConfig = { kind: "postgres", poolConfig: { connectionString: url.toString(), max: 10 } };
    const preBuild = { ordering, databaseConfig };
    const { statements } = buildSchema({ schema: schemaExports, preBuild });
    const schemaBuild = { schema: schemaExports, statements };
    const database = createDatabase({ common: context.common, namespace: { schema: "public" }, preBuild, schemaBuild });
    await database.migrate({ buildId: appName, chains: [], finalizedBlocks: [] });
    const cache = createIndexingCache({ common: context.common, schemaBuild, eventCount: {}, crashRecoveryCheckpoint: undefined });
    let retryError;
    const store = createIndexingStore({ common: context.common, schemaBuild, indexingCache: cache,
      indexingErrorHandler: {
        getRetryableError: () => retryError,
        setRetryableError: (error) => { retryError = error; },
        clearRetryableError: () => { retryError = undefined; },
      } });
    await database.userQB.transaction(async (tx) => {
      cache.qb = tx;
      store.qb = tx;
      await runHandlers(store.db);
      await cache.flush();
    });
    const client = new Client({ connectionString: url.toString() });
    await client.connect();
    try {
      return await readTables(client);
    } finally {
      await client.end();
    }
  } finally {
    try {
      try { await context.common.shutdown.kill(); } finally {
        if (created) await admin.query('DROP DATABASE "' + dbName + '" WITH (FORCE)');
      }
    } finally { await admin.end(); }
  }
}
