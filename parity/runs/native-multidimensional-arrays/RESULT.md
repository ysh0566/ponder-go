# Multidimensional arrays in Go indexers

Ponder 0.18.2 at `17c6d5ba` built the following table from `p.integer().array().array()`. On PostgreSQL 14.24 the returned row contained `[[1,2],[3,4]]` and the dimension count was 2. The Go parent revision `9a87c63d` accepted `integer[]` but rejected `integer[][]` during schema validation. [Upstream schema builder](https://github.com/ponder-sh/ponder/blob/17c6d5ba0648c1a29bcb74c7d4c56733a4ec5334/packages/core/src/build/schema.ts) · [Go declaration and callback](../../../docs/USAGE.md#读写多维数组)

```sql
CREATE TABLE "reading" ("id" integer PRIMARY KEY NOT NULL, "samples" integer[][]);
INSERT INTO reading(id,samples) VALUES (1,ARRAY[[1,2],[3,4]])
RETURNING samples, array_ndims(samples);
```

The Go tests use the same matrix on PostgreSQL and PGlite. They compare direct and handler defaults, update and undo a row, reopen the deployment, and reject a write with unequal subarray lengths. They also check a three-dimensional enum, byte and timestamp defaults, exact integers beyond the JSON floating-point range, quoted text, SQL NULL elements and a matrix primary key. The generated model test reads the saved matrix after the caller changes its input. The GraphQL query returns nested lists and filters by scalar membership, including for an array of PostgreSQL points. [Store and key checks](../../../store/multidimensional_arrays_test.go) · [Generated callback model](../../../orm/container_models_test.go) · [Query checks](../../../graphql/native_column_types_test.go)

```sh
go test -p 1 -count=1 ./schema
go test -p 1 -count=1 -run '^(TestMultidimensionalArrays|TestMatrixPrimaryKey|TestArrayColumnDefaults|TestUpstreamCopyText|TestCopyTimestampPrecision)$' ./store
go test -p 1 -count=1 -run '^(TestGeneratedContainerModels|TestGenerateModels|TestMatrixCodegen)$' ./orm
go test -p 1 -count=1 -run '^(TestMultidimensionalArrayQuery|TestGeometricColumns)$' ./graphql
```

All four focused commands passed in ordinary and race mode with Go 1.25.11, PostgreSQL 14.24 and PGlite 0.2.13. The race runs add `-race` to each command. All packages compiled with `go test -p 1 -run '^$' ./...`, and `go vet -p 1 ./...` passed. A prior compilation was interrupted by workspace memory pressure. Whole-module ordinary and race execution is tracked separately.
