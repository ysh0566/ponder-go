package historical

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestLiveFinalizedLogCache(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		for _, order := range []string{"multichain", string(schema.Isolated), string(schema.Omnichain)} {
			t.Run(backend+"/"+order, func(t *testing.T) { testLiveFinalizedLogCache(t, backend, order) })
		}
	}
}

func testLiveFinalizedLogCache(t *testing.T, backend, order string) {
	t.Helper()
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	node := newFactoryForkChain(t, 101)
	node.pings(t, 1, "", factoryChild)
	node.mine(2)
	blockHash := func(n int) string {
		return node.call("eth_getBlockByNumber", fmt.Sprintf("0x%x", n), false).(map[string]any)["hash"].(string)
	}
	first, second := blockHash(1), blockHash(2)
	balanceAt := func(n uint64) string {
		return node.call("eth_getBalance", node.sender, fmt.Sprintf("0x%x", n)).(string)
	}
	expectedBalances := map[uint64]string{1: balanceAt(1)}
	var balanceReads [5]atomic.Int64
	ancestor := node.call("evm_snapshot")
	var prefixReads atomic.Int64
	client := rpc.New(node.url)
	record := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		if method == "eth_getBalance" {
			raw, err := json.Marshal(params)
			if err != nil {
				return nil, err
			}
			var request []string
			if err := json.Unmarshal(raw, &request); err != nil || len(request) != 2 {
				return nil, fmt.Errorf("unexpected balance parameters %s", raw)
			}
			height, err := uintQuantity(request[1])
			if err != nil || height >= uint64(len(balanceReads)) {
				return nil, fmt.Errorf("unexpected balance height %s", request[1])
			}
			balanceReads[height].Add(1)
		}
		if method == "eth_getLogs" {
			raw, err := json.Marshal(params)
			if err != nil {
				return nil, err
			}
			var filters []struct{ BlockHash, FromBlock, ToBlock string }
			if err := json.Unmarshal(raw, &filters); err != nil || len(filters) != 1 {
				return nil, fmt.Errorf("unexpected log filter %s", raw)
			}
			f := filters[0]
			if f.BlockHash == first || f.BlockHash == second {
				prefixReads.Add(1)
			} else if f.BlockHash == "" {
				from, e := uintQuantity(f.FromBlock)
				to, e2 := uintQuantity(f.ToBlock)
				if e != nil || e2 != nil {
					return nil, fmt.Errorf("unexpected log bounds %s", raw)
				}
				if from <= 2 && to >= 1 {
					prefixReads.Add(1)
				}
			}
		}
		var result json.RawMessage
		err := client.Call(ctx, method, params, &result)
		return result, err
	}
	options := func(name, ordering string, window int, endField string) RuntimeOptions {
		project := fmt.Sprintf(`{
			"ordering": %q,
			"chains": {"one": {"id": 101, "rpc": %q, "reorgWindow": %d}},
			"contracts": {"Child": {
				"chain": "one", "address": %q, "startBlock": 1%s,
				"abi": [{"type":"event","name":"Ping","inputs":[{"type":"uint256","name":"value","indexed":false}]}]
			}}
		}`, ordering, node.url, window, factoryChild, endField)
		cfg, err := config.ParseSourceConfiguration([]byte(project))
		if err != nil {
			t.Fatal(err)
		}
		handler := func(ctx context.Context, a *indexing.HandlerArgs) error {
			n, err := continuousNumber(a)
			if err != nil {
				return err
			}
			balance, err := a.Context.Client.GetBalance(ctx, node.sender)
			if err != nil || fmt.Sprintf("0x%x", balance) != expectedBalances[n] {
				return fmt.Errorf("balance at %d: got %v, want %s, error %v", n, balance, expectedBalances[n], err)
			}
			if n == 4 {
				previous, err := a.Context.Client.GetBalance(ctx, node.sender, indexing.BalanceOptions{BlockNumber: big.NewInt(3)})
				if err != nil || fmt.Sprintf("0x%x", previous) != expectedBalances[3] {
					return fmt.Errorf("balance on replacement block 3: got %v, want %s, error %v", previous, expectedBalances[3], err)
				}
			}
			hash, err := factoryTransactionProperty(a, "block", "hash")
			if err != nil {
				return err
			}
			if fmt.Sprint(a.Event.Get("args").(map[string]any)["value"]) != fmt.Sprint(n) {
				return fmt.Errorf("wrong Ping value at height %d", n)
			}
			_, err = a.Context.DB.InsertOne(ctx, "seen", store.Row{"chainId": 101, "height": int(n), "hash": hash}, store.Conflict{})
			return err
		}
		buildOptions := config.SourceBuildOptions{RPCTransports: map[string]rpc.TransportFunc{"one": record}}
		callbacks := []config.SourceIndexingFunction{{Name: "Child:Ping", Fn: indexing.Handler(handler)}}
		build, err := config.BuildRuntimeSourceIndexing(ctx, cfg, buildOptions, callbacks)
		if err != nil {
			t.Fatal(err)
		}
		f := newManagedFiniteFixture(t, backend, build)
		f.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{Name: "seen", PrimaryKey: []string{"chain_id", "height"}, Columns: []schema.Column{
			{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true},
			{Name: "height", Type: "integer", NotNull: true},
			{Name: "hash", Type: "text", NotNull: true},
		}}}}
		return RuntimeOptions{Historical: runtimeFixtureInput(f), SourceCheckpoints: true, BuildID: name, OpenID: "first"}
	}
	donor := runtimeOpen(t, backend, options("donor", "multichain", 0, `,"endBlock":2`))
	if result, err := donor.Run(ctx); err != nil || !result.Completed || prefixReads.Load() == 0 {
		t.Fatalf("cold donor %+v, prefix log requests %d: %v", result, prefixReads.Load(), err)
	}
	node.pings(t, 3, "", factoryChild)
	original := blockHash(3)
	expectedBalances[3] = balanceAt(3)
	targetOptions := options("live", order, 1, "")
	var target *RuntimeRunner
	var replaced bool
	var replacement, finish string
	stop := errors.New("observed the canonical live branch through block five")
	read := func(ctx context.Context) (map[string]string, error) {
		reader := target.domains.BusinessReader()
		rows, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT height::text AS n, hash FROM seen")
		if err != nil {
			return nil, err
		}
		indexed := map[string]string{}
		for _, row := range rows.Rows {
			indexed[row["n"].(string)] = row["hash"].(string)
		}
		return indexed, nil
	}
	targetOptions.Live = &RuntimeLiveOptions{PollingInterval: time.Millisecond, RetryInterval: time.Millisecond}
	targetOptions.Live.OnProgress = func(ctx context.Context, p RuntimeLiveProgress) error {
		if replaced && p.Type == "block" && p.Head.Hash == finish {
			return stop
		}
		if replaced || (p.Type != "block" && p.Type != "ready") {
			return nil
		}
		actual, err := read(ctx)
		if err != nil || !maps.Equal(actual, map[string]string{"1": first, "3": original}) {
			return err
		}
		if node.call("evm_revert", ancestor) != true {
			return fmt.Errorf("could not restore finalized ancestor")
		}
		node.mine(3)
		node.pings(t, 4, "", factoryChild)
		replacement = blockHash(4)
		newBalance := balanceAt(3)
		if newBalance == expectedBalances[3] {
			return fmt.Errorf("the fork failed to change the sender balance at height 3")
		}
		expectedBalances[3], expectedBalances[4] = newBalance, balanceAt(4)
		for n := 5; n <= 7; n++ {
			node.mine(n)
		}
		finish = blockHash(5)
		replaced = true
		return nil
	}
	target = runtimeOpen(t, backend, targetOptions)
	if err := target.SeedFinalizedLogs(ctx, donor, 101); err != nil {
		t.Fatal(err)
	}
	if err := target.SeedFinalizedRPCResults(ctx, donor, 101); err != nil {
		t.Fatal(err)
	}
	if balanceReads[1].Swap(0) == 0 {
		t.Fatal("cold donor did not query the sender balance at height 1")
	}
	if err := donor.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(ctx); err != nil {
		t.Fatal(err)
	}
	prefixReads.Store(0)
	targetOptions.OpenID = "seeded-reopen"
	target = runtimeOpen(t, backend, targetOptions)
	result, err := target.Run(ctx)
	if !errors.Is(err, stop) || result.Completed || !replaced || result.HistoricalBlocks == 0 || result.LiveBlocks == 0 {
		t.Fatalf("warm live fork %+v replaced=%t: %v", result, replaced, err)
	}
	c, err := target.Control(ctx)
	if err != nil || c.Reorgs != 1 || !store.ManagedLiveReachedBlock(c, 101, 5) {
		t.Fatalf("final control reorgs=%d cursors=%+v: %v", c.Reorgs, c.Cursors, err)
	}
	if one, three, four := balanceReads[1].Load(), balanceReads[3].Load(), balanceReads[4].Load(); one != 0 || three < 2 || four == 0 {
		t.Fatalf("warm balance reads at heights 1, 3 and 4: %d, %d, %d", one, three, four)
	}
	actual, err := read(ctx)
	if err != nil || !maps.Equal(actual, map[string]string{"1": first, "4": replacement}) || prefixReads.Load() != 0 {
		t.Fatalf("warm fork rows %q, prefix log requests %d: %v", actual, prefixReads.Load(), err)
	}
}
