//go:build simulation

package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/indexing"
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

type assessmentStream struct {
	Logs, Calls int
	SHA256      string
}
type assessmentJournal struct {
	digest hash.Hash
	assessmentStream
}

func assessmentSetup(ctx context.Context, a *indexing.HandlerArgs) error {
	_, id, err := a.Context.ChainIdentity()
	if err != nil {
		return err
	}
	contract := a.Context.Contracts["weth9"].(indexing.Object)
	initial := store.Row{
		"chain_id": id, "block_number": uint64(contract["startBlock"].(float64)), "block_hash": common.Hash{}.Hex(),
		"log_index": 0, "transaction_hash": "0x0", "transaction_index": 0,
	}
	_, err = a.Context.DB.InsertOne(ctx, "state", initial, store.Conflict{})
	return err
}

func assessmentHandler(name string, streams map[string]*assessmentJournal) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		chain, id, err := a.Context.ChainIdentity()
		if err != nil {
			return err
		}
		key := store.Row{"chain_id": id}
		state, err := a.Context.DB.Find(ctx, "state", key)
		if err != nil {
			return err
		}
		if state == nil {
			return fmt.Errorf("missing state on %s", chain)
		}
		block, err := a.Event.BlockFields()
		if err != nil {
			return err
		}
		tx, err := a.Event.TransactionFields()
		if err != nil {
			return err
		}
		height, e1 := block.Number()
		txHash, e2 := tx.Hash()
		index, e3 := tx.TransactionIndex()
		eventID, e4 := a.Event.EventID()
		if err := errors.Join(e1, e2, e3, e4); err != nil {
			return err
		}
		lastHeight := state["block_number"].(*big.Int).Uint64()
		lastTx := uint64(state["transaction_index"].(int64))
		journal := streams[chain]
		var location string
		if name == "weth9.transfer()" {
			if height.Uint64() != lastHeight || string(txHash) != state["transaction_hash"] || index != lastTx {
				return fmt.Errorf("call %s does not follow its transaction's Transfer", eventID)
			}
			trace, err := a.Event.TraceFields()
			if err != nil {
				return err
			}
			path, err := trace.TraceAddress()
			if err != nil {
				return err
			}
			data, err := json.Marshal(path)
			if err != nil {
				return err
			}
			location = string(data)
			journal.Calls++
		} else {
			log, err := a.Event.LogFields()
			if err != nil {
				return err
			}
			blockHash, e1 := block.Hash()
			parent, e2 := block.ParentHash()
			logIndex, e3 := log.LogIndex()
			address, e4 := log.Address()
			if err := errors.Join(e1, e2, e3, e4); err != nil {
				return err
			}
			n := height.Uint64()
			lastHash := state["block_hash"].(string)
			switch {
			case n < lastHeight:
				return fmt.Errorf("out-of-order block %d", n)
			case n == lastHeight:
				if (lastHash != common.Hash{}.Hex() && lastHash != string(blockHash)) || index < lastTx || logIndex < uint64(state["log_index"].(int64)) {
					return fmt.Errorf("out-of-order log %s", eventID)
				}
			case n == lastHeight+1 && string(parent) != lastHash:
				return fmt.Errorf("wrong parent at block %d", n)
			}
			args := a.Event.Get("args").(map[string]any)
			_, amountOK := args["value"].(*big.Int)
			validAddresses := common.IsHexAddress(fmt.Sprint(args["from"])) && common.IsHexAddress(fmt.Sprint(args["to"]))
			contract := a.Context.Contracts["weth9"].(indexing.Object)
			if !validAddresses || !amountOK || string(address) != contract["address"] {
				return fmt.Errorf("invalid WETH Transfer %s", eventID)
			}
			update := store.Row{
				"block_number": height, "block_hash": string(blockHash), "log_index": logIndex,
				"transaction_hash": string(txHash), "transaction_index": index,
			}
			_, err = a.Context.DB.Update(ctx, "state", key, update)
			if err != nil {
				return err
			}
			location = fmt.Sprint(logIndex)
			journal.Logs++
		}
		fmt.Fprintf(journal.digest, "%s|%s|%s|%s\n", name, eventID, txHash, location)
		return nil
	}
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
		Streams map[string]assessmentStream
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
	model := schema.Schema{Tables: []schema.Table{{Name: "state", Columns: []schema.Column{
		{Name: "chain_id", Type: "integer", Primary: true}, {Name: "block_number", Type: "bigint", NotNull: true},
		{Name: "block_hash", Type: "hex", NotNull: true}, {Name: "log_index", Type: "integer", NotNull: true},
		{Name: "transaction_hash", Type: "hex", NotNull: true}, {Name: "transaction_index", Type: "integer", NotNull: true},
	}}}}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, model, schema.Multichain)
			streams := map[string]*assessmentJournal{}
			transports := map[string]rpc.TransportFunc{}
			for name := range archive {
				streams[name] = &assessmentJournal{digest: sha256.New()}
				transports[name] = func(context.Context, string, any) (json.RawMessage, error) {
					return nil, fmt.Errorf("unexpected RPC in normalized assessment replay")
				}
			}
			functions := []config.SourceIndexingFunction{{Name: "weth9:setup", Fn: indexing.Handler(assessmentSetup)}}
			for _, name := range []string{"weth9:Transfer", "weth9.transfer()"} {
				functions = append(functions, config.SourceIndexingFunction{Name: name, Fn: assessmentHandler(name, streams)})
			}
			compiled, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{RPCTransports: transports}, functions)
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
				got := streams[name]
				got.SHA256 = fmt.Sprintf("%x", got.digest.Sum(nil))
				if got.assessmentStream != reference.Streams[name] {
					t.Fatalf("%s callback stream: got %+v, want %+v", name, got.assessmentStream, reference.Streams[name])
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
