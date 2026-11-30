//go:build simulation

// Package assessment contains the Go handlers used by the fixed-history comparisons.
package assessment

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type Stream struct {
	Logs, Calls int
	SHA256      string
}
type journal struct {
	digest hash.Hash
	Stream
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

func assessmentHandler(name string, streams map[string]*journal) indexing.Handler {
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

func Schema() schema.Schema {
	return schema.Schema{Tables: []schema.Table{{Name: "state", Columns: []schema.Column{
		{Name: "chain_id", Type: "integer", Primary: true}, {Name: "block_number", Type: "bigint", NotNull: true},
		{Name: "block_hash", Type: "hex", NotNull: true}, {Name: "log_index", Type: "integer", NotNull: true},
		{Name: "transaction_hash", Type: "hex", NotNull: true}, {Name: "transaction_index", Type: "integer", NotNull: true},
	}}}}
}

type Application struct {
	streams   map[string]*journal
	Functions []config.SourceIndexingFunction
}

func New() *Application {
	app := &Application{streams: map[string]*journal{}}
	for _, chain := range []string{"mainnet", "optimism", "base"} {
		app.streams[chain] = &journal{digest: sha256.New()}
	}
	app.Functions = []config.SourceIndexingFunction{{Name: "weth9:setup", Fn: indexing.Handler(assessmentSetup)}}
	for _, name := range []string{"weth9:Transfer", "weth9.transfer()"} {
		app.Functions = append(app.Functions, config.SourceIndexingFunction{Name: name, Fn: assessmentHandler(name, app.streams)})
	}
	return app
}

func (a *Application) Stream(chain string) Stream {
	j := a.streams[chain]
	result := j.Stream
	result.SHA256 = fmt.Sprintf("%x", j.digest.Sum(nil))
	return result
}
