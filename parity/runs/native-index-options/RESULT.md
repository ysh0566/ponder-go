# Index methods, ordered keys, expressions and storage

The original Ponder 0.18.2 schema builder and PostgreSQL 14.24 produced these catalog entries in a fresh schema. The Go test declares the same three indexes on PostgreSQL and PGlite 0.2.13. The SQL table has an integer primary key `id`, a text `label` and an integer `amount`. [Upstream SQL generation](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/drizzle/kit/index.ts#L629-L681) · [Go declaration examples](../../../docs/USAGE.md#声明索引方法排序和表达式)

| Index | Catalog definition or observed behavior |
| --- | --- |
| `reading_hash` | `USING hash (label)` |
| `reading_amount_label_index` | `USING btree (amount DESC NULLS LAST, label NULLS FIRST)`, with fillfactor 75 and deduplication off |
| `reading_lower` | Unique B-tree on `lower(label)` where `id > 10`. Rows 1 and 11 accepted `ALPHA` and `alpha`. Row 12 with `ALPHA` violated the index. |

An additional upstream naming probe generated `reading__id_index` for an unnamed expression followed by a column named `id`. Go created the same name for a mixed expression and column index. On parent revision `3c61692a`, opening the new declaration failed validation because a structured key list could not supply index columns.

The Go handler checked the unique violation, reverted the block containing row 11, reopened the deployment and wrote row 12 successfully. The dual-store test activated and reopened all four indexes. Both checks compared the actual catalog definitions. Replacing `lower(label)` with `upper(label)` after activation caused readiness to reject the modified index. Restoring its definition recovered readiness. Changing fillfactor from 75 to 80 was also detected. Managed schema setup also takes an independent copy of each key list and storage map. [Store checks](../../../store/index_options_test.go) · [Schema validation](../../../schema/index_options_test.go) · [Activation verification](../../../store/managed_finite_activation.go)

The focused commands use Go 1.25.11, PostgreSQL 14.24 and the pinned PGlite driver. Both store selections and both schema runs passed. All Go packages compiled and vet passed. An earlier run lost its PGlite process to workspace memory pressure. Whole-module ordinary and race execution is tracked separately from the focused checks below.

```sh
selection='^(TestAdvancedIndexDefinitions|TestManagedAdvancedIndexes|TestIndexExpressionFragments|TestManagedAutomaticIndexNames|TestManagedPartialIndex|TestPartialIndexInvalidPredicate|TestManagedFiniteOptionsAndSchemaSnapshot)$'
go test -p 1 -count=1 -run "$selection" ./store
go test -race -p 1 -count=1 -run "$selection" ./store
go test -p 1 -count=1 ./schema
go test -race -p 1 -count=1 ./schema
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```
