# Fresh Go schema declaration audit

Ponder-Go `24adf3db` and the original Ponder 0.18.2 schema builder used the same PostgreSQL 14.24 test server. The Go checks also ran against a fresh in-memory PGlite 0.2.13. Each Go case decoded a new schema into `schema.Schema` and called `store.New(ctx, backend, model, namespace, schema.Multichain)`. All tables had an integer primary key `id`. The two Go engines agreed on the following outcomes.

| Declaration under test | Observed Go behavior |
| --- | --- |
| `{"name":"samples","type":"integer[]","default":[1,2]}` | Schema creation failed with `22P02` because the generated default was `'[1 2]'`. |
| `{"name":"samples","type":"integer[][]"}` | The column type failed validation. |
| `{"name":"duration","type":"interval","fields":"day to second","precision":3}` | The database catalog reported `interval(3)`. |
| `{"columns":["label"]}` | Validation required an index name. |
| `{"name":"reading_lower","columns":["lower(label)"]}` | Validation looked for a column named `lower(label)`. |
| `{"name":"reading_positive","columns":["label"],"unique":true,"where":"id > 10"}` | Go handler inserts with the same label at IDs 2 and 3 failed on the second insert. |
| Optional index settings on a text column named `label` | The index definition ended in `USING btree (label)` after supplying `method`, `where`, `descending` and `with` JSON properties. |

The original declarations included `p.integer().array().default([1,2])`, `p.interval({fields:"day to second",precision:3})`, an unnamed column index, `index("reading_lower").on(sql.raw("lower(label)"))`, an index configured with `.with({fillfactor:75})`, and a unique index on `label` restricted to `id > 10`. After creating the tables and indexes with the generated SQL, these checks ran inside a temporary schema and the transaction was rolled back.

```sql
INSERT INTO reading(id) VALUES (1) RETURNING samples;
INSERT INTO reading(id,label) VALUES (2,'same'),(3,'same') RETURNING id;
INSERT INTO reading(id,label) VALUES (11,'same');
INSERT INTO reading(id,label) VALUES (12,'same');
```

The first statement returned `{1,2}`. Rows 2, 3 and 11 were accepted. Row 12 raised a unique violation. The catalog contained `interval day to second(3)`, `reading_label_index`, `btree (lower(label))`, the partial unique predicate and `fillfactor='75'`. The original probe also requested `text_pattern_ops`. Its generated SQL omitted that operator class, so this comparison establishes only the storage parameter for that index.

The Go uniqueness probe submitted each row through `Store.Apply` and `Writer.Indexing().InsertOne`. Catalog results came from `format_type(atttypid,atttypmod)` and `pg_indexes.indexdef`. These checks cover new declarations and handler writes. [Support matrix](../../../docs/RUNTIME_SUPPORT.md#native-schema-declarations) · [Go schema validation](../../../schema/schema.go) · [Upstream schema builder](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/drizzle/kit/index.ts)
