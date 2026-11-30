//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type compactMetadata struct{ Height, To, Data, Result string }

func compactTransport(metadata map[string]compactMetadata, used map[string]bool) rpc.TransportFunc {
	return func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		if method == "eth_call" {
			raw, err := json.Marshal(params)
			if err != nil {
				return nil, err
			}
			var args []json.RawMessage
			if err = json.Unmarshal(raw, &args); err != nil {
				return nil, err
			}
			if len(args) == 2 {
				var to struct{ To, Data string }
				var block string
				if err = json.Unmarshal(args[0], &to); err != nil {
					return nil, err
				}
				if err = json.Unmarshal(args[1], &block); err != nil {
					return nil, err
				}
				for token, r := range metadata {
					if r.Height == block && strings.EqualFold(r.To, to.To) && r.Data == to.Data {
						used[token] = true
						return json.Marshal(r.Result)
					}
				}
				return nil, fmt.Errorf("unexpected historical eth_call to %s at %s", to.To, block)
			}
		}
		return nil, fmt.Errorf("unexpected Compact RPC method %s", method)
	}
}

func compactEventBlocks(t *testing.T, capture simulationArchive) []simulationEventBlock {
	t.Helper()
	byHash := map[string][]Log{}
	for _, l := range capture.Logs {
		if l.Removed {
			t.Fatalf("removed log at %s", l.BlockNumber)
		}
		byHash[l.BlockHash] = append(byHash[l.BlockHash], l)
	}
	var result []simulationEventBlock
	var previous uint64
	for _, h := range capture.Blocks {
		n, err := Number(h.Number)
		if err != nil || n <= previous {
			t.Fatalf("invalid block %s", h.Number)
		}
		previous = n
		b := simulationEventBlock{Header: h, Logs: byHash[h.Hash]}
		if len(b.Logs) == 0 {
			t.Fatalf("missing event logs for %s", h.Hash)
		}
		delete(byHash, h.Hash)
		var prior string
		for _, l := range b.Logs {
			if l.BlockNumber != h.Number {
				t.Fatalf("wrong height for log at %s", h.Hash)
			}
			if l.TransactionHash != prior {
				idx, err := Number(l.TransactionIndex)
				if err != nil {
					t.Fatal(err)
				}
				b.Transactions = append(b.Transactions, events.Object{"transactionIndex": idx, "hash": l.TransactionHash, "status": "0x1"})
				prior = l.TransactionHash
			}
		}
		result = append(result, b)
	}
	if len(byHash) > 0 {
		t.Fatal("logs without historical headers")
	}
	return result
}

func TestSimulationTheCompact(t *testing.T) {
	root := filepath.Join("..", "parity", "simulation", "the-compact")
	read := func(file string, out any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
	src, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseSourceConfiguration(src)
	if err != nil {
		t.Fatal(err)
	}
	var model schema.Schema
	read("schema.json", &model)
	var archive map[string]simulationArchive
	readSimulationGzip(t, filepath.Join(root, "archive.json.gz"), &archive)
	var metadata map[string]map[string]compactMetadata
	read("metadata.json", &metadata)
	var reference struct {
		Callbacks map[string][][2]string
		Tables    map[string][]map[string]any
	}
	readSimulationGzip(t, filepath.Join(root, "tables.json.gz"), &reference)
	if len(model.Tables) != 12 || len(reference.Tables) != 12 || len(archive) != 4 || len(metadata) != 4 || len(reference.Callbacks) != 4 {
		t.Fatal("incomplete four-chain Compact reference")
	}
	for name, sizes := range map[string][2]int{"mainnet": {32, 54}, "optimism": {244, 380}, "unichain": {112, 199}, "base": {218, 318}} {
		if len(archive[name].Blocks) != sizes[0] || len(archive[name].Logs) != sizes[1] {
			t.Fatalf("%s: expected %d event-bearing blocks and %d logs", name, sizes[0], sizes[1])
		}
	}
	tokenABI, err := abi.Parse(`[{"type":"function","name":"name","inputs":[],"outputs":[{"name":"","type":"string"}]},{"type":"function","name":"symbol","inputs":[],"outputs":[{"name":"","type":"string"}]},{"type":"function","name":"decimals","inputs":[],"outputs":[{"name":"","type":"uint8"}]}]`)
	if err != nil {
		t.Fatal(err)
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, model, schema.Multichain)
			used := map[string]map[string]bool{}
			transports := map[string]rpc.TransportFunc{}
			for name := range archive {
				used[name] = map[string]bool{}
				transports[name] = compactTransport(metadata[name], used[name])
			}
			got := map[string][][2]string{}
			record := func(chain, id, name string) { got[chain] = append(got[chain], [2]string{id, name}) }
			var functions []config.SourceIndexingFunction
			for _, name := range []string{"AllocatorRegistered", "Transfer", "ForcedWithdrawalStatusUpdated", "Claim", "CompactRegistered", "Approval", "OperatorSet"} {
				functions = append(functions, config.SourceIndexingFunction{Name: "TheCompact:" + name, Fn: compactHandler(name, tokenABI, record)})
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
			build := indexing.Build{Chains: graph.Chains, Contracts: graph.Contracts, IndexingFunctions: graph.IndexingFunctions, EventCallbacks: graph.EventCallbacks, SetupCallbacks: graph.SetupCallbacks, FilterSession: scope}
			requesters, err := compiled.NewRuntimeRequesters()
			if err != nil {
				t.Fatal(err)
			}
			clients, err := indexing.NewClientSet(build.Chains, requesters)
			if err != nil {
				t.Fatal(err)
			}
			defer clients.Close(context.Background())
			blocks := map[string][]simulationEventBlock{}
			var closing checkpoint.Checkpoint
			for _, chain := range build.Chains {
				name, id, err := (&indexing.Context{Chain: chain}).ChainIdentity()
				if err != nil {
					t.Fatal(err)
				}
				blocks[name] = compactEventBlocks(t, archive[name])
				if len(blocks[name]) == 0 {
					t.Fatalf("%s has no historical blocks", name)
				}
				last := blocks[name][len(blocks[name])-1].Header
				stamp, err := Number(last.Timestamp)
				if err != nil {
					t.Fatal(err)
				}
				height, err := Number(last.Number)
				if err != nil {
					t.Fatal(err)
				}
				cp := checkpoint.Block(stamp, id, height, true)
				if checkpoint.MustEncode(cp) > checkpoint.MustEncode(closing) {
					closing = cp
				}
			}
			err = db.Apply(t.Context(), store.Event{ID: "compact-history", Checkpoint: closing}, func(w *store.Writer) error {
				state := &indexing.ErrorState{}
				service, err := indexing.NewService(indexing.Options{Build: build, Database: indexing.NewDatabase(w.Indexing(), state), Clients: clients, Errors: state})
				if err != nil {
					return err
				}
				for i, chain := range build.Chains {
					name, id, err := (&indexing.Context{Chain: chain}).ChainIdentity()
					if err != nil {
						return err
					}
					for _, b := range blocks[name] {
						decoded, err := b.decode(chain, id, build.EventCallbacks[i])
						if err != nil {
							return err
						}
						if err = service.ProcessHistoricalEvents(t.Context(), decoded, nil); err != nil {
							return fmt.Errorf("%s %s: %w", name, b.Header.Number, err)
						}
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			for name, expected := range reference.Callbacks {
				if !slices.Equal(got[name], expected) {
					t.Fatalf("%s callback transcript differs: got %d, want %d", name, len(got[name]), len(expected))
				}
				if len(used[name]) != len(metadata[name]) {
					t.Fatalf("%s historical metadata calls: got %d, want %d", name, len(used[name]), len(metadata[name]))
				}
			}
			for _, table := range model.Tables {
				keys := slices.Clone(table.PrimaryKey)
				var fields, ordering []string
				for _, col := range table.Columns {
					field := schema.Quote(col.Name)
					fields = append(fields, field+"::text AS "+field)
					if col.Primary {
						keys = append(keys, col.Name)
					}
				}
				for _, key := range keys {
					ordering = append(ordering, schema.Quote(key)+`::text COLLATE "C"`)
				}
				query := "SELECT " + strings.Join(fields, ", ") + " FROM " + schema.Quote(table.Name) + " ORDER BY " + strings.Join(ordering, ", ")
				rows, err := db.QueryReadOnly(t.Context(), query)
				if err != nil {
					t.Fatal(err)
				}
				want, ok := reference.Tables[table.Name]
				if !ok || len(rows.Rows) != len(want) {
					t.Fatalf("%s got %d rows, want %d", table.Name, len(rows.Rows), len(want))
				}
				for i, row := range rows.Rows {
					if !maps.EqualFunc(row, want[i], reflect.DeepEqual) {
						t.Fatalf("%s row %d: got %v, want %v", table.Name, i, row, want[i])
					}
				}
			}
		})
	}
}
