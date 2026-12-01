# One-dimensional array defaults in Go indexers

On the parent revision `4f4e1301`, creating an `integer[]` column with the default `[1,2]` failed on PostgreSQL with SQLSTATE `22P02`. The default reached the engine as `[1 2]`. The fixed Ponder 0.18.2 schema builder created `integer[] DEFAULT '{1,2}'`. An insert with only the primary key returned the two integers. The same original run also returned the text array `["red","a,b","NULL"]`, the boolean array `[true,false]` and an empty array. [Upstream DDL generation](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/drizzle/kit/index.ts)

The upstream probe used `onchainTable` with `p.integer().array().default([1,2])`, `p.text().array().default(["red","a,b","NULL"])`, `p.boolean().array().default([true,false])` and `p.integer().array().default([])`. It executed the table DDL from `buildSchema` in a fresh schema and rolled back the transaction after this query.

```sql
INSERT INTO sample (id) VALUES (1) RETURNING samples, labels, flags, empty;
```

The Go test starts from a new namespace on PostgreSQL 14.24 and an independent PGlite 0.2.13 database. It declares defaults using Go arrays, slices and nullable elements, performs a SQL insert and an indexing-handler insert, then changes both rows and reverts the update. It reopens the deployment with the equivalent JSON schema and inserts a third row through the handler. The database compares every column of all three rows with the expected JSON. [Store test](../../../store/array_defaults_test.go) · [Declaration checks](../../../schema/array_default_test.go)

| Declaration | Observed value when omitted |
| --- | --- |
| Integers and booleans | `[1,2]`, `[0,255]` and `[true,false]` |
| Arbitrary-precision integers | `9007199254740993123456789` retained all digits |
| Text and enums | Text retained apostrophes, backslashes, quotes, braces, commas, empty strings and the literal word `NULL`. Both arrays retained SQL null elements. |
| Empty list and null default | SQL reported an empty list and a null column respectively |
| JSON, time, bytes, geometry and hex | A nested JSON object survived. The timestamp, nonempty and empty byte strings, point, and canonical hex values matched on each path. |

The focused store, schema, GraphQL and generated model checks passed in ordinary and race mode with Go 1.25.11 and a disposable `PONDER_TEST_POSTGRES` database. All packages compiled and `go vet` passed. An earlier ordinary run lost PGlite processes to host memory pressure. Whole-module ordinary and race execution is tracked separately.

```sh
selection='^(TestArrayColumnDefaults|TestDeclaredBigIntDefaults|TestUpstreamORMDefaults|TestUpstreamORMColumns|TestUpstreamCopyText|TestCopyTimestampPrecision|TestRowCopyTypedValues)$'
go test -p 1 -count=1 -run "$selection" ./store
go test -race -p 1 -count=1 -run "$selection" ./store
go test -p 1 -count=1 ./schema ./graphql
go test -race -p 1 -count=1 ./schema ./graphql
go test -p 1 -count=1 -run '^TestGeneratedContainerModels$' ./orm
go test -race -p 1 -count=1 -run '^TestGeneratedContainerModels$' ./orm
go test -p 1 -run '^$' ./...
go vet -p 1 ./...
```

## Remaining schema declarations

The public schema still rejects `integer[][]`, an unnamed index and an index with `lower(label)` as its column. Separate probes requested descending order and null placement, the hash index method, and `fillfactor=75`. In each case `pg_indexes.indexdef` reported `USING btree (label)` with default options. Conditional B-tree indexes, including partial unique indexes, have a separate passing comparison. [Current support matrix](../../../docs/RUNTIME_SUPPORT.md#native-schema-declarations) · [Partial index verification](../native-partial-indexes/RESULT.md)
