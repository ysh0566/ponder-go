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
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/indexing"
	superassessment "github.com/ysh0566/ponder-go/parity/simulation/super-assessment"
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
		Callbacks map[string][]superassessment.Source
	}
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	var archive map[string]struct{ Blocks []simulationEventBlock }
	readSimulationGzip(t, filepath.Join(root, "archive.json.gz"), &archive)
	var tables map[string][]map[string]any
	readSimulationGzip(t, filepath.Join(root, "tables.json.gz"), &tables)
	model := superassessment.Schema()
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
			compiled, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{RPCTransports: transports}, superassessment.Functions())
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
				selected, err := superassessment.SelectCallbacks(graph.EventCallbacks[i], want)
				if err != nil {
					t.Fatal(err)
				}
				build.EventCallbacks = append(build.EventCallbacks, selected)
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
			if err := superassessment.CompareTables(t.Context(), db.QueryReadOnly, "", tables); err != nil {
				t.Fatal(err)
			}
		})
	}
}
