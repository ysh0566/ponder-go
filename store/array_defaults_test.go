package store

import (
	"encoding/json"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
)

type arrayDefaultLabel struct{ Label string }

func (s *arrayDefaultLabel) MarshalJSON() ([]byte, error) { return json.Marshal(s.Label) }

func TestArrayColumnDefaults(t *testing.T) {
	const declaration = `{"enums":[{"name":"color","values":["red","blue"]}],"tables":[{"name":"sample","columns":[
		{"name":"id","type":"integer","primary":true},
		{"name":"samples","type":"integer[]","default":[1,2]},
		{"name":"labels","type":"text[]","default":["a,b","it's","x\\y","a\"b","NULL",null,"","{}"]},
		{"name":"wide","type":"bigint[]","default":[9007199254740993123456789]},
		{"name":"docs","type":"jsonb[]","default":[{"k":[1,2]},"hello",null]},
		{"name":"colors","type":"color[]","default":["red",null]},
		{"name":"empty","type":"integer[]","default":[]},
		{"name":"scores","type":"smallint[]","default":[0,255]},
		{"name":"flags","type":"boolean[]","default":[true,false]},
		{"name":"addresses","type":"hex[]","default":["0xA","0xBC"]},
		{"name":"absent","type":"integer[]","default":null},
		{"name":"stamps","type":"timestamp[]","default":["2026-01-02T03:04:05Z",null]},
		{"name":"blobs","type":"bytes[]","default":["AP8=","",null]},
		{"name":"locations","type":"point[]","default":[[1,2],null]}
	]}]}`
	const want = `{"samples":[1,2],"labels":["a,b","it's","x\\y","a\"b","NULL",null,"","{}"],
		"wide":[9007199254740993123456789],"docs":[{"k":[1,2]},"hello",null],"colors":["red",null],
		"empty":[],"scores":[0,255],"flags":[true,false],"addresses":["0x0a","0xbc"],"absent":null,"stamps":["2026-01-02T03:04:05",null],"blobs":["\\x00ff","\\x",null],
		"locations":["(1,2)",null]}`

	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := sourceBackend(t, ctx, dialect)
			var manifest schema.Schema
			if err := json.Unmarshal([]byte(declaration), &manifest); err != nil {
				t.Fatal(err)
			}
			model := manifest
			model.Tables = append([]schema.Table(nil), manifest.Tables...)
			model.Tables[0].Columns = append([]schema.Column(nil), manifest.Tables[0].Columns...)
			one, two := 1, 2
			stamp := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			wide, ok := new(big.Int).SetString("9007199254740993123456789", 10)
			if !ok {
				t.Fatal("invalid integer fixture")
			}
			for i := range model.Tables[0].Columns {
				c := &model.Tables[0].Columns[i]
				switch c.Name {
				case "samples":
					c.Default = [2]*int{&one, &two}
				case "docs":
					c.Default = []any{map[string]any{"k": []int{1, 2}}, &arrayDefaultLabel{"hello"}, nil}
				case "scores":
					c.Default = []uint8{0, 255}
				case "absent":
					c.Default = []int(nil)
					c.HasDefault = false
				case "wide":
					c.Default = []*big.Int{wide}
				case "stamps":
					c.Default = []*time.Time{&stamp, nil}
				case "blobs":
					c.Default = [][]byte{{0, 255}, {}, nil}
				case "locations":
					c.Default = []any{[2]float64{1, 2}, nil}
				}
			}
			ns := fmt.Sprintf("ponder_go_defaults_%x", time.Now().UnixNano())
			db, err := New(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			first := event("raw", 1, 1)
			if err := db.Apply(ctx, first, func(w *Writer) error {
				_, err := w.SQL(ctx, "INSERT INTO sample (id) VALUES (1)")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			second := event("handler", 1, 2)
			if err := db.Apply(ctx, second, func(w *Writer) error {
				_, err := w.Indexing().InsertOne(ctx, "sample", Row{"id": 2}, Conflict{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Apply(ctx, event("change", 1, 3), func(w *Writer) error {
				_, err := w.SQL(ctx, "UPDATE sample SET samples = NULL, colors = NULL, docs = NULL")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Revert(ctx, second.Checkpoint); err != nil {
				t.Fatal(err)
			}
			reopened, err := OpenExisting(ctx, b, manifest, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			if err := reopened.Apply(ctx, event("manifest", 1, 4), func(w *Writer) error {
				_, err := w.Indexing().InsertOne(ctx, "sample", Row{"id": 3}, Conflict{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			rows, err := b.Query(ctx, "SELECT id, to_jsonb(s)-'id' AS data, (to_jsonb(s)-'id' = $1::jsonb) AS matches FROM "+reopened.table("sample")+" s ORDER BY id", want)
			if err != nil || len(rows.Rows) != 3 {
				t.Fatalf("read restored rows: %v, %v", rows.Rows, err)
			}
			for _, row := range rows.Rows {
				if row["matches"] != true {
					t.Errorf("row %v: got %v, want %s", row["id"], row["data"], want)
				}
			}
		})
	}
}
