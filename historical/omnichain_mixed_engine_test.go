package historical

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestDualStoreOmnichainMixedSourceEngineRecovery(t *testing.T) {
	t.Run("replacement", func(t *testing.T) { runMixedEngineTargets(t, schema.Omnichain, 1, "Worker.mix()") })
	t.Run("peer", func(t *testing.T) { runMixedEngineTargets(t, schema.Omnichain, 2, "Worker.mix()") })
}

// Both chains append to the same business row in the actual callback transaction.
func recordMixedOrder(ctx context.Context, a *indexing.HandlerArgs, call mixedEngineCall) error {
	key := store.Row{"id": "shared"}
	token := call.name + "/" + call.checkpoint + "/" + call.tx
	row, err := a.Context.DB.Find(ctx, "transcript", key)
	if err != nil {
		return err
	}
	if row == nil {
		_, err = a.Context.DB.InsertOne(ctx, "transcript", store.Row{"id": "shared", "value": token}, store.Conflict{})
	} else {
		_, err = a.Context.DB.Update(ctx, "transcript", key, store.Row{"value": row["value"].(string) + "\n" + token})
	}
	return err
}

// Compare the physical business row with the pinned source events through the
// global cursor. Per-chain transcripts alone cannot detect a misordered replay.
func checkMixedOrder(ctx context.Context, r *RuntimeRunner, through string, branches map[uint64][]mixedEngineCall) error {
	all := slices.Concat(branches[1], branches[2])
	slices.SortStableFunc(all, func(a, b mixedEngineCall) int { return cmp.Compare(a.checkpoint, b.checkpoint) })
	var want []string
	for _, c := range all {
		if c.checkpoint <= through {
			want = append(want, c.name+"/"+c.checkpoint+"/"+c.tx)
		}
	}
	reader := r.domains.BusinessReader()
	result, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT value FROM transcript WHERE id='shared'")
	if err != nil {
		return err
	}
	if len(want) == 0 && len(result.Rows) == 0 {
		return nil
	}
	if len(result.Rows) != 1 || result.Rows[0]["value"] != strings.Join(want, "\n") {
		return fmt.Errorf("shared callback sequence through %s differs: got %v, want %v", through, result.Rows, want)
	}
	return nil
}

// Extend the changed branch and its peer beyond the configured 600-second
// reorg window after the crash. Both finite ends can now become irreversible.
func finalizeMixedEnds(node *continuousRPC) {
	node.mu.Lock()
	defer node.mu.Unlock()
	for _, id := range []uint64{1, 2} {
		header := node.canonical[id][5]
		header["parentHash"] = node.canonical[id][4]["hash"]
		header["timestamp"] = "0x7d0"
		node.latest[id] = 5
	}
}

func checkMixedFactoryCache(t *testing.T, f finiteFixture, g factoryTraceGolden, expected map[uint64][]mixedEngineCall) {
	t.Helper()
	cache := f
	cache.options.Owned.Storage.BusinessDirectory = f.options.Owned.Storage.SyncDirectory
	managedInspect(t, cache, func(db store.Backend) {
		ns := schema.Quote(f.options.Owned.Storage.SyncNamespace + "_rpc_1")
		rows := managedRows(t, db, "SELECT DISTINCT chain_id::text, block_number::text, address FROM "+ns+".factory_addresses ORDER BY 1, 2, 3")
		if len(rows) != 2 {
			t.Fatalf("expected two cached canonical factory registrations, got %v", rows)
		}
		for i, branch := range [][][]map[string]any{g.FactoryLogsFresh, g.FactoryLogsOld} {
			topic := branch[2][0]["topics"].([]any)[1].(string)
			row := rows[i]
			if row["chain_id"] != fmt.Sprint(i+1) || row["block_number"] != "2" || !strings.EqualFold(fmt.Sprint(row["address"]), "0x"+topic[len(topic)-40:]) {
				t.Fatalf("chain %d cached factory birth %v, want canonical child from %s", i+1, row, topic)
			}
		}
		// A receipt may be fetched for other events in the same block. Every
		// stored receipt must be canonical, and every matched CALL, transaction or transfer needs its receipt.
		needed := map[string]bool{}
		for id, events := range expected {
			for _, event := range events {
				if event.name != "Factory:Created" {
					needed[fmt.Sprintf("%d/%s", id, event.tx)] = true
				}
			}
		}
		for _, row := range managedRows(t, db, "SELECT chain_id::text, block_number::text, block_hash, transaction_hash FROM "+ns+".transaction_receipts") {
			id := fmt.Sprint(row["chain_id"])
			blocks := g.Fresh
			if id == "2" {
				blocks = g.Old
			}
			n, err := strconv.Atoi(fmt.Sprint(row["block_number"]))
			if (id != "1" && id != "2") || err != nil || n < 0 || n >= len(blocks) || row["block_hash"] != blocks[n]["hash"] {
				t.Fatalf("noncanonical receipt in sync cache: %v", row)
			}
			delete(needed, id+"/"+fmt.Sprint(row["transaction_hash"]))
		}
		if len(needed) != 0 {
			t.Fatalf("sync cache lost canonical callback receipts: %v", needed)
		}
	})
}
