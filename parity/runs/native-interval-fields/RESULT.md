# Interval fields in Go indexers

`schema.Column.Fields` or the JSON key `fields` specifies the PostgreSQL interval field range. The Go schema supports the six individual fields, `year to month`, and the PostgreSQL ranges from day, hour or minute through a smaller time field. Fractional precision is available for the full interval type and for ranges ending in seconds. Both public table DDL builders use the same field validation. [Usage](../../../docs/USAGE.md#声明字符长度数值精度和时区) · [Schema implementation](../../../schema/column_type.go)

| Declaration | Input | Stored value |
| --- | --- | --- |
| `interval day to second(3)` | `2 days 04:05:06.1236` | `2 days 04:05:06.124` |
| `interval day` | `2 days 04:05:06` | `2 days` |
| `interval year to month[]` | One element containing `1 year 2 mons 3 days` | One element containing `1 year 2 mons` |

Both PostgreSQL 14.24 and PGlite 0.2.13 created these three catalog types. The Go handler wrote the values, updated them and reverted the update. After reopening, GraphQL checked the restored scalars and array membership. A comparison with `2 days 1 hour` still distinguishes it from the stored `2 days`. A negative control that applied the destination field range and precision to filter parameters lost the matching row.

The pinned Ponder 0.18.2 schema builder on PostgreSQL 14.24 produced the same scalar values for the day and day-to-second columns. Its scalar year-to-month declaration stored `1 year 2 mons`, and its hour-to-minute declaration stored `04:05:06` as `04:05:00`. The Go array case ran independently on both engines. [Handler and GraphQL checks](../../../graphql/native_column_types_test.go) · [Schema checks](../../../schema/schema_test.go)

The focused checks used Go 1.25.11, the pinned PGlite driver and a disposable `PONDER_TEST_POSTGRES` database.

```sh
go test -p 1 -count=1 ./schema ./graphql
go test -race -p 1 -count=1 ./schema ./graphql
go vet -p 1 ./...
go test -p 1 -run '^$' ./...
```

One earlier integration run lost a PGlite process to host memory pressure. The focused two-backend ordinary and race runs subsequently passed. Whole-module ordinary and race execution is tracked separately.
