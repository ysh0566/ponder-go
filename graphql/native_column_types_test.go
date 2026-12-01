package graphql

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/orm"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestNativePostgresColumnTypes(t *testing.T) {
	table := schema.Table{Name: "machine", Columns: []schema.Column{
		{Name: "id", Type: "text", Primary: true},
		{Name: "subnet", Type: "cidr", NotNull: true}, {Name: "host", Type: "inet", NotNull: true},
		{Name: "duration", Type: "interval", NotNull: true}, {Name: "mac", Type: "macaddr", NotNull: true},
		{Name: "eui", Type: "macaddr8", NotNull: true}, {Name: "clock", Type: "time", NotNull: true},
		{Name: "hosts", Type: "inet[]", NotNull: true},
	}}
	model := schema.Schema{Tables: []schema.Table{table}}
	generated, err := orm.GenerateModels("models", model)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"Subnet", "Host", "Duration", "Mac", "Eui", "Clock"} {
		if !strings.Contains(strings.Join(strings.Fields(string(generated)), " "), field+" string") {
			t.Fatalf("missing generated string field %s", field)
		}
	}
	want := map[string]string{"subnet": "192.0.2.0/24", "host": "2001:db8::1", "duration": "2 days 03:04:05", "mac": "08:00:2b:01:02:03", "eui": "08:00:2b:ff:fe:01:02:03", "clock": "09:08:07.25"}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := testBackend(t, dialect)
			db, err := store.New(ctx, b, model, fmt.Sprintf("ponder_go_columns_%x", time.Now().UnixNano()), schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			key := store.Row{"id": "one"}
			event := func(id string, n uint64) store.Event {
				return store.Event{ID: id, Checkpoint: checkpoint.Block(1700000000+n, 1, n, true)}
			}
			first := event("insert", 1)
			if err := db.Apply(ctx, first, func(w *store.Writer) error {
				return w.Write(ctx, "machine", store.Row{"id": "one", "subnet": "192.0.2.0/24", "host": "2001:0db8:0:0::1", "duration": "2 days 3 hours 4 minutes 5 seconds", "mac": "0800.2b01.0203", "eui": "08:00:2b:ff:fe:01:02:03", "clock": "9:08:07.2500", "hosts": []string{"192.0.2.1", "2001:db8::1"}}, store.Insert)
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Apply(ctx, event("update", 2), func(w *store.Writer) error {
				row, err := w.Find(ctx, "machine", key)
				if err != nil {
					return err
				}
				for name, value := range want {
					if row[name] != value {
						return fmt.Errorf("%s: %v, want %s", name, row[name], value)
					}
				}
				return w.Write(ctx, "machine", store.Row{"id": "one", "duration": "5 minutes"}, store.Update)
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Revert(ctx, first.Checkpoint); err != nil {
				t.Fatal(err)
			}
			server, err := New(db, Options{})
			if err != nil {
				t.Fatal(err)
			}
			query := `{machines(where:{subnet:"192.0.2.0/24",host_contains:"db8",duration:"2 days 03:04:05",mac_starts_with:"08:00",eui_ends_with:"02:03",clock:"09:08:07.25",hosts_has:"192.0.2.1"},orderBy:"clock"){items{id subnet host duration mac eui clock hosts} totalCount}}`
			result := server.Execute(ctx, Request{Query: query})
			if result.HasErrors() {
				t.Fatal(result.Errors)
			}
			page := result.Data.(map[string]any)["machines"].(map[string]any)
			items := page["items"].([]any)
			if len(items) != 1 {
				t.Fatal(page)
			}
			row := items[0].(map[string]any)
			for name, value := range want {
				if row[name] != value {
					t.Fatalf("%s: %v, want %s", name, row[name], value)
				}
			}
			if fmt.Sprint(row["hosts"]) != "[192.0.2.1 2001:db8::1]" {
				t.Fatal(row)
			}
		})
	}
}

func TestGeometricColumns(t *testing.T) {
	table := schema.Table{Name: "drawing", Columns: []schema.Column{
		{Name: "id", Type: "text", Primary: true}, {Name: "origin", Type: "point"},
		{Name: "axis", Type: "line"}, {Name: "route", Type: "point[]"},
	}}
	model := schema.Schema{Tables: []schema.Table{table}}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.New(ctx, testBackend(t, dialect), model, fmt.Sprintf("ponder_go_geometry_%x", time.Now().UnixNano()), schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			err = db.Apply(ctx, store.Event{ID: "draw", Checkpoint: checkpoint.Block(100, 1, 1, true)}, func(w *store.Writer) error {
				if err := w.Write(ctx, "drawing", store.Row{"id": "a", "origin": []float64{1, 2}, "axis": []float64{1, 0, -1}, "route": [][]float64{{1, 2}, {3, 4}}}, store.Insert); err != nil {
					return err
				}
				return w.Write(ctx, "drawing", store.Row{"id": "b", "origin": []float64{3, 4}}, store.Insert)
			})
			if err != nil {
				t.Fatal(err)
			}
			err = db.Apply(ctx, store.Event{ID: "update", Checkpoint: checkpoint.Block(110, 1, 2, true)}, func(w *store.Writer) error {
				return w.Write(ctx, "drawing", store.Row{"id": "a", "origin": [2]float64{5, 6}, "route": []string{"(5,6)"}, "axis": "{0,1,-2}"}, store.Update)
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Revert(ctx, checkpoint.Block(100, 1, 1, true)); err != nil {
				t.Fatal(err)
			}
			s, err := New(db, Options{})
			if err != nil {
				t.Fatal(err)
			}
			read := func(query string, vars map[string]any) map[string]any {
				t.Helper()
				result := s.Execute(ctx, Request{Query: query, Variables: vars})
				if result.HasErrors() {
					t.Fatal(result.Errors)
				}
				return result.Data.(map[string]any)["drawings"].(map[string]any)
			}
			page := read(`{drawings(where:{origin:"(1, 2)",axis_in:["{1,0,-1}"],route_has:"(3, 4)"}){items{id origin axis route} totalCount}}`, nil)
			items := page["items"].([]any)
			if len(items) != 1 {
				t.Fatal(page)
			}
			row := items[0].(map[string]any)
			if row["id"] != "a" || row["origin"] != "(1,2)" || row["axis"] != "{1,0,-1}" || fmt.Sprint(row["route"]) != "[(1,2) (3,4)]" {
				t.Fatal(row)
			}
			query := `query Sorted($after:String){drawings(orderBy:"origin",limit:1,after:$after){items{id axis} pageInfo{endCursor}}}`
			page = read(query, nil)
			if fmt.Sprint(page["items"]) != "[map[axis:{1,0,-1} id:a]]" {
				t.Fatal(page)
			}
			cursor := page["pageInfo"].(map[string]any)["endCursor"]
			page = read(query, map[string]any{"after": cursor})
			items = page["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["id"] != "b" || items[0].(map[string]any)["axis"] != nil {
				t.Fatal(page)
			}
		})
	}
}

// Exercise declaration, assignment, query and undo through the ordinary Go APIs.
func TestNativeColumnOptions(t *testing.T) {
	var model schema.Schema
	err := json.Unmarshal([]byte(`{"tables":[{"name":"quote","columns":[
		{"name":"id","type":"integer","primary":true},
		{"name":"amount","type":"numeric","precision":12,"scale":4},
		{"name":"label","type":"varchar","length":4},
		{"name":"codes","type":"char[]","length":3},
		{"name":"seen","type":"timestamp","precision":3,"withTimezone":true},
		{"name":"clock","type":"time","precision":0,"withTimezone":true},
		{"name":"elapsed","type":"interval","fields":"day to second","precision":3},
		{"name":"whole_days","property":"wholeDays","type":"interval","fields":"day"},
		{"name":"periods","type":"interval[]","fields":"year to month"}
	]}]}`), &model)
	if err != nil {
		t.Fatal(err)
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			backend := testBackend(t, dialect)
			ns := fmt.Sprintf("ponder_go_modifiers_%x", time.Now().UnixNano())
			db, err := store.New(ctx, backend, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			wantTypes := map[string]string{
				"id": "integer", "amount": "numeric(12,4)", "label": "character varying(4)", "codes": "character(3)[]",
				"seen": "timestamp(3) with time zone", "clock": "time(0) with time zone",
				"elapsed": "interval day to second(3)", "whole_days": "interval day", "periods": "interval year to month[]",
			}
			r, err := backend.Query(ctx, "SELECT attname, format_type(atttypid,atttypmod) AS typ FROM pg_attribute WHERE attrelid=$1::regclass AND attnum>0", ns+".quote")
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range r.Rows {
				name := row["attname"].(string)
				if want, ok := wantTypes[name]; ok {
					if row["typ"] != want {
						t.Fatalf("%s type %v, want %s", name, row["typ"], want)
					}
					delete(wantTypes, name)
				}
			}
			if len(wantTypes) > 0 {
				t.Fatalf("missing catalog entries %v", wantTypes)
			}
			first := store.Event{ID: "create", Checkpoint: checkpoint.Block(1, 1, 1, true)}
			next := store.Event{ID: "change", Checkpoint: checkpoint.Block(2, 1, 2, true)}
			when := time.Date(2026, 1, 1, 1, 2, 3, 456700000, time.FixedZone("offset", 7200))
			if err := db.Apply(ctx, first, func(w *store.Writer) error {
				_, err := w.Indexing().InsertOne(ctx, "quote", store.Row{
					"id": 1, "amount": "12.34567", "label": "good", "codes": []string{"ab", "xyz"},
					"seen": when, "clock": "12:30:02.9+02", "elapsed": "2 days 04:05:06.1236",
					"wholeDays": "2 days 04:05:06", "periods": []string{"1 year 2 mons 3 days"},
				}, store.Conflict{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, invalid := range []struct {
				field   string
				value   any
				message string
			}{
				{"label", "exceeds", "value too long"},
				{"codes", []string{"abcd"}, "value too long"},
				{"amount", "100000000.0000", "numeric field overflow"},
			} {
				err := db.Apply(ctx, next, func(w *store.Writer) error {
					_, err := w.Indexing().Update(ctx, "quote", store.Row{"id": 1}, store.Row{invalid.field: invalid.value})
					return err
				})
				if err == nil || !strings.Contains(err.Error(), invalid.message) {
					t.Fatalf("%s: expected %q for out-of-range value, got %v", invalid.field, invalid.message, err)
				}
			}
			if err := db.Apply(ctx, next, func(w *store.Writer) error {
				_, err := w.Indexing().Update(ctx, "quote", store.Row{"id": 1}, store.Row{
					"amount": "99", "codes": []string{"x"}, "seen": when.Add(time.Hour),
					"elapsed": "1 hour", "wholeDays": "1 day", "periods": []string{"1 year"},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := db.Revert(ctx, first.Checkpoint); err != nil {
				t.Fatal(err)
			}
			changed := schema.Schema{Tables: slices.Clone(model.Tables)}
			changed.Tables[0].Columns = slices.Clone(model.Tables[0].Columns)
			otherPrecision := 10
			changed.Tables[0].Columns[1].Precision = &otherPrecision
			var mismatch *store.MigrationError
			if _, err := store.OpenExisting(ctx, backend, changed, ns, schema.Multichain); !errors.As(err, &mismatch) {
				t.Fatalf("reopen with different precision: %v", err)
			}
			reader, err := store.OpenExisting(ctx, backend, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			server, err := New(reader, Options{})
			if err != nil {
				t.Fatal(err)
			}
			query := `{quotes(where:{
				seen:"2026-01-01T01:02:03.457+02:00", amount_gt:"12.34569", codes_has:"xyz",
				elapsed_not:"2 days 04:05:06.1239", wholeDays_not:"2 days 1 hour", periods_has:"1 year 2 mons"
			}){items{id amount label codes clock elapsed wholeDays}}}`
			result := server.Execute(ctx, Request{Query: query})
			if result.HasErrors() {
				t.Fatal(result.Errors)
			}
			rows := result.Data.(map[string]any)["quotes"].(map[string]any)["items"].([]any)
			if len(rows) != 1 {
				t.Fatal(result.Data)
			}
			row := rows[0].(map[string]any)
			for field, want := range map[string]string{
				"amount": "12.3457", "label": "good", "clock": "12:30:03+02",
				"elapsed": "2 days 04:05:06.124", "wholeDays": "2 days",
			} {
				if got := row[field]; got != want {
					t.Errorf("restored %s = %q, want %q", field, got, want)
				}
			}
			if got := fmt.Sprint(row["codes"]); got != "[ab  xyz]" {
				t.Errorf("restored codes = %q", got)
			}
		})
	}
}

func TestMultidimensionalArrayQuery(t *testing.T) {
	model := schema.Schema{Tables: []schema.Table{{Name: "reading", Columns: []schema.Column{
		{Name: "id", Type: "integer", Primary: true}, {Name: "samples", Type: "integer[][]"}, {Name: "points", Type: "point[][]"},
	}}}}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.New(ctx, testBackend(t, dialect), model, fmt.Sprintf("ponder_go_graph_matrix_%x", time.Now().UnixNano()), schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			err = db.Apply(ctx, store.Event{ID: "write", Checkpoint: checkpoint.Block(100, 1, 1, true)}, func(w *store.Writer) error {
				return w.Write(ctx, "reading", store.Row{"id": 1, "samples": [][]int{{1, 2}, {3, 4}}, "points": [][][2]float64{{{1, 2}, {3, 4}}}}, store.Insert)
			})
			if err != nil {
				t.Fatal(err)
			}
			s, err := New(db, Options{})
			if err != nil {
				t.Fatal(err)
			}
			r := s.Execute(ctx, Request{Query: `{readings(where:{samples_has:3,samples:[4,3,2,1],points_has:"(3,4)"}){items{id samples points}}}`})
			if r.HasErrors() {
				t.Fatal(r.Errors)
			}
			got, err := json.Marshal(r.Data)
			if err != nil || string(got) != `{"readings":{"items":[{"id":1,"points":[["(1,2)","(3,4)"]],"samples":[[1,2],[3,4]]}]}}` {
				t.Fatal(string(got), err)
			}
		})
	}
}
