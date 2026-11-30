//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type simulationEventBlock struct {
	Header               Block
	Transactions, Traces []events.Object
	Logs                 []Log
}

func (b simulationEventBlock) decode(chain events.Object, id uint64, callbacks []events.Object) ([]events.Object, error) {
	height, e1 := Number(b.Header.Number)
	stamp, e2 := Number(b.Header.Timestamp)
	if err := errors.Join(e1, e2); err != nil {
		return nil, err
	}
	block := events.Object{"number": new(big.Int).SetUint64(height), "timestamp": new(big.Int).SetUint64(stamp),
		"hash": b.Header.Hash, "parentHash": b.Header.ParentHash}
	batch := events.Batch{ChainID: id, EventCallbacks: callbacks, Blocks: []events.Object{block}}
	for _, tx := range b.Transactions {
		tx = maps.Clone(tx)
		tx["blockNumber"] = height
		status := "reverted"
		if tx["status"] == "0x1" {
			status = "success"
		}
		batch.Transactions = append(batch.Transactions, tx)
		batch.TransactionReceipts = append(batch.TransactionReceipts, events.Object{"blockNumber": height, "transactionIndex": tx["transactionIndex"], "transactionHash": tx["hash"], "status": status})
	}
	for _, log := range b.Logs {
		idx, e1 := Number(log.LogIndex)
		txIndex, e2 := Number(log.TransactionIndex)
		if err := errors.Join(e1, e2); err != nil {
			return nil, err
		}
		batch.Logs = append(batch.Logs, events.Object{"blockNumber": height, "blockHash": log.BlockHash, "transactionHash": log.TransactionHash, "transactionIndex": txIndex, "logIndex": idx, "address": log.Address, "topics": log.Topics, "data": log.Data, "removed": log.Removed})
	}
	for _, trace := range b.Traces {
		trace = maps.Clone(trace)
		trace["blockNumber"] = height
		batch.Traces = append(batch.Traces, trace)
	}
	raw, err := events.BuildEvents(batch)
	if err != nil {
		return nil, err
	}
	var decoder events.Decoder
	decoded, err := decoder.DecodeEvents(chain, callbacks, raw)
	if err == nil && len(decoded) != len(raw) {
		return nil, fmt.Errorf("dropped %d events decoding block %d", len(raw)-len(decoded), height)
	}
	return decoded, err
}

func superSchema() schema.Schema {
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

func superHandler(name string) indexing.Handler {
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

type superSource struct {
	Name   string
	Filter map[string]any
}

// The upstream simulation filters its compiled callback list using the fixed seed.
// Keep the native compiler's order and check the effective filters before decoding.
func superCallbacks(t *testing.T, native []events.Object, want []superSource) []events.Object {
	t.Helper()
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
			t.Fatalf("unexpected callback %v at position %d", cb["name"], i)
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
			t.Fatal(err)
		}
		var projected map[string]any
		if err := json.Unmarshal(raw, &projected); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(projected, want[i].Filter) {
			t.Fatalf("%s filter: got %s want %v", cb["name"], raw, want[i].Filter)
		}
		selected = append(selected, cb)
	}
	if len(selected) != len(want) {
		t.Fatalf("compiled %d active callbacks, want %d", len(selected), len(want))
	}
	return selected
}

func TestSimulationSuperAssessment(t *testing.T) {
	root := filepath.Join("..", "parity", "simulation", "super-assessment")
	raw, err := os.ReadFile(filepath.Join(root, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseSourceConfiguration(raw)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Ordering  schema.Ordering
		Callbacks map[string][]superSource
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	var archive map[string]struct{ Blocks []simulationEventBlock }
	readSimulationGzip(t, filepath.Join(root, "archive.json.gz"), &archive)
	var tables map[string][]map[string]any
	readSimulationGzip(t, filepath.Join(root, "tables.json.gz"), &tables)
	model := superSchema()
	if len(tables) != len(model.Tables) || len(archive) != 3 {
		t.Fatal("incomplete historical reference")
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, model, plan.Ordering)
			transports := map[string]rpc.TransportFunc{}
			for name := range archive {
				transports[name] = func(context.Context, string, any) (json.RawMessage, error) {
					return nil, fmt.Errorf("unexpected RPC request during historical replay")
				}
			}
			var functions []config.SourceIndexingFunction
			for _, name := range []string{"c:Transfer", "c.transfer()", "a:transaction:from", "a:transaction:to", "a:transfer:from", "a:transfer:to", "b:block"} {
				functions = append(functions, config.SourceIndexingFunction{Name: name, Fn: superHandler(name)})
			}
			compiled, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{RPCTransports: transports}, functions)
			if err != nil {
				t.Fatal(err)
			}
			graph := compiled.Executable()
			scope, release, err := graph.AcquireSession()
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			build := indexing.Build{Chains: graph.Chains, Contracts: graph.Contracts, IndexingFunctions: graph.IndexingFunctions, SetupCallbacks: graph.SetupCallbacks, FilterSession: scope}
			var closing checkpoint.Checkpoint
			for i, chain := range build.Chains {
				name := chain["name"].(string)
				want := plan.Callbacks[name]
				build.EventCallbacks = append(build.EventCallbacks, superCallbacks(t, graph.EventCallbacks[i], want))
				heights := map[uint64]bool{}
				for _, cb := range want {
					for n, end := uint64(cb.Filter["fromBlock"].(float64)), uint64(cb.Filter["toBlock"].(float64)); n <= end; n++ {
						heights[n] = true
					}
				}
				blocks := archive[name].Blocks
				if len(blocks) == 0 || len(blocks) != len(heights) {
					t.Fatalf("%s: incomplete block range", name)
				}
				_, id, err := (&indexing.Context{Chain: chain}).ChainIdentity()
				if err != nil {
					t.Fatal(err)
				}
				var last uint64
				for i, b := range blocks {
					n, e1 := Number(b.Header.Number)
					ts, e2 := Number(b.Header.Timestamp)
					if errors.Join(e1, e2) != nil || !heights[n] || n <= last || (i > 0 && n == last+1 && b.Header.ParentHash != blocks[i-1].Header.Hash) {
						t.Fatalf("%s: invalid lineage at %d", name, n)
					}
					last = n
					c := checkpoint.Block(ts, id, n, true)
					if checkpoint.MustEncode(c) > checkpoint.MustEncode(closing) {
						closing = c
					}
				}
			}
			requesters, err := compiled.NewRuntimeRequesters()
			if err != nil {
				t.Fatal(err)
			}
			clients, err := indexing.NewClientSet(build.Chains, requesters)
			if err != nil {
				t.Fatal(err)
			}
			defer clients.Close(context.Background())
			err = db.Apply(t.Context(), store.Event{ID: "super-assessment", Checkpoint: closing}, func(w *store.Writer) error {
				state := &indexing.ErrorState{}
				svc, err := indexing.NewService(indexing.Options{Build: build, Database: indexing.NewDatabase(w.Indexing(), state), Clients: clients, Errors: state})
				if err != nil {
					return err
				}
				for i, chain := range build.Chains {
					name, id, err := (&indexing.Context{Chain: chain}).ChainIdentity()
					if err != nil {
						return err
					}
					for _, block := range archive[name].Blocks {
						decoded, err := block.decode(chain, id, build.EventCallbacks[i])
						if err != nil {
							return err
						}
						if err := svc.ProcessHistoricalEvents(t.Context(), decoded, nil); err != nil {
							return err
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range model.Tables {
				order := `name COLLATE "C", id COLLATE "C"`
				if table.Name == "checkpoints" {
					order = "chain_id"
				}
				rows, err := db.QueryReadOnly(t.Context(), "SELECT row_to_json(t)::text AS row FROM "+table.Name+" AS t ORDER BY "+order)
				if err != nil {
					t.Fatal(err)
				}
				want := tables[table.Name]
				if len(want) == 0 || len(want) != len(rows.Rows) {
					t.Fatalf("%s: got %d rows, want %d", table.Name, len(rows.Rows), len(want))
				}
				for i, r := range rows.Rows {
					var got map[string]any
					dec := json.NewDecoder(strings.NewReader(r["row"].(string)))
					dec.UseNumber()
					if err := dec.Decode(&got); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(got, want[i]) {
						t.Fatalf("%s row %d: got %v want %v", table.Name, i, got, want[i])
					}
				}
			}
		})
	}
}
