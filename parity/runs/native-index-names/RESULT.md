# Automatic index names in Go schemas

The pinned Ponder 0.18.2 schema builder derived names from the SQL table and column names in declaration order. The following indexes were created inside a disposable PostgreSQL 14.24 transaction. A duplicate composite key raised SQLSTATE `23505` and reported the generated unique index name. [Upstream name generation](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/drizzle/kit/index.ts#L877-L879)

| Columns of the `reading` table | Catalog name |
| --- | --- |
| `market_code`, declared with the property `marketCode` | `reading_market_code_index` |
| `observed_at_height, market_code`, unique | `reading_observed_at_height_market_code_index` |
| `market_transaction_contract_balance_snapshot, observed_at_height` | `reading_market_transaction_contract_balance_snapshot_observed_a` |

At Go revision `c047de4c`, the equivalent JSON model was rejected before table creation for having an empty index name. The Go checks create these indexes on PostgreSQL 14.24 and PGlite 0.2.13, inspect the database catalogs, reopen the deployment and check the unique constraint through handler writes. The schema validator checks for duplicate catalog names after 63-byte truncation and for collisions with a declared table, primary key or view. [Declarations](../../../schema/schema.go) · [Validation tests](../../../schema/index_names_test.go)

The lifecycle test creates the generated index, closes the owner and migrates again. The index is absent during recovery and can be built again. The separate-store writer activates two unnamed indexes, including an overlength composite name. After closing and reopening the owner, the test checks that recovery removed both indexes and activation rebuilt them. Readiness verifies the index catalogs on both openings. [Database tests](../../../store/index_names_test.go) · [Go usage](../../../docs/USAGE.md#自动命名数据库索引)

The focused checks use Go 1.25.11, the pinned PGlite driver, a disposable PostgreSQL instance and a fresh namespace for each fixture.

```sh
selection='^(TestAutomaticIndexNames|TestLifecycleAutomaticIndexName|TestManagedAutomaticIndexNames|TestPartialUniqueIndex|TestManagedPartialIndex|TestPartialIndexInvalidPredicate)$'
go test -p 1 -count=1 -run "$selection" ./store
go test -race -p 1 -count=1 -run "$selection" ./store
go test -p 1 -count=1 ./schema
go test -race -p 1 -count=1 ./schema
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The focused store and schema tests passed in ordinary and race mode. All packages compiled and `go vet` passed. Earlier concurrent runs lost test processes to host memory pressure. The successful runs used the same assertions and both databases, between batches of the ongoing whole-module regression.
