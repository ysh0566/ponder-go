# Partial indexes in Go indexers

A named B-tree index can declare a PostgreSQL predicate using `schema.Index.Where` or the `where` field in `schema.json`. Atomic stores create the index on open. A managed runtime creates it during activation after backfill. PostgreSQL checks the predicate when it creates the index. [Go usage](../../../docs/USAGE.md#只对部分行建立索引) · [Atomic and staged index creation](../../../store/store.go) · [Managed activation](../../../store/managed_finite_activation.go)

For a unique index on `reading(label) WHERE id > 10`, the pinned Ponder 0.18.2 schema builder on PostgreSQL 14.24 and the Go handler on PostgreSQL 14.24 and PGlite 0.2.13 agreed on these writes.

| Row IDs using the same label | Result |
| --- | --- |
| 2 and 3 | Both committed outside the predicate. |
| 11 | The first qualifying row committed. |
| 12 | The second qualifying row failed the unique constraint. |

The previous Go code rejected row 3. In the new Go regression, reverting row 11 removed its index entry and row 12 committed after reopening. A reader using a different predicate received a schema identity error. On both backends, a managed deployment built its partial unique index over existing rows, reopened and reactivated. Replacing the index with a different predicate after activation invalidated readiness. [Regression tests](../../../store/partial_index_test.go) · [Pinned upstream declarations and write checks](../native-schema-recheck/RESULT.md)

Use a disposable PostgreSQL database in `PONDER_TEST_POSTGRES`, an empty task directory in `PONDER_M44_TEST_ROOT` and the pinned PGlite driver. The focused checks used Go 1.25.11.

```sh
go test -p 1 -count=1 -run '^(TestPartialUniqueIndex|TestPartialIndexInvalidPredicate|TestManagedPartialIndex|TestManagedFiniteCatalogTamperFailsClosed|TestUpstreamDatabaseActions)$' ./store
go test -race -p 1 -count=1 -run '^(TestPartialUniqueIndex|TestPartialIndexInvalidPredicate|TestManagedPartialIndex|TestManagedFiniteCatalogTamperFailsClosed)$' ./store
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The initial managed PGlite runs lost engine processes to shared-host memory exhaustion. After freeing memory, both focused modes completed. Whole-module ordinary and race execution is tracked separately.
