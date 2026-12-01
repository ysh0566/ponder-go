package store

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
)

func TestMultidimensionalArrays(t *testing.T) {
	const manifest = `{"enums":[{"name":"color","values":["red","blue"]}],"tables":[{"name":"reading","columns":[
        {"name":"id","type":"integer","primary":true},
        {"name":"samples","type":"integer[][]","default":[[1,2],[3,4]]},
        {"name":"colors","type":"color[][][]","default":[[["blue",null]]]},
        {"name":"blobs","type":"bytes[][]","default":[["AP8=",null]]},
        {"name":"stamps","type":"timestamp[][]","default":[["2026-01-02T03:04:05Z",null]]},
        {"name":"wide","type":"bigint[][]","default":[[9007199254740993123456789]]},
        {"name":"labels","type":"varchar[][]","length":9,"default":[["it's","a,b"]]}
    ]}]}`
	const want = `{"samples":[[1,2],[3,4]],"colors":[[["blue",null]]],"blobs":[["\\x00ff",null]],"stamps":[["2026-01-02T03:04:05",null]],"wide":[[9007199254740993123456789]],"labels":[["it's","a,b"]]}`
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := sourceBackend(t, ctx, dialect)
			var model, reopen schema.Schema
			if err := json.Unmarshal([]byte(manifest), &model); err != nil {
				t.Fatal(err)
			}
			model.Tables[0].Columns[1].Default = [][]uint8{{1, 2}, {3, 4}}
			raw, err := json.Marshal(model)
			if err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &reopen); err != nil {
				t.Fatal(err)
			}
			ns := fmt.Sprintf("ponder_go_matrix_%x", time.Now().UnixNano())
			db, err := New(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			put := event("defaults", 1, 1)
			err = db.Apply(ctx, put, func(w *Writer) error {
				if _, err := w.SQL(ctx, "INSERT INTO reading(id) VALUES (1)"); err != nil {
					return err
				}
				_, err := w.Indexing().InsertOne(ctx, "reading", Row{"id": 2}, Conflict{})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Apply(ctx, event("change", 1, 2), func(w *Writer) error {
				return w.Write(ctx, "reading", Row{"id": 2, "samples": [][]int{{7, 8}, {9, 10}}}, Update)
			}); err != nil {
				t.Fatal(err)
			}
			check, err := b.Query(ctx, "SELECT samples[2][1] = 9 AS ok FROM "+db.table("reading")+" WHERE id=2")
			if err != nil || len(check.Rows) != 1 || check.Rows[0]["ok"] != true {
				t.Fatal(check, err)
			}
			if err = db.Revert(ctx, put.Checkpoint); err != nil {
				t.Fatal(err)
			}
			db, err = OpenExisting(ctx, b, reopen, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Apply(ctx, event("invalid", 1, 3), func(w *Writer) error {
				_, err := w.Indexing().InsertOne(ctx, "reading", Row{"id": 3, "samples": [][]int{{1}, {2, 3}}}, Conflict{})
				return err
			}); err == nil {
				t.Fatal("accepted ragged array")
			}
			rows, err := b.Query(ctx, "SELECT (to_jsonb(r)-'id' = $1::jsonb) AS ok, array_dims(samples) AS dims FROM "+db.table("reading")+" r", want)
			if err != nil || len(rows.Rows) != 2 {
				t.Fatal(rows, err)
			}
			for _, row := range rows.Rows {
				if row["ok"] != true || row["dims"] != "[1:2][1:2]" {
					t.Fatal(row)
				}
			}
			catalog, err := b.Query(ctx, "SELECT a.attndims=3 AS ok FROM pg_attribute a WHERE attrelid=$1::regclass AND attname='colors'", ns+".reading")
			if err != nil || len(catalog.Rows) != 1 || catalog.Rows[0]["ok"] != true {
				t.Fatal(catalog, err)
			}
		})
	}
}

func TestMatrixPrimaryKey(t *testing.T) {
	model := schema.Schema{Tables: []schema.Table{{Name: "reading", Columns: []schema.Column{
		{Name: "id", Type: "integer[][]", Primary: true}, {Name: "label", Type: "text"},
	}}}}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := sourceBackend(t, ctx, dialect)
			ns := fmt.Sprintf("ponder_go_matrix_key_%x", time.Now().UnixNano())
			db, err := New(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			key := [][]int{{1, 2}, {3, 4}}
			first := event("key", 1, 1)
			if err = db.Apply(ctx, first, func(w *Writer) error {
				_, err := w.Indexing().InsertOne(ctx, "reading", Row{"id": key, "label": "old"}, Conflict{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err = db.Apply(ctx, event("edit", 1, 2), func(w *Writer) error {
				return w.Write(ctx, "reading", Row{"id": key, "label": "new"}, Update)
			}); err != nil {
				t.Fatal(err)
			}
			if err = db.Revert(ctx, first.Checkpoint); err != nil {
				t.Fatal(err)
			}
			db, err = OpenExisting(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			if err = db.Apply(ctx, event("read", 1, 3), func(w *Writer) error {
				row, err := w.Find(ctx, "reading", Row{"id": key})
				if err != nil {
					return err
				}
				if row["label"] != "old" {
					return fmt.Errorf("restored row: %v", row)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
