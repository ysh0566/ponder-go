//go:build simulation

// Package compact contains the native application exercised by the simulation tests.
package compact

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

const compactEther = "0x0000000000000000000000000000000000000000"

type compactEvent struct {
	ctx           context.Context
	db            *indexing.Database
	client        *indexing.Client
	args          map[string]any
	chain         uint64
	height, stamp *big.Int
	id            string
}

func Functions(record func(string, string, string)) ([]config.SourceIndexingFunction, error) {
	tokenABI, err := abi.Parse(`[{"type":"function","name":"name","inputs":[],"outputs":[{"name":"","type":"string"}]},{"type":"function","name":"symbol","inputs":[],"outputs":[{"name":"","type":"string"}]},{"type":"function","name":"decimals","inputs":[],"outputs":[{"name":"","type":"uint8"}]}]`)
	if err != nil {
		return nil, err
	}
	var functions []config.SourceIndexingFunction
	for _, name := range []string{"AllocatorRegistered", "Transfer", "ForcedWithdrawalStatusUpdated", "Claim", "CompactRegistered", "Approval", "OperatorSet"} {
		functions = append(functions, config.SourceIndexingFunction{Name: "TheCompact:" + name, Fn: compactHandler(name, tokenABI, record)})
	}
	return functions, nil
}

func compactHandler(name string, tokenABI abi.ABI, record func(string, string, string)) indexing.Handler {
	return func(ctx context.Context, call *indexing.HandlerArgs) error {
		chain, cid, err := call.Context.ChainIdentity()
		if err != nil {
			return err
		}
		id, err := call.Event.EventID()
		if err != nil {
			return err
		}
		block, err := call.Event.BlockFields()
		if err != nil {
			return err
		}
		h, e1 := block.Number()
		ts, e2 := block.Timestamp()
		if err := errors.Join(e1, e2); err != nil {
			return err
		}
		args, ok := call.Event.Get("args").(map[string]any)
		if !ok {
			return fmt.Errorf("%s: unexpected decoded arguments %T", name, call.Event.Get("args"))
		}
		e := compactEvent{ctx, call.Context.DB, call.Context.Client, args, cid, h, ts, id}
		record(chain, id, name)
		switch name {
		case "AllocatorRegistered":
			who, allocatorID := args["allocator"], args["allocatorId"]
			if err := e.insert("allocatorLookup", store.Row{"allocatorId": allocatorID, "chainId": cid, "allocatorAddress": who}); err != nil {
				return err
			}
			if err := e.ensureAddress("allocator", who); err != nil {
				return err
			}
			if err := e.insert("allocator_registration", store.Row{"allocatorAddress": who, "chainId": cid, "registeredAt": ts}); err != nil {
				return err
			}
			return e.insert("allocatorChainId", store.Row{"allocatorAddress": who, "allocatorId": allocatorID, "chainId": cid, "firstSeenAt": ts})
		case "Claim", "CompactRegistered":
			if err := e.ensureAddress("account", args["sponsor"]); err != nil {
				return err
			}
			row := store.Row{"sponsor": args["sponsor"], "chainId": cid, "blockNumber": h, "timestamp": ts, "claimHash": args["claimHash"]}
			if name == "Claim" {
				if err := e.ensureAddress("account", args["allocator"]); err != nil {
					return err
				}
				row["allocator"], row["arbiter"] = args["allocator"], args["arbiter"]
				return e.insert("claim", row)
			}
			row["typehash"], row["expires"] = args["typehash"], args["expires"]
			return e.insert("registered_compact", row)
		case "Transfer", "ForcedWithdrawalStatusUpdated":
			return e.lockEvent(name, tokenABI)
		case "Approval", "OperatorSet":
			return nil // These handlers only print the event in the reference application.
		default:
			return fmt.Errorf("unhandled TheCompact event %q", name)
		}
	}
}

func (e compactEvent) insert(table string, row store.Row) error {
	_, err := e.db.InsertOne(e.ctx, table, row, store.Conflict{})
	return err
}

func (e compactEvent) update(table string, key, patch store.Row) error {
	_, err := e.db.Update(e.ctx, table, key, patch)
	return err
}

func (e compactEvent) ensureAddress(table string, address any) error {
	_, err := e.db.InsertOne(e.ctx, table, store.Row{"address": address}, store.Conflict{Action: store.ConflictNothing})
	return err
}

func (e compactEvent) token(address string, tokenABI abi.ABI) (store.Row, error) {
	row := store.Row{"tokenAddress": address, "chainId": e.chain}
	prior, err := e.db.Find(e.ctx, "deposited_token", row)
	if err != nil || prior != nil {
		return prior, err
	}
	row["name"], row["symbol"], row["decimals"] = "Ether", "ETH", 18
	row["firstSeenAt"], row["totalSupply"] = e.stamp, big.NewInt(0)
	if address != compactEther {
		fields := []string{"name", "symbol", "decimals"}
		row["name"], row["symbol"] = "Unknown Token ("+address+")", "???"
		var calls []indexing.ContractCall
		for _, field := range fields {
			calls = append(calls, indexing.ContractCall{ABI: tokenABI, Address: address, FunctionName: field})
		}
		results, err := e.client.Multicall(e.ctx, calls, indexing.MulticallOptions{})
		if err != nil {
			return nil, err
		}
		if len(results) != len(fields) {
			return nil, fmt.Errorf("expected three ERC-20 metadata results for %s", address)
		}
		for i, result := range results {
			item := result.(indexing.MulticallResult)
			if item.Status == "success" {
				row[fields[i]] = item.Result
			}
		}
	}
	return e.db.InsertOne(e.ctx, "deposited_token", row, store.Conflict{})
}

func (e compactEvent) lockEvent(name string, tokenABI abi.ABI) error {
	id := e.args["id"].(*big.Int)
	mask := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 92), big.NewInt(1))
	allocatorID := new(big.Int).And(new(big.Int).Rsh(id, 160), mask)
	mapping, err := e.db.Find(e.ctx, "allocatorLookup", store.Row{"allocatorId": allocatorID, "chainId": e.chain})
	if err != nil {
		return err
	}
	if mapping == nil {
		return fmt.Errorf("missing allocator %s on chain %d", allocatorID, e.chain)
	}
	word := fmt.Sprintf("%064x", id)
	address := "0x" + word[24:]
	token, err := e.token(address, tokenABI)
	if err != nil {
		return err
	}
	key := store.Row{"lockId": id, "chainId": e.chain}
	lock, err := e.db.Find(e.ctx, "resource_lock", key)
	if err != nil {
		return err
	}
	withdrawal := name == "ForcedWithdrawalStatusUpdated"
	mint := !withdrawal && strings.EqualFold(e.args["from"].(string), compactEther)
	if lock == nil && (mint || withdrawal) {
		periods := [8]int{1, 15, 60, 600, 3900, 86400, 612000, 2592000}
		fresh := maps.Clone(key)
		fresh["tokenAddress"], fresh["allocatorAddress"] = address, mapping["allocatorAddress"]
		fresh["resetPeriod"], fresh["isMultichain"] = periods[new(big.Int).Rsh(id, 252).Uint64()&7], id.Bit(255) == 0
		fresh["name"], fresh["symbol"], fresh["decimals"] = "Compact "+token["name"].(string), "🤝-"+token["symbol"].(string), token["decimals"]
		fresh["mintedAt"], fresh["totalSupply"] = e.stamp, big.NewInt(0)
		lock, err = e.db.InsertOne(e.ctx, "resource_lock", fresh, store.Conflict{})
		if err != nil {
			return err
		}
	}
	if withdrawal {
		key := store.Row{"accountAddress": e.args["account"], "resourceLock": id, "chainId": e.chain}
		seed := maps.Clone(key)
		seed["tokenAddress"], seed["balance"], seed["lastUpdatedAt"] = address, big.NewInt(0), e.stamp
		if _, err = e.db.InsertOne(e.ctx, "account_resource_lock_balance", seed, store.Conflict{Action: store.ConflictNothing}); err != nil {
			return err
		}
		status := 0
		if e.args["activating"].(bool) {
			status = 1
		}
		return e.update("account_resource_lock_balance", key, store.Row{"withdrawalStatus": status, "withdrawableAt": e.args["withdrawableAt"], "lastUpdatedAt": e.stamp})
	}
	from, to := e.args["from"].(string), e.args["to"].(string)
	amount := e.args["amount"].(*big.Int)
	burn := strings.EqualFold(to, compactEther)
	if mint || (burn && lock != nil) {
		change := amount
		if !mint {
			change = new(big.Int).Neg(amount)
		}
		if err = e.update("deposited_token", store.Row{"tokenAddress": address, "chainId": e.chain}, store.Row{"totalSupply": new(big.Int).Add(token["totalSupply"].(*big.Int), change)}); err != nil {
			return err
		}
		if err = e.update("resource_lock", key, store.Row{"totalSupply": new(big.Int).Add(lock["totalSupply"].(*big.Int), change)}); err != nil {
			return err
		}
	}
	if !mint {
		if err = e.balance(from, to, id, address, new(big.Int).Neg(amount), false); err != nil {
			return err
		}
	}
	if !burn {
		return e.balance(to, from, id, address, amount, true)
	}
	return nil
}

func (e compactEvent) balance(who, other string, id *big.Int, token string, delta *big.Int, credit bool) error {
	if err := e.ensureAddress("account", who); err != nil {
		return err
	}
	for _, table := range []string{"account_token_balance", "account_resource_lock_balance"} {
		key := store.Row{"accountAddress": who, "chainId": e.chain}
		if table == "account_token_balance" {
			key["tokenAddress"] = token
		} else {
			key["resourceLock"] = id
		}
		prior, err := e.db.Find(e.ctx, table, key)
		if err != nil {
			return err
		}
		if prior != nil {
			if err = e.update(table, key, store.Row{"balance": new(big.Int).Add(prior["balance"].(*big.Int), delta), "lastUpdatedAt": e.stamp}); err != nil {
				return err
			}
		} else if credit {
			key["tokenAddress"], key["balance"], key["lastUpdatedAt"] = token, delta, e.stamp
			if err = e.insert(table, key); err != nil {
				return err
			}
		}
	}
	suffix := "-from"
	if credit {
		suffix = "-to"
	}
	return e.insert("account_delta", store.Row{"id": e.id + suffix, "address": who, "counterparty": other, "tokenAddress": token, "resourceLock": id, "chainId": e.chain, "delta": delta, "blockNumber": e.height, "blockTimestamp": e.stamp})
}

// RowsQuery returns every column in primary-key order using PostgreSQL text representations.
func RowsQuery(namespace string, table schema.Table) string {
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
	return "SELECT " + strings.Join(fields, ", ") + " FROM " + schema.Quote(namespace) + "." + schema.Quote(table.Name) + " ORDER BY " + strings.Join(ordering, ", ")
}
