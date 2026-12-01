package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/internal/testanvil"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

const (
	secondOverlapLog  = "C:Marked(uint256 left, uint256 indexed right)"
	secondOverlapCall = "C.collate_propagate_storage()"
)

func TestCrossChainOverlappingCallbacks(t *testing.T) {
	for _, order := range []schema.Ordering{schema.Multichain, schema.Omnichain} {
		for _, backend := range []string{"postgres", "pglite"} {
			for _, stop := range []struct{ label, handler string }{{"second-log", secondOverlapLog}, {"second-call", secondOverlapCall}} {
				t.Run(string(order)+"/"+backend+"/"+stop.label, func(t *testing.T) {
					testCrossChainOverlap(t, order, backend, stop.handler)
				})
			}
		}
	}
}

func testCrossChainOverlap(t *testing.T, order schema.Ordering, backend, interrupted string) {
	ctx := t.Context()
	node := func(id uint64) string { return testanvil.StartChain(t, id, "--no-mining", "--timestamp", "1700000000") }
	oldNode, newNode, peer := node(101), node(101), node(202)
	primary := newProviderGate(t, oldNode, http.StatusServiceUnavailable)
	standby := newProviderGate(t, newNode, http.StatusTooManyRequests)
	standby.offline.Store(true)
	nodes := reorgNodeRPC{t}
	const address = "0x1000000000000000000000000000000000000001"
	left := abi.Event{Type: "event", Name: "Marked", Inputs: []abi.Parameter{{Name: "left", Type: "uint256", Indexed: true}, {Name: "right", Type: "uint256"}}}
	right := abi.Event{Type: "event", Name: "Marked", Inputs: []abi.Parameter{{Name: "left", Type: "uint256"}, {Name: "right", Type: "uint256", Indexed: true}}}
	burn := abi.Function{Type: "function", Name: "burn", Inputs: []abi.Parameter{{Type: "uint256"}}}
	collision := abi.Function{Type: "function", Name: "collate_propagate_storage", Inputs: []abi.Parameter{{Type: "bytes16"}}}
	contractABI, err := json.Marshal([]any{left, right, burn, collision})
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Ordering: order, Chains: []config.Chain{
		{Name: "A", ID: 101, RPC: []string{primary.url, standby.url}}, {Name: "B", ID: 202, RPC: []string{peer}},
	}}
	for _, chain := range cfg.Chains {
		cfg.Contracts = append(cfg.Contracts, config.Contract{Name: "C", Chain: chain.Name, StartBlock: 1, Address: []string{address}, ABI: contractABI, IncludeCallTraces: true, IncludeTransactionReceipts: true})
	}
	type branch struct {
		hash          string
		offset, value int
	}
	mine := func(url string, offset, value int) branch {
		t.Helper()
		account := nodes.call(url, "eth_accounts").([]any)[0]
		nodes.call(url, "anvil_setCode", address, fmt.Sprintf("0x60%02x60005260077f%s60206000a200", value, abi.EventSelector(left)[2:]))
		nodes.call(url, "eth_sendTransaction", map[string]any{"from": account, "to": address, "data": fmt.Sprintf("0x42966c68%032x%032x", value, value), "gas": "0x20000"})
		nodes.mine(url, offset)
		nodes.mine(url, 60)
		return branch{nodes.head(url, 1)["hash"].(string), offset, value}
	}
	before, after, peerBlock := mine(oldNode, 10, 11), mine(newNode, 15, 13), mine(peer, 30, 23)
	if before.hash == after.hash || nodes.head(oldNode, 0)["hash"] != nodes.head(newNode, 0)["hash"] {
		t.Fatal("expected sibling provider branches")
	}
	const firstLog = "C:Marked(uint256 indexed left, uint256 right)"
	names := []string{firstLog, secondOverlapLog, "C.burn()", secondOverlapCall}
	type delivery struct{ hash, payload, cursor string }
	model := schema.Schema{Tables: []schema.Table{{Name: "seen", Columns: []schema.Column{
		{Name: "id", Type: "text", Primary: true}, {Name: "hash", Type: "text"}, {Name: "payload", Type: "text"}, {Name: "cursor", Type: "text"},
	}}}}
	fault := fmt.Errorf("stop replacement callback %s", interrupted)
	armed := true
	var calls []string
	handlers := map[string]Handler{}
	for _, name := range names {
		handlers[name] = func(ctx context.Context, c *Context) error {
			e := c.Event
			if e.Receipt["blockHash"] != e.Block.Hash {
				return fmt.Errorf("receipt for %s on %s", name, e.Block.Hash)
			}
			id := c.Chain.Name + "/" + name
			calls = append(calls, id)
			var value string
			if e.Log != nil {
				args := e.Args.(map[string]any)
				value = fmt.Sprintf("%v/%v", args["left"], args["right"])
			} else {
				value = fmt.Sprint(e.Args.([]any)[0])
			}
			if c.Chain.Name == "B" {
				row, err := c.DB.Find(ctx, "seen", store.Row{"id": "A/" + name})
				if err != nil {
					return err
				}
				if row == nil {
					return fmt.Errorf("peer cannot read %s", name)
				}
				value += "@" + fmt.Sprint(row["payload"])
			}
			if err := c.DB.Write(ctx, "seen", store.Row{"id": id, "hash": e.Block.Hash, "payload": value, "cursor": e.ID}, store.Insert); err != nil {
				return err
			}
			if armed && e.Block.Hash == after.hash && name == interrupted {
				armed = false
				return fault
			}
			return nil
		}
	}
	namespace := fmt.Sprintf("ponder_go_crossabi_%x", time.Now().UnixNano())
	dir := filepath.Join(t.TempDir(), "db")
	var db *store.Store
	open := func() ApplicationIndexer {
		t.Helper()
		b := stagedBackend(t, ctx, backend, dir)
		t.Cleanup(func() { _ = b.Close() })
		var err error
		db, err = store.New(ctx, b, model, namespace, order)
		if err != nil {
			t.Fatal(err)
		}
		w, err := NewIndexer(cfg, db, handlers)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	w := open()
	poll := func(ready bool, wantErr error) {
		t.Helper()
		round, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		reached := false
		err := w.RunIndexing(round, func(state bool) {
			if wantErr == nil && state == ready {
				reached = true
				cancel()
			}
		})
		if wantErr != nil {
			if !errors.Is(err, wantErr) {
				t.Fatalf("wanted injected callback error, got %v", err)
			}
		} else if !reached || !errors.Is(err, context.Canceled) {
			t.Fatalf("readiness %v: %v", ready, err)
		}
	}
	wantRows := func(b branch, chain string, chainID uint64) map[string]delivery {
		prefix := fmt.Sprintf("%032x", b.value)
		arg, ok := new(big.Int).SetString(prefix+prefix, 16)
		if !ok {
			t.Fatal("invalid uint256 fixture")
		}
		decoded := []string{fmt.Sprintf("7/%d", b.value), fmt.Sprintf("%d/7", b.value), arg.String(), "0x" + prefix}
		rows := make(map[string]delivery)
		for i, name := range names {
			kind := checkpoint.Logs
			if i >= 2 {
				kind = checkpoint.Traces
			}
			cursor := checkpoint.MustEncode(checkpoint.Checkpoint{BlockTimestamp: uint64(1700000000 + b.offset), ChainID: chainID, BlockNumber: 1, EventType: kind})
			rows[chain+"/"+name] = delivery{b.hash, decoded[i], cursor}
		}
		return rows
	}
	full := func(a branch) map[string]delivery {
		rows := wantRows(a, "A", 101)
		peerRows := wantRows(peerBlock, "B", 202)
		for _, name := range names {
			row := peerRows["B/"+name]
			row.payload += "@" + rows["A/"+name].payload
			rows["B/"+name] = row
		}
		return rows
	}
	check := func(want map[string]delivery) {
		t.Helper()
		data, err := db.Read(ctx, "seen")
		if err != nil {
			t.Fatal(err)
		}
		if len(data.Rows) != len(want) {
			t.Fatalf("found %d durable deliveries, want %d", len(data.Rows), len(want))
		}
		missing := maps.Clone(want)
		for _, row := range data.Rows {
			id := fmt.Sprint(row["id"])
			got := delivery{fmt.Sprint(row["hash"]), fmt.Sprint(row["payload"]), fmt.Sprint(row["cursor"])}
			expected, ok := missing[id]
			if !ok || got != expected {
				t.Fatalf("durable delivery %s: got %+v, want %+v", id, got, expected)
			}
			delete(missing, id)
		}
	}
	poll(true, nil)
	check(full(before))
	if primary.accepted.Load() == 0 || standby.accepted.Load() != 0 {
		t.Fatal("initial provider selection")
	}
	primary.offline.Store(true)
	poll(false, nil)
	check(full(before))
	if primary.rejected.Load() == 0 || standby.rejected.Load() == 0 {
		t.Fatal("provider pool did not exhaust both endpoints")
	}
	standby.offline.Store(false)
	poll(false, fault)
	if err := db.Backend.Close(); err != nil {
		t.Fatal(err)
	}
	w = open()
	// Inspect the reopened database before the new worker gets to replay any events.
	replacementRows := wantRows(after, "A", 101)
	committed := make(map[string]delivery)
	var lastCursor string
	for _, name := range names {
		if name == interrupted {
			break
		}
		id := "A/" + name
		committed[id] = replacementRows[id]
		lastCursor = replacementRows[id].cursor
	}
	check(committed)
	progress, err := db.Progress(ctx)
	if err != nil || progress["101"] != lastCursor {
		t.Fatalf("durable checkpoint before retrying %s: %v, %v", interrupted, progress, err)
	}
	poll(true, nil)
	check(full(after))
	if standby.accepted.Load() == 0 {
		t.Fatal("replacement provider did not serve the fork")
	}
	if err := db.Backend.Close(); err != nil {
		t.Fatal(err)
	}
	w = open()
	poll(true, nil)
	check(full(after))
	var oneRound []string
	for _, chain := range []string{"A", "B"} {
		for _, name := range names {
			oneRound = append(oneRound, chain+"/"+name)
		}
	}
	// Both forks begin with the same callback order. Only the second ABI
	// delivery on the replacement fork was attempted twice.
	wantCalls := slices.Clone(oneRound)
	for _, id := range oneRound {
		wantCalls = append(wantCalls, id)
		if id == "A/"+interrupted {
			wantCalls = append(wantCalls, id)
		}
	}
	if !slices.Equal(calls, wantCalls) {
		t.Fatalf("callback order %v, want %v", calls, wantCalls)
	}
}
