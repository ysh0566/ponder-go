package historical

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

const mixedAccountCallback = "Wallet:transaction:to"

type mixedAccountEvent struct {
	Branch, Checkpoint, Tx, To string
	ChainID, Height            uint64
}

func readMixedAccountEvents(t *testing.T) []mixedAccountEvent {
	t.Helper()
	data, err := os.ReadFile("testdata/mixed-account-events.json")
	if err != nil {
		t.Fatal(err)
	}
	var events []mixedAccountEvent
	if err := json.Unmarshal(data, &events); err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("missing pinned factory account events")
	}
	return events
}

func TestDualStoreMixedAccountEngineRecovery(t *testing.T) {
	for _, ordering := range []schema.Ordering{schema.Multichain, schema.Isolated, schema.Omnichain} {
		t.Run(string(ordering), func(t *testing.T) {
			t.Run("replacement", func(t *testing.T) { runMixedEngineTargets(t, ordering, 1, mixedAccountCallback) })
			if ordering == schema.Omnichain {
				t.Run("peer", func(t *testing.T) { runMixedEngineTargets(t, ordering, 2, mixedAccountCallback) })
			}
		})
	}
}

func writeMixedAccount(ctx context.Context, a *indexing.HandlerArgs, ordering schema.Ordering, events []mixedAccountEvent, call mixedEngineCall, key string) error {
	chain := finiteChain(a)
	for _, event := range events {
		if event.ChainID != chain || event.Checkpoint != call.checkpoint || event.Tx != call.tx {
			continue
		}
		to, err := factoryTransactionProperty(a, "transaction", "to")
		if err != nil {
			return err
		}
		status, err := factoryTransactionProperty(a, "transactionReceipt", "status")
		if err != nil {
			return err
		}
		height, err := continuousNumber(a)
		if err != nil {
			return err
		}
		if to != event.To || status != "success" || height != event.Height {
			return fmt.Errorf("account transaction %s recipient %v, receipt %v, block %d", call.tx, to, status, height)
		}
		_, err = a.Context.DB.InsertOne(ctx, "account", factoryTraceAccount(ordering, chain, key, height), store.Conflict{})
		return err
	}
	return fmt.Errorf("unknown account transaction %s at %s", call.tx, call.checkpoint)
}
