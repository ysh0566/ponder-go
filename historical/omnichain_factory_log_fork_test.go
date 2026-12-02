package historical

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/internal/testanvil"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type factoryForkChain struct {
	id          uint64
	url, sender string
	call        func(string, ...any) any
}

func newFactoryForkChain(t *testing.T, id uint64) factoryForkChain {
	t.Helper()
	url := testanvil.StartChain(t, id, "--no-mining", "--timestamp", "1700000000")
	call := omniFactoryRPC(t, url)
	// Created(indexed child) takes the child from calldata so both forks
	// execute the same parent bytecode from the same ancestor state.
	call("anvil_setCode", factoryParent, "0x6000357f"+factoryCreated[2:]+"60006000a200")
	for _, address := range []string{factoryChild, factoryOther} {
		call("anvil_setCode", address, "0x6000356000527f"+factoryPing[2:]+"60206000a100")
	}
	return factoryForkChain{id, url, call("eth_accounts").([]any)[0].(string), call}
}

func (n factoryForkChain) mine(height int) {
	n.call("evm_setNextBlockTimestamp", 1700000000+height*10)
	n.call("evm_mine")
}

// Both candidates emit an identical Ping. The receipt for the intended
// child supplies the expected identity independently of the indexing code.
func (n factoryForkChain) pings(t *testing.T, height int, birth, active string) string {
	t.Helper()
	send := func(to, data string) string {
		return n.call("eth_sendTransaction", map[string]any{"from": n.sender, "to": to, "gas": "0x186a0", "data": data}).(string)
	}
	if birth != "" {
		send(factoryParent, "0x"+strings.Repeat("0", 24)+birth[2:])
	}
	txs := map[string]string{}
	for _, address := range []string{factoryChild, factoryOther} {
		txs[address] = send(address, fmt.Sprintf("0x%064x", height))
	}
	n.mine(height)
	var expected string
	for _, address := range []string{factoryChild, factoryOther} {
		receipt := n.call("eth_getTransactionReceipt", txs[address]).(map[string]any)
		logs := receipt["logs"].([]any)
		if receipt["status"] != "0x1" || receipt["blockNumber"] != fmt.Sprintf("0x%x", height) || len(logs) != 1 {
			t.Fatalf("chain %d block %d candidate %s receipt %v", n.id, height, address, receipt)
		}
		log := logs[0].(map[string]any)
		if log["address"] != address || log["topics"].([]any)[0] != factoryPing || log["data"] != fmt.Sprintf("0x%064x", height) {
			t.Fatalf("unexpected candidate log %v", log)
		}
		if address == active {
			expected = fmt.Sprintf("%d/%d/%s/%s/%s", n.id, height, active, receipt["blockHash"], txs[active])
		}
	}
	return expected
}

func TestOmnichainLiveFactoryLogFork(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		for _, forkID := range []uint64{101, 202} {
			t.Run(fmt.Sprintf("%s/fork_%d", backend, forkID), func(t *testing.T) {
				testOmnichainLiveFactoryLogFork(t, backend, map[uint64]int{forkID: 3})
			})
		}
		t.Run(backend+"/fork_both", func(t *testing.T) {
			testOmnichainLiveFactoryLogFork(t, backend, map[uint64]int{101: 3, 202: 2})
		})
	}
}

type factoryLogBranches struct {
	nodes            map[uint64]factoryForkChain
	sources          map[uint64]omniFactoryNode
	events           map[uint64]map[int]string
	snapshots        map[uint64]string
	replacementBirth map[uint64]int
}

func newFactoryLogBranches(t *testing.T, replacementBirth map[uint64]int) *factoryLogBranches {
	t.Helper()
	nodes := map[uint64]factoryForkChain{101: newFactoryForkChain(t, 101), 202: newFactoryForkChain(t, 202)}
	sources := map[uint64]omniFactoryNode{}
	events := map[uint64]map[int]string{}
	snapshots := map[uint64]string{}
	for _, id := range []uint64{101, 202} {
		n := nodes[id]
		sources[id] = omniFactoryNode{url: n.url}
		n.pings(t, 1, "", "")
		if replacementBirth[id] != 0 {
			snapshots[id] = n.call("evm_snapshot").(string)
		}
		events[id] = make(map[int]string)
		events[id][2] = n.pings(t, 2, factoryChild, factoryChild)
		events[id][3] = n.pings(t, 3, "", factoryChild)
		n.mine(4)
	}
	return &factoryLogBranches{nodes: nodes, sources: sources, events: events, snapshots: snapshots, replacementBirth: replacementBirth}
}

func (branches *factoryLogBranches) replace(t *testing.T) error {
	t.Helper()
	// Replace every selected node's old branch before returning to the poller.
	for _, id := range []uint64{101, 202} {
		n := branches.nodes[id]
		child := factoryChild
		if birth := branches.replacementBirth[id]; birth != 0 {
			if n.call("evm_revert", branches.snapshots[id]) != true {
				return fmt.Errorf("could not restore chain %d ancestor", id)
			}
			for height := 2; height <= 3; height++ {
				var register, active string
				if height == birth {
					register = factoryOther
				}
				if height >= birth {
					active = factoryOther
				}
				branches.events[id][height] = n.pings(t, height, register, active)
			}
			n.mine(4)
			child = factoryOther
		}
		branches.events[id][5] = branches.nodes[id].pings(t, 5, "", child)
		for h := 6; h <= 10; h++ {
			branches.nodes[id].mine(h)
		}
	}
	return nil
}

func (branches *factoryLogBranches) ordered() []string {
	var rows []string
	for _, height := range []int{2, 3, 5} {
		for _, id := range []uint64{101, 202} {
			if event := branches.events[id][height]; event != "" {
				rows = append(rows, event)
			}
		}
	}
	return rows
}

func recordFactoryPing(ctx context.Context, a *indexing.HandlerArgs, calls *[]string) error {
	height, err := continuousNumber(a)
	if err != nil {
		return err
	}
	addr, err := factoryTransactionProperty(a, "log", "address")
	if err != nil {
		return err
	}
	hash, err := factoryTransactionProperty(a, "block", "hash")
	if err != nil {
		return err
	}
	tx, err := factoryTransactionProperty(a, "transaction", "hash")
	if err != nil {
		return err
	}
	if value := fmt.Sprint(a.Event.Get("args").(map[string]any)["value"]); value != fmt.Sprint(height) {
		return fmt.Errorf("block %d Ping value %s", height, value)
	}
	event := fmt.Sprintf("%d/%d/%s/%s/%s", finiteChain(a), height, addr, hash, tx)
	*calls = append(*calls, event)
	_, err = a.Context.DB.InsertOne(ctx, "account", store.Row{"id": "shared", "value": event}, store.Conflict{
		Action: store.ConflictUpdate, Update: func(row store.Row) (store.Row, error) {
			return store.Row{"value": row["value"].(string) + " " + event}, nil
		},
	})
	return err
}

func testOmnichainLiveFactoryLogFork(t *testing.T, backend string, replacementBirth map[uint64]int) {
	t.Helper()
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	branches := newFactoryLogBranches(t, replacementBirth)
	var calls []string
	handler := func(_ string) indexing.Handler {
		return func(ctx context.Context, a *indexing.HandlerArgs) error { return recordFactoryPing(ctx, a, &calls) }
	}
	build := omniFactoryBuild(t, branches.sources, handler, map[uint64]bool{101: true, 202: true}, 50, 3)
	f := omnichainSharedFixture(t, backend, build)
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), FactorySources: true, SourceCheckpoints: true, BuildID: "omni-live-factory-fork", OpenID: "first", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
	var r *RuntimeRunner
	var forked bool
	reorgs := map[uint64]bool{}
	old := branches.ordered()
	o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
		switch e.Type {
		case "ready":
			if forked {
				return nil
			}
			if !slices.Equal(calls, old) {
				return fmt.Errorf("original callbacks %v, want %v", calls, old)
			}
			if err := checkOmnichainShared(ctx, r, strings.Join(old, " ")); err != nil {
				return err
			}
			if err := branches.replace(t); err != nil {
				return err
			}
			forked = true
		case "reorg":
			at, err := checkpoint.Decode(e.Head.Checkpoint)
			if err != nil || at.BlockNumber != 1 || !forked || replacementBirth[e.ChainID] == 0 || reorgs[e.ChainID] {
				return fmt.Errorf("unexpected reorg %+v", e)
			}
			reorgs[e.ChainID] = true
		}
		return nil
	}
	for pass := 0; pass < 2; pass++ {
		if pass == 1 {
			o.OpenID = "cold"
			o.Live.OnProgress = nil
			calls = nil
		}
		r = runtimeOpen(t, backend, o)
		result, err := r.Run(ctx)
		if err != nil || !result.Completed || !result.Ready || result.Recovered != (pass == 1) || !forked || len(reorgs) == 0 {
			t.Fatalf("pass %d result %+v, fork/reorg %t/%v: %v", pass, result, forked, reorgs, err)
		}
		if pass == 0 && !slices.Equal(calls, slices.Concat(old, branches.ordered())) {
			t.Fatalf("callback sequence %v, want original %v followed by canonical replay %v", calls, old, branches.ordered())
		}
		if pass == 1 && len(calls) != 0 {
			t.Fatalf("finalized callbacks repeated on reopen: %v", calls)
		}
		branches.checkFinal(t, ctx, r)
		if err := r.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	branches.checkCache(t, f)
}

func (branches *factoryLogBranches) checkFinal(t *testing.T, ctx context.Context, r *RuntimeRunner) {
	t.Helper()
	if err := checkOmnichainShared(ctx, r, strings.Join(branches.ordered(), " ")); err != nil {
		t.Fatal(err)
	}
	c, err := r.Control(ctx)
	if err != nil || len(c.ReplayTargets) != 0 || c.OrderedCheckpoint != c.OrderedSafeCheckpoint {
		t.Fatalf("final control %+v: %v", c, err)
	}
	for _, id := range []uint64{101, 202} {
		block := branches.nodes[id].call("eth_getBlockByNumber", "0x5", false).(map[string]any)
		head := c.Cursors[id]
		cp, err := checkpoint.Decode(head.Checkpoint)
		if err != nil || cp.BlockNumber != 5 || head.Hash != block["hash"] {
			t.Fatalf("chain %d final cursor %+v, block %v: %v", id, head, block["hash"], err)
		}
	}
}

func (branches *factoryLogBranches) checkCache(t *testing.T, f finiteFixture) {
	t.Helper()
	cache := f
	cache.options.Owned.Storage.BusinessDirectory = f.options.Owned.Storage.SyncDirectory
	managedInspect(t, cache, func(db store.Backend) {
		table := schema.Quote(f.options.Owned.Storage.SyncNamespace+"_rpc_1") + ".factory_addresses"
		rows := managedRows(t, db, "SELECT chain_id::text,block_number::text,address FROM "+table)
		child, birth := factoryChild, "2"
		if height := branches.replacementBirth[101]; height != 0 {
			child, birth = factoryOther, fmt.Sprint(height)
		}
		if len(rows) != 1 || rows[0]["chain_id"] != "101" || rows[0]["block_number"] != birth || rows[0]["address"] != child {
			t.Fatalf("final cached factory registrations: %v", rows)
		}
	})
}

// The height request still identifies the committed header even though an
// archive no longer answers the hash request used to restore its child set.
type missingFactoryCursor struct {
	*rpc.Client
	hidden    *atomic.Pointer[store.ManagedLiveHead]
	failProbe *atomic.Bool
}

func (r missingFactoryCursor) Call(ctx context.Context, method string, params, out any) error {
	if h := r.hidden.Load(); h != nil {
		if method == "eth_getBlockByHash" && params.([]any)[0] == h.Hash {
			return json.Unmarshal([]byte("null"), out)
		}
		if method == "eth_getBlockByNumber" {
			at, err := checkpoint.Decode(h.Checkpoint)
			if err != nil {
				return err
			}
			if params.([]any)[0] == fmt.Sprintf("0x%x", at.BlockNumber) && r.failProbe.Swap(false) {
				return &rpc.HTTPStatusError{StatusCode: 503}
			}
		}
	}
	return r.Client.Call(ctx, method, params, out)
}

func TestOmnichainFactoryMissingCanonicalHash(t *testing.T) {
	times := []int{10, 20, 30, 40}
	nodes := map[uint64]omniFactoryNode{
		101: mineOmniFactory(t, 101, 2, factoryChild, factoryOther, times, true),
		202: mineOmniFactory(t, 202, 2, factoryOther, factoryChild, times, true),
	}
	for _, wantRetries := range []int{0, 1} {
		t.Run(fmt.Sprintf("retries_%d", wantRetries), func(t *testing.T) {
			continuousRoot(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			build := omniFactoryBuild(t, nodes, func(string) indexing.Handler { return finiteIncrement }, map[uint64]bool{101: true, 202: true}, 50, 3)
			f := newManagedFiniteFixture(t, "postgres", build)
			var hidden atomic.Pointer[store.ManagedLiveHead]
			var failProbe atomic.Bool
			var r *RuntimeRunner
			var before store.ManagedLiveControl
			retries := 0
			o := RuntimeOptions{Historical: runtimeFixtureInput(f), FactorySources: true, SourceCheckpoints: true, BuildID: "canonical-factory", OpenID: "first", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond, RetryInterval: time.Millisecond}}
			o.Requesters = func(context.Context, uint64) ([]rpc.Requester, error) {
				a, b := rpc.New(nodes[101].url), rpc.New(nodes[202].url)
				return []rpc.Requester{missingFactoryCursor{a, &hidden, &failProbe}, b}, nil
			}
			o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
				switch e.Type {
				case "ready":
					var err error
					before, err = r.Control(ctx)
					if err != nil {
						return err
					}
					head := before.Cursors[101]
					failProbe.Store(wantRetries != 0)
					hidden.Store(&head)
				case "fetch-retry":
					retries++
				case "reorg":
					return fmt.Errorf("unchanged chain rewound to %+v", e.Head)
				}
				return nil
			}
			r = runtimeOpen(t, "postgres", o)
			result, err := r.Run(ctx)
			head := hidden.Load()
			if head == nil || err == nil || !strings.Contains(err.Error(), "retained runtime block "+head.Hash+" unavailable") || result.Ready || result.Completed {
				t.Fatalf("unavailable canonical header: result %+v, error %v", result, err)
			}
			if retries != wantRetries {
				t.Fatalf("got %d fetch retries, want %d", retries, wantRetries)
			}
			after, err := r.Control(ctx)
			if err != nil || after.Serving || !maps.Equal(after.Cursors, before.Cursors) || after.OrderedCheckpoint != before.OrderedCheckpoint || len(after.ReplayTargets) != 0 {
				t.Fatalf("canonical progress after archive failure %+v: %v", after, err)
			}
		})
	}
}
