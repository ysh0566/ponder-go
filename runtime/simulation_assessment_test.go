//go:build simulation

package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/parity/simulation/assessment"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type assessmentBlock struct {
	Header struct {
		Number, Timestamp uint64
		Hash, ParentHash  string
	}
	Logs, Calls []events.Object
}

// Supply the same normalized, filtered input a historical scan would produce.
func (b assessmentBlock) decode(chain events.Object, id uint64, callbacks []events.Object) ([]events.Object, error) {
	h := b.Header
	block := events.Object{
		"number": new(big.Int).SetUint64(h.Number), "timestamp": new(big.Int).SetUint64(h.Timestamp),
		"hash": h.Hash, "parentHash": h.ParentHash,
	}
	batch := events.Batch{ChainID: id, EventCallbacks: callbacks, Blocks: []events.Object{block}}
	txs := map[uint64]events.Object{}
	for _, item := range slices.Concat(b.Logs, b.Calls) {
		i, err := item["transactionIndex"].(json.Number).Int64()
		if err != nil || i < 0 {
			return nil, fmt.Errorf("invalid transaction index %v", item["transactionIndex"])
		}
		index := uint64(i)
		if tx := txs[index]; tx != nil && tx["hash"] != item["transactionHash"] {
			return nil, fmt.Errorf("transaction hash mismatch at block %d index %d", h.Number, index)
		}
		txs[index] = events.Object{"transactionIndex": index, "hash": item["transactionHash"], "blockNumber": h.Number}
		item["blockNumber"] = h.Number
		item["blockHash"] = h.Hash
	}
	for _, item := range b.Calls {
		item["type"] = "CALL"
	}
	batch.Traces, batch.Logs = b.Calls, b.Logs
	for _, tx := range txs {
		batch.Transactions = append(batch.Transactions, tx)
	}
	slices.SortFunc(batch.Transactions, func(a, b events.Object) int {
		return cmp.Compare(a["transactionIndex"].(uint64), b["transactionIndex"].(uint64))
	})
	raw, err := events.BuildEvents(batch)
	if err != nil {
		return nil, err
	}
	var decoder events.Decoder
	out, err := decoder.DecodeEvents(chain, callbacks, raw)
	if err == nil && len(out) != len(b.Calls)+len(b.Logs) {
		return nil, fmt.Errorf("block %d decoded %d of %d events", h.Number, len(out), len(b.Calls)+len(b.Logs))
	}
	return out, err
}

func TestSimulationAssessment(t *testing.T) {
	root := filepath.Join("..", "parity", "simulation", "assessment")
	input, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseSourceConfiguration(input)
	if err != nil {
		t.Fatal(err)
	}
	var archive map[string][]assessmentBlock
	readSimulationGzip(t, filepath.Join(root, "archive.json.gz"), &archive)
	data, err := os.ReadFile(filepath.Join(root, "reference.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reference struct {
		Streams map[string]assessment.Stream
		Rows    []map[string]any
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&reference); err != nil {
		t.Fatal(err)
	}
	if len(archive) != 3 || len(reference.Streams) != 3 || len(reference.Rows) != 3 {
		t.Fatal("incomplete assessment reference")
	}
	model := assessment.Schema()
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, model, schema.Multichain)
			app := assessment.New()
			transports := map[string]rpc.TransportFunc{}
			for name := range archive {
				transports[name] = func(context.Context, string, any) (json.RawMessage, error) {
					return nil, fmt.Errorf("unexpected RPC in normalized assessment replay")
				}
			}
			compiled, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{RPCTransports: transports}, app.Functions)
			if err != nil {
				t.Fatal(err)
			}
			graph := compiled.Executable()
			session, release, err := graph.AcquireSession()
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			build := indexing.Build{
				Chains: graph.Chains, Contracts: graph.Contracts, EventCallbacks: graph.EventCallbacks,
				SetupCallbacks: graph.SetupCallbacks, IndexingFunctions: graph.IndexingFunctions, FilterSession: session,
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
			for i, chain := range build.Chains {
				name := chain["name"].(string)
				blocks := archive[name]
				if len(blocks) != 251 {
					t.Fatalf("%s has %d blocks", name, len(blocks))
				}
				_, id, err := (&indexing.Context{Chain: chain}).ChainIdentity()
				if err != nil {
					t.Fatal(err)
				}
				last := blocks[len(blocks)-1].Header
				event := store.Event{ID: "assessment-" + name, Checkpoint: checkpoint.Block(last.Timestamp, id, last.Number, true)}
				err = db.Apply(t.Context(), event, func(w *store.Writer) error {
					errorState := &indexing.ErrorState{}
					service, err := indexing.NewService(indexing.Options{Build: build, Database: indexing.NewDatabase(w.Indexing(), errorState), Clients: clients, Errors: errorState})
					if err != nil {
						return err
					}
					if i == 0 {
						if err := service.ProcessSetupEvents(t.Context()); err != nil {
							return err
						}
					}
					contract := graph.Contracts[i]["weth9"].(indexing.Object)
					start := uint64(contract["startBlock"].(float64))
					for j, b := range blocks {
						if b.Header.Number != start+uint64(j) || (j > 0 && b.Header.ParentHash != blocks[j-1].Header.Hash) {
							return fmt.Errorf("noncanonical %s archive at block %d", name, b.Header.Number)
						}
						decoded, err := b.decode(chain, id, build.EventCallbacks[i])
						if err != nil {
							return err
						}
						if err := service.ProcessHistoricalEvents(t.Context(), decoded, nil); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if got := app.Stream(name); got != reference.Streams[name] {
					t.Fatalf("%s callback stream: got %+v, want %+v", name, got, reference.Streams[name])
				}
			}
			rows, err := db.Read(t.Context(), "state")
			if err != nil {
				t.Fatal(err)
			}
			compareSimulationRows(t, "state", rows.Rows, reference.Rows)
		})
	}
}
