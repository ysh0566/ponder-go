//go:build simulation

// Package superassessment implements the published mixed-source simulation in Go.
package superassessment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func Schema() schema.Schema {
	col := func(name, kind string) schema.Column {
		c := schema.Column{Name: name, Type: kind, NotNull: true}
		if kind == "int8" {
			c.Mode = "number"
		}
		return c
	}
	model := schema.Schema{Tables: []schema.Table{{Name: "checkpoints", PrimaryKey: []string{"chain_id"}, Columns: []schema.Column{col("chain_id", "int8"), col("id", "varchar")}}}}
	for _, t := range []struct {
		name  string
		extra []schema.Column
	}{
		{"blocks", []schema.Column{col("number", "int8"), col("hash", "text")}},
		{"transactions", []schema.Column{col("transaction_index", "int8"), col("hash", "text")}},
		{"transaction_receipts", []schema.Column{col("transaction_index", "int8"), col("hash", "text")}},
		{"traces", []schema.Column{col("trace_address", "integer[]")}},
		{"logs", []schema.Column{col("log_index", "int8")}},
	} {
		cols := []schema.Column{col("name", "text"), col("id", "varchar"), col("chain_id", "int8")}
		model.Tables = append(model.Tables, schema.Table{Name: t.name, PrimaryKey: []string{"name", "id"}, Columns: append(cols, t.extra...)})
	}
	return model
}

func handler(name string) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		_, chain, err := a.Context.ChainIdentity()
		if err != nil {
			return err
		}
		id, err := a.Event.EventID()
		if err != nil {
			return err
		}
		db := a.Context.DB
		previous, err := db.Find(ctx, "checkpoints", store.Row{"chain_id": chain})
		if err != nil {
			return err
		}
		if previous != nil && id < previous["id"].(string) {
			return fmt.Errorf("out-of-order %s on %d", id, chain)
		}
		_, err = db.InsertOne(ctx, "checkpoints", store.Row{"chain_id": chain, "id": id}, store.Conflict{Action: store.ConflictUpdate, Set: store.Row{"id": id}})
		if err != nil {
			return err
		}
		insert := func(table string, fields store.Row) error {
			fields["name"], fields["id"], fields["chain_id"] = name, id, chain
			_, err := db.InsertOne(ctx, table, fields, store.Conflict{})
			return err
		}
		block, err := a.Event.BlockFields()
		if err != nil {
			return err
		}
		height, e1 := block.Number()
		hash, e2 := block.Hash()
		if err := errors.Join(e1, e2); err != nil {
			return err
		}
		if err := insert("blocks", store.Row{"number": height.Uint64(), "hash": string(hash)}); err != nil {
			return err
		}
		present := func(key string) bool { value := a.Event.Get(key); return value != nil && !filter.IsUndefined(value) }
		if present("transaction") {
			tx, err := a.Event.TransactionFields()
			if err != nil {
				return err
			}
			index, e1 := tx.TransactionIndex()
			hash, e2 := tx.Hash()
			if err := errors.Join(e1, e2); err != nil {
				return err
			}
			fields := store.Row{"transaction_index": index, "hash": string(hash)}
			if err := insert("transactions", fields); err != nil {
				return err
			}
			if present("transactionReceipt") {
				if err := insert("transaction_receipts", fields); err != nil {
					return err
				}
			}
		}
		if present("trace") {
			trace, err := a.Event.TraceFields()
			if err != nil {
				return err
			}
			path, err := trace.TraceAddress()
			if err != nil {
				return err
			}
			if err := insert("traces", store.Row{"trace_address": path}); err != nil {
				return err
			}
		}
		if present("log") {
			log, err := a.Event.LogFields()
			if err != nil {
				return err
			}
			idx, err := log.LogIndex()
			if err != nil {
				return err
			}
			return insert("logs", store.Row{"log_index": idx})
		}
		return nil
	}
}

type Source struct {
	Name   string
	Filter map[string]any
}

// The upstream simulation filters its compiled callback list using the fixed seed.
// Keep the native compiler's order and check the effective filters before decoding.
func SelectCallbacks(native []events.Object, want []Source) ([]events.Object, error) {
	active := make(map[string]bool)
	for _, src := range want {
		active[src.Name] = true
	}
	var selected []events.Object
	for _, cb := range native {
		if !active[cb["name"].(string)] {
			continue
		}
		i := len(selected)
		if i >= len(want) || cb["name"] != want[i].Name {
			return nil, fmt.Errorf("unexpected callback %v at position %d", cb["name"], i)
		}
		fields := maps.Clone(cb["filter"].(events.Object))
		delete(fields, "include")
		for k, v := range fields {
			if filter.IsUndefined(v) {
				delete(fields, k)
			}
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		var projected map[string]any
		if err := json.Unmarshal(raw, &projected); err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(projected, want[i].Filter) {
			return nil, fmt.Errorf("%s filter: got %s want %v", cb["name"], raw, want[i].Filter)
		}
		selected = append(selected, cb)
	}
	if len(selected) != len(want) {
		return nil, fmt.Errorf("compiled %d active callbacks, want %d", len(selected), len(want))
	}
	return selected, nil
}

func Functions() []config.SourceIndexingFunction {
	var functions []config.SourceIndexingFunction
	for _, name := range []string{"c:Transfer", "c.transfer()", "a:transaction:from", "a:transaction:to", "a:transfer:from", "a:transfer:to", "b:block"} {
		functions = append(functions, config.SourceIndexingFunction{Name: name, Fn: handler(name)})
	}
	return functions
}

func CompareTables(ctx context.Context, query func(context.Context, string, ...any) (store.Result, error), namespace string, expected map[string][]map[string]any) error {
	tables := Schema().Tables
	if len(expected) != len(tables) {
		return fmt.Errorf("expected %d reference tables, got %d", len(tables), len(expected))
	}
	for _, table := range tables {
		order := `name COLLATE "C", id COLLATE "C"`
		if table.Name == "checkpoints" {
			order = "chain_id"
		}
		name := schema.Quote(table.Name)
		if namespace != "" {
			name = schema.Quote(namespace) + "." + name
		}
		rows, err := query(ctx, "SELECT row_to_json(t)::text AS row FROM "+name+" AS t ORDER BY "+order)
		if err != nil {
			return err
		}
		want, ok := expected[table.Name]
		if !ok {
			return fmt.Errorf("missing reference table %s", table.Name)
		}
		if len(want) != len(rows.Rows) {
			return fmt.Errorf("%s: got %d rows, want %d", table.Name, len(rows.Rows), len(want))
		}
		for i, row := range rows.Rows {
			var got map[string]any
			dec := json.NewDecoder(strings.NewReader(row["row"].(string)))
			dec.UseNumber()
			if err := dec.Decode(&got); err != nil {
				return err
			}
			if !reflect.DeepEqual(got, want[i]) {
				return fmt.Errorf("%s row %d: got %v want %v", table.Name, i, got, want[i])
			}
		}
	}
	return nil
}
