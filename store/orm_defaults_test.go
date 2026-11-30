package store

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"reflect"
	"testing"

	"github.com/ysh0566/ponder-go/schema"
)

func TestDeclaredBigIntDefaults(t *testing.T) {
	const digits = "9007199254740993123456789"
	wide, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		t.Fatal("invalid expected integer")
	}
	for _, tc := range []struct {
		name, column string
		want         any
	}{
		{"decimal string", `{"type":"bigint","default":"` + digits + `"}`, wide},
		{"JSON number", `{"type":"bigint","default":` + digits + `}`, wide},
		{"array", `{"type":"bigint[]","default":[` + digits + `,"-1"]}`, []*big.Int{wide, big.NewInt(-1)}},
		{"int8 bigint mode", `{"type":"int8","mode":"bigint","default":9007199254740993}`, big.NewInt(9007199254740993)},
		{"null", `{"type":"bigint","default":null}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var column schema.Column
			if err := json.Unmarshal([]byte(tc.column), &column); err != nil {
				t.Fatal(err)
			}
			got, err := NormalizeColumn(column, Undefined, false)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v (%T), want %v (%T), err %v", got, got, tc.want, tc.want, err)
			}
			if _, err = driverJSON(column, got); err != nil {
				t.Fatal(err)
			}
		})
	}
	dynamic := schema.Column{Type: "bigint", DefaultFn: func() any { return digits }, OnUpdateFn: func() any { return 7 }}
	for update, want := range map[bool]*big.Int{false: wide, true: big.NewInt(7)} {
		got, err := NormalizeColumn(dynamic, Undefined, update)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("update=%t: got %v, want %v, err %v", update, got, want, err)
		}
	}
	if _, err := NormalizeColumn(schema.Column{Type: "bigint", Default: "invalid"}, Undefined, false); err == nil {
		t.Fatal("expected invalid bigint default error")
	}
}

func TestUpstreamORMDefaults(t *testing.T) {
	for _, dialect := range []string{"pglite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			for _, name := range []string{"default", "$default", "$onUpdateFn"} {
				t.Run(name, func(t *testing.T) {
					model := sourceAccountModel()
					column := &model.Tables[0].Columns[1]
					column.NotNull = false
					switch name {
					case "default":
						column.Type = "integer"
						column.Default = 0
					case "$default":
						column.DefaultFn = func() any { return big.NewInt(10) }
					case "$onUpdateFn":
						column.NotNull = true
						column.OnUpdateFn = func() any { return big.NewInt(10) }
					}
					sourceORMTransaction(t, dialect, model, false, func(ctx context.Context, db *IndexingStore) error {
						if _, e := db.InsertOne(ctx, "account", Row{"address": sourceZeroAddress}, Conflict{}); e != nil {
							return e
						}
						result, e := db.Find(ctx, "account", Row{"address": sourceZeroAddress})
						if e != nil {
							return e
						}
						want := any(big.NewInt(10))
						if name == "default" {
							want = int64(0)
						}
						expectSourceMatch(t, result, Row{"address": sourceZeroAddress, "balance": want})
						return nil
					})
				})
			}
		})
	}
}

func TestUpstreamORMFoundUpdate(t *testing.T) {
	for _, dialect := range []string{"pglite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			sourceORMTransaction(t, dialect, sourceAccountModel(), true, func(ctx context.Context, db *IndexingStore) error {
				key := Row{"address": sourceZeroAddress}
				if _, e := db.InsertOne(ctx, "account", Row{"address": sourceZeroAddress, "balance": big.NewInt(10)}, Conflict{}); e != nil {
					return e
				}
				row, e := db.Find(ctx, "account", key)
				if e != nil {
					return e
				}
				row["balance"] = big.NewInt(20)
				if _, e = db.Update(ctx, "account", key, row); e != nil {
					return e
				}
				row, e = db.Find(ctx, "account", key)
				if e != nil {
					return e
				}
				expectSourceMatch(t, row, Row{"balance": big.NewInt(20)})
				if e = db.Cache.Flush(ctx); e != nil {
					return e
				}
				db.Cache.Clear()
				db.Cache.Invalidate()
				row, e = db.Find(ctx, "account", key)
				if e != nil {
					return e
				}
				expectSourceMatch(t, row, Row{"balance": big.NewInt(20)})
				return nil
			})
		})
	}
}

func TestUpstreamORMJSONBigInt(t *testing.T) {
	for _, dialect := range []string{"pglite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			model := schema.Schema{Tables: []schema.Table{{Name: "account", Columns: []schema.Column{{Name: "address", Type: "hex", Primary: true}, {Name: "metadata", Type: "json"}}}}}
			sourceORMTransaction(t, dialect, model, true, func(ctx context.Context, db *IndexingStore) error {
				_, e := db.InsertOne(ctx, "account", Row{"address": sourceZeroAddress, "metadata": map[string]any{"balance": big.NewInt(10)}}, Conflict{})
				var expected *BigIntSerializationError
				if !errors.As(e, &expected) {
					t.Fatalf("source toBeInstanceOf(BigIntSerializationError): %T %v", e, e)
				}
				return nil
			})
		})
	}
}
