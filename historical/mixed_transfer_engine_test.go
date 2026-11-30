package historical

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"strconv"
	"testing"

	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

const (
	mixedTransferTo   = "Wallet:transfer:to"
	mixedTransferFrom = "Wallet:transfer:from"
)

func TestDualStoreFactoryTransferEngineRecovery(t *testing.T) {
	for _, ordering := range []schema.Ordering{schema.Multichain, schema.Isolated, schema.Omnichain} {
		t.Run(string(ordering), func(t *testing.T) {
			t.Run("replacement_credit", func(t *testing.T) { runMixedEngineTargets(t, ordering, 1, mixedTransferTo) })
			if ordering == schema.Omnichain {
				t.Run("peer_nested_debit", func(t *testing.T) { runMixedEngineTargets(t, ordering, 2, mixedTransferFrom) })
			}
		})
	}
}

func mixedTransferWriter(ordering schema.Ordering) func(string) indexing.Handler {
	return func(name string) indexing.Handler {
		return func(ctx context.Context, a *indexing.HandlerArgs) error {
			status, err := factoryTransferProperty(a, "transactionReceipt", "status")
			if err != nil || status != "success" {
				return fmt.Errorf("transfer receipt status %v: %v", status, err)
			}
			height, err := continuousNumber(a)
			if err != nil {
				return err
			}
			chain := finiteChain(a)
			id := fmt.Sprintf("%d:Wallet:%s:%v", chain, name, a.Event.Get("id"))
			if _, err := a.Context.DB.InsertOne(ctx, "account", factoryTraceAccount(ordering, chain, id, height), store.Conflict{}); err != nil {
				return err
			}
			field := "to"
			if name == "transfer:from" {
				field = "from"
			}
			address, err := factoryTransferProperty(a, "transfer", field)
			if err != nil {
				return err
			}
			value, err := factoryTransferProperty(a, "transfer", "value")
			if err != nil {
				return err
			}
			delta, ok := new(big.Int).SetString(fmt.Sprint(value), 10)
			if !ok || delta.Sign() <= 0 {
				return fmt.Errorf("unexpected transfer amount %v", value)
			}
			if field == "from" {
				delta.Neg(delta)
			}
			row := factoryTraceAccount(ordering, chain, fmt.Sprintf("%d:%v", chain, address), 0)
			row["balance"] = delta
			_, err = a.Context.DB.InsertOne(ctx, "native_balance", row, store.Conflict{Action: store.ConflictUpdate, Update: func(previous store.Row) (store.Row, error) {
				total, ok := new(big.Int).SetString(fmt.Sprint(previous["balance"]), 10)
				if !ok {
					return nil, fmt.Errorf("invalid stored balance %v", previous["balance"])
				}
				return store.Row{"balance": total.Add(total, delta)}, nil
			}})
			return err
		}
	}
}

// On the replacement branch the new child has two wei at block 2 and one
// more from the first credit in block 3. On the peer the old child starts
// block 3 at minus three wei and reaches minus five at the nested debit.
func checkPendingTransferBalance(ctx context.Context, a *indexing.HandlerArgs, callback string) error {
	field, want := "to", "3"
	if callback == mixedTransferFrom {
		field, want = "from", "-5"
	}
	address, err := factoryTransferProperty(a, "transfer", field)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%d:%v", finiteChain(a), address)
	res, err := a.Context.DB.SQL(ctx, "SELECT balance::text AS amount FROM native_balance WHERE id = $1", key)
	if err != nil || len(res.Rows) != 1 || res.Rows[0]["amount"] != want {
		return fmt.Errorf("pending native balance for %s got %v, want %s: %v", key, res.Rows, want, err)
	}
	return nil
}

// Compute each discovered child's net wei from the pinned events up to the
// actual durable cursor. Include both directions of a transfer to itself.
func checkMixedBalances(ctx context.Context, r *RuntimeRunner, g factoryTransferGolden, heads map[uint64]store.ManagedLiveHead, branchOne string) error {
	want := map[string]int64{}
	for _, b := range g.ExpectedTransfers {
		branch := "old"
		if b.ChainID == 1 {
			branch = branchOne
		}
		if b.Branch != branch {
			continue
		}
		for _, e := range b.Events {
			if e.Checkpoint > heads[b.ChainID].Checkpoint {
				continue
			}
			amount, err := strconv.ParseInt(e.Value, 10, 64)
			if err != nil {
				return err
			}
			key := fmt.Sprintf("%d:%v", b.ChainID, e.To)
			if e.Name == "transfer:from" {
				key = fmt.Sprintf("%d:%s", b.ChainID, e.From)
				amount = -amount
			}
			want[key] += amount
		}
	}
	reader := r.domains.BusinessReader()
	res, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT id, balance::text AS balance FROM native_balance")
	if err != nil {
		return err
	}
	got := map[string]int64{}
	for _, row := range res.Rows {
		amount, err := strconv.ParseInt(fmt.Sprint(row["balance"]), 10, 64)
		if err != nil {
			return fmt.Errorf("unexpected balance row %v", row)
		}
		got[fmt.Sprint(row["id"])] = amount
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("net transfer amounts got %v, want %v", got, want)
	}
	return nil
}
