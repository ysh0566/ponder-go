# Native column length, precision and time zone

A new Go indexer can declare character length, fixed-precision decimals and fractional seconds on its business tables. Go model generation retains the existing field types, including strings for exact decimal values and `time.Time` for timestamps. The database enforces the declared constraints during normal handler writes. Reopening a deployment with changed precision fails its schema identity check. [Usage](../../../docs/USAGE.md#声明字符长度数值精度和时区) · [Definitions](../../../schema/column_type.go)

| Go declaration | Catalog entry verified on PostgreSQL 14.24 and PGlite 0.2.13 |
| --- | --- |
| `numeric`, precision 12, scale 4 | `numeric(12,4)` |
| `varchar`, length 4 | `character varying(4)` |
| `char[]`, length 3 | `character(3)[]` |
| `timestamp`, precision 3, with time zone | `timestamp(3) with time zone` |
| `time`, precision 0, with time zone | `time(0) with time zone` |

The Go handler inserts `12.34567` and reads `12.3457` after an update, a reorg and a reader reopen. GraphQL still compares the stored value against the unrounded `12.34569`. A timestamp written at `01:02:03.4567+02` can be found at the same instant after millisecond rounding. The database rejects oversize strings, oversize array elements and decimal overflow. The original release wrote the same numeric, varchar, timestamp and time values in PostgreSQL. Its schema builder quoted the character-array element type as `"char(3)"[]`, which PostgreSQL rejected. Go's character-array result is covered independently. [Database and GraphQL checks](../../../graphql/native_column_types_test.go) · [Schema validation](../../../schema/schema_test.go)

The parameter type retains the time zone and leaves length and precision to the destination. A control run that explicitly cast parameters to their destination's type modifiers accepted an overlength string and failed the regression. Managed deployments snapshot the option values. COPY text for an explicitly configured Go timestamp carries the fractional seconds to the destination before it rounds the value. [Writer](../../../store/row_sql.go) · [Managed snapshot](../../../store/managed_finite_test.go) · [COPY](../../../store/copy_text_upstream_test.go)

## Verification

Set `PONDER_TEST_POSTGRES` to a disposable test database with permission to create schemas, and install the pinned PGlite driver. The focused checks used Go 1.25.11.

```sh
go test -p 1 -count=1 ./schema ./graphql
go test -race -p 1 -count=1 ./schema ./graphql
go test -p 1 -count=1 -run '^(TestCopyTimestampPrecision|TestUpstreamCopyText|TestManagedFiniteOptionsAndSchemaSnapshot)$' ./store
go test -race -p 1 -count=1 -run '^(TestCopyTimestampPrecision|TestUpstreamCopyText|TestManagedFiniteOptionsAndSchemaSnapshot)$' ./store
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

The typed CLI generated and compiled the example schema. The first full GraphQL race run lost PGlite processes during shared-host memory exhaustion. The subsequent complete GraphQL race run passed. Whole-module ordinary and race regressions are tracked separately.
