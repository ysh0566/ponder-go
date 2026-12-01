//go:build simulation

// Package basepaint contains the native Go handlers used for the BasePaint comparisons.
package basepaint

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/store"
)

type paintContract struct {
	address string
	abi     abi.ABI
}

// Functions binds the original eight callback names to the project's Go handlers.
func Functions(project []byte, record func(name, id, transaction string)) ([]config.SourceIndexingFunction, error) {
	var declarations struct {
		Contracts map[string]struct {
			Address string
			ABI     json.RawMessage
		}
	}
	if err := json.Unmarshal(project, &declarations); err != nil {
		return nil, err
	}
	contracts := map[string]paintContract{}
	for name, decl := range declarations.Contracts {
		parsed, err := abi.Parse(string(decl.ABI))
		if err != nil {
			return nil, err
		}
		contracts[name] = paintContract{decl.Address, parsed}
	}
	var functions []config.SourceIndexingFunction
	for _, name := range []string{"BasePaint:setup", "BasePaintBrush:Transfer", "BasePaint:Started", "BasePaint:Painted", "BasePaint:ArtistsEarned", "BasePaint:ArtistWithdraw", "BasePaint:TransferSingle", "BasePaint:TransferBatch"} {
		contract, _, _ := strings.Cut(name, ":")
		binding, ok := contracts[contract]
		if !ok {
			return nil, fmt.Errorf("missing %s declaration", contract)
		}
		functions = append(functions, config.SourceIndexingFunction{Name: name, Fn: paintHandler(name, binding, record)})
	}
	return functions, nil
}

func paintHandler(name string, contract paintContract, record func(string, string, string)) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		db := a.Context.DB
		if name == "BasePaint:setup" {
			_, err := db.InsertOne(ctx, "global", store.Row{"id": 1, "startedAt": 0, "epochDuration": 0}, store.Conflict{})
			return err
		}
		id, err := a.Event.EventID()
		if err != nil {
			return err
		}
		tx, err := a.Event.TransactionFields()
		if err != nil {
			return err
		}
		txHash, err := tx.Hash()
		if err != nil {
			return err
		}
		block, err := a.Event.BlockFields()
		if err != nil {
			return err
		}
		stamp, err := block.Timestamp()
		if err != nil {
			return err
		}
		args := a.Event.Get("args").(map[string]any)
		record(name, id, string(txHash))
		switch name {
		case "BasePaint:Started":
			epoch, err := a.Context.Client.ReadContract(ctx, indexing.ContractCall{ABI: contract.abi, Address: contract.address, FunctionName: "epochDuration"})
			if err != nil {
				return err
			}
			_, err = db.Update(ctx, "global", store.Row{"id": 1}, store.Row{"startedAt": stamp.Int64(), "epochDuration": epoch.(*big.Int).Int64()})
			return err
		case "BasePaintBrush:Transfer":
			token := args["tokenId"].(*big.Int)
			value, err := a.Context.Client.ReadContract(ctx, indexing.ContractCall{ABI: contract.abi, Address: contract.address, FunctionName: "strengths", Args: []any{token}})
			if err != nil {
				return err
			}
			strength := value.(*big.Int).Int64()
			_, err = db.InsertOne(ctx, "brush", store.Row{"id": token.Int64(), "ownerId": args["to"], "strength": strength, "streak": 0, "strengthRemaining": strength},
				store.Conflict{Action: store.ConflictUpdate, Set: store.Row{"ownerId": args["to"], "strength": strength}})
			if err != nil {
				return err
			}
			_, err = db.InsertOne(ctx, "account", store.Row{"address": args["to"], "totalPixels": 0}, store.Conflict{Action: store.ConflictNothing})
			return err
		case "BasePaint:Painted":
			return paintStroke(ctx, db, args, stamp.Int64(), id, string(txHash))
		case "BasePaint:ArtistsEarned":
			_, err = db.UpdateFunc(ctx, "canvas", store.Row{"day": args["day"].(*big.Int).Int64()}, func(row store.Row) (store.Row, error) {
				return store.Row{"totalEarned": new(big.Int).Add(row["totalEarned"].(*big.Int), args["amount"].(*big.Int))}, nil
			})
			return err
		case "BasePaint:ArtistWithdraw":
			day := args["day"].(*big.Int).Int64()
			_, err = db.InsertOne(ctx, "withdrawal", store.Row{"day": day, "accountId": args["author"], "canvasId": day, "amount": args["amount"], "timestamp": stamp.Int64()}, store.Conflict{})
			return err
		case "BasePaint:TransferSingle", "BasePaint:TransferBatch":
			if !strings.EqualFold(args["from"].(string), "0x0000000000000000000000000000000000000000") {
				return nil
			}
			mint := func(token, value *big.Int) error {
				_, err := db.UpdateFunc(ctx, "canvas", store.Row{"day": token.Int64()}, func(row store.Row) (store.Row, error) {
					return store.Row{"totalMints": row["totalMints"].(int64) + value.Int64()}, nil
				})
				return err
			}
			if name == "BasePaint:TransferSingle" {
				return mint(args["id"].(*big.Int), args["value"].(*big.Int))
			}
			ids := args["ids"].([]any)
			values := args["values"].([]any)
			if len(ids) != len(values) {
				return fmt.Errorf("TransferBatch contains %d ids and %d values", len(ids), len(values))
			}
			for i, token := range ids {
				if err := mint(token.(*big.Int), values[i].(*big.Int)); err != nil {
					return err
				}
			}
			return nil
		default:
			return fmt.Errorf("unexpected BasePaint callback %s", name)
		}
	}
}

func paintStroke(ctx context.Context, db *indexing.Database, args map[string]any, stamp int64, id, txHash string) error {
	day, token := args["day"].(*big.Int).Int64(), args["tokenId"].(*big.Int).Int64()
	author, pixels := args["author"].(string), args["pixels"].(string)
	count := int64((len(pixels) - 2) / 6)
	brushKey := store.Row{"id": token}
	brush, err := db.Find(ctx, "brush", brushKey)
	if err != nil {
		return err
	}
	if brush != nil {
		streak := brush["streak"].(int64)
		last, seen := brush["lastUsedDay"].(int64)
		switch {
		case !seen || last < day-1:
			streak = 1
		case last == day-1:
			streak++
		}
		_, err = db.Update(ctx, "brush", brushKey, store.Row{"lastUsedDay": day, "lastUsedTimestamp": stamp, "strengthRemaining": brush["strengthRemaining"].(int64) - count, "streak": streak})
		if err != nil {
			return err
		}
	}
	contribution, err := db.Find(ctx, "contribution", store.Row{"day": day, "accountId": author})
	if err != nil {
		return err
	}
	addPixels := store.Conflict{Action: store.ConflictUpdate, Update: func(row store.Row) (store.Row, error) {
		return store.Row{"pixelsCount": row["pixelsCount"].(int64) + count}, nil
	}}
	_, err = db.InsertOne(ctx, "contribution", store.Row{"day": day, "accountId": author, "canvasId": day, "pixelsCount": count}, addPixels)
	if err != nil {
		return err
	}
	_, err = db.InsertOne(ctx, "canvas", store.Row{"day": day, "totalMints": 0, "totalEarned": big.NewInt(0), "pixelsCount": count, "totalArtists": 1},
		store.Conflict{Action: store.ConflictUpdate, Update: func(row store.Row) (store.Row, error) {
			artists := row["totalArtists"].(int64)
			if contribution == nil {
				artists++
			}
			return store.Row{"pixelsCount": row["pixelsCount"].(int64) + count, "totalArtists": artists}, nil
		}})
	if err != nil {
		return err
	}
	_, err = db.InsertOne(ctx, "usage", store.Row{"day": day, "tokenId": token, "canvasId": day, "brushId": token, "pixelsCount": count}, addPixels)
	if err != nil {
		return err
	}
	_, err = db.UpdateFunc(ctx, "account", store.Row{"address": author}, func(row store.Row) (store.Row, error) {
		return store.Row{"totalPixels": row["totalPixels"].(int64) + count}, nil
	})
	if err != nil {
		return err
	}
	_, err = db.InsertOne(ctx, "stroke", store.Row{"id": id, "canvasId": day, "accountId": author, "brushId": token, "data": pixels, "tx": txHash, "timestamp": stamp}, store.Conflict{})
	return err
}
