package historical

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestRuntimeIsolatedPartialRPCOutage(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		for _, fault := range []string{"gap", "logs"} {
			t.Run(backend+"/"+fault, func(t *testing.T) {
				testIsolatedPartialRPC(t, backend, fault)
			})
		}
	}
}

func testIsolatedPartialRPC(t *testing.T, backend, fault string) {
	t.Helper()
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	node := newContinuousRPC(t, 1)
	var unavailable atomic.Bool
	var failures, latestOK, canceledReads atomic.Uint32
	retried := make(chan struct{}, 1)
	node.mu.Lock()
	hashes := map[uint64]any{}
	for _, id := range []uint64{1, 2} {
		block := node.canonical[id][2]
		block["logsBloom"] = "0x" + strings.Repeat("f", 512)
		hashes[id] = block["hash"]
	}
	node.gate = func(ctx context.Context, id uint64, method string, args []any) error {
		if !unavailable.Load() || len(args) == 0 {
			return nil
		}
		if id == 1 && method == "eth_getBlockByNumber" && args[0] == "latest" {
			latestOK.Add(1)
		}
		target := method == "eth_getBlockByNumber" && args[0] == "0x2"
		if fault == "logs" {
			filter, _ := args[0].(map[string]any)
			target = method == "eth_getLogs" && filter["blockHash"] == hashes[id]
		}
		if !target {
			return nil
		}
		if id == 1 {
			failures.Add(1)
			select {
			case retried <- struct{}{}:
			default:
			}
			return errors.New("selected source request unavailable")
		}
		// This healthy response spans multiple failed reads on chain 1. It
		// must be able to finish on the same request while that outage persists.
		for range 3 {
			select {
			case <-ctx.Done():
				canceledReads.Add(1)
				return ctx.Err()
			case <-retried:
			}
		}
		return nil
	}
	node.mu.Unlock()
	raw := fmt.Sprintf(`{"ordering":"experimental_isolated","chains":{"one":{"id":1,"rpc":%q,"reorgWindow":20},"two":{"id":2,"rpc":%q,"reorgWindow":20}},"blocks":{"Blocks":{"chain":{"one":{},"two":{}},"startBlock":1,"endBlock":4,"interval":1}},"contracts":{"Emitter":{"chain":{"one":{},"two":{}},"address":"0x1111111111111111111111111111111111111111","abi":[{"type":"event","name":"Ping","inputs":[]}],"startBlock":1,"endBlock":4}}}`, node.p.server.URL+"/1", node.p.server.URL+"/2")
	calls := map[uint64][]uint64{}
	build := runtimeSourceBuild(t, raw, config.SourceIndexingFunction{Name: "Blocks:block", Fn: indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
		n, err := continuousNumber(a)
		if err != nil {
			return err
		}
		id := finiteChain(a)
		calls[id] = append(calls[id], n)
		_, err = a.Context.DB.InsertOne(ctx, "seen", store.Row{"chainId": id, "height": n}, store.Conflict{})
		return err
	})}, config.SourceIndexingFunction{Name: "Emitter:Ping", Fn: indexing.Handler(func(context.Context, *indexing.HandlerArgs) error { return errors.New("unexpected log") })})
	f := newManagedFiniteFixture(t, backend, build)
	f.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{Name: "seen", PrimaryKey: []string{"chain_id", "height"}, Columns: []schema.Column{{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true}, {Name: "height", Type: "integer", NotNull: true}}}}}
	var epochs []uint64
	started, advanced := false, false
	var retries int
	var r *RuntimeRunner
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "isolated-partial", OpenID: "first", Requesters: runtimeFactory(node.p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond, RetryInterval: 10 * time.Millisecond}}
	o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
		if e.Type == "fetch-retry" {
			if e.ChainID != 1 || canceledReads.Load() >= 3 {
				return fmt.Errorf("retry on chain %d, canceled healthy reads %d", e.ChainID, canceledReads.Load())
			}
			retries++
			node.mu.Lock()
			node.latest[2] = 4
			node.mu.Unlock()
			return nil
		}
		if e.Type != "block" {
			return nil
		}
		if !started && len(calls[1]) == 1 && len(calls[2]) == 1 {
			started = true
			unavailable.Store(true)
			node.mu.Lock()
			node.latest[1] = 4
			node.mu.Unlock()
		}
		cp, err := checkpoint.Decode(e.Head.Checkpoint)
		if err != nil {
			return err
		}
		if cp.ChainID == 2 && cp.BlockNumber == 4 {
			c, err := r.Control(ctx)
			if err != nil {
				return err
			}
			ready, err := r.Ready(ctx)
			if err != nil {
				return err
			}
			if ready || c.Serving || !unavailable.Load() || latestOK.Load() == 0 || failures.Load() < 3 || len(calls[1]) != 1 || c.Cursors[2] != e.Head {
				return fmt.Errorf("peer progress during partial outage: ready=%v failures=%d cursors=%v", ready, failures.Load(), c.Cursors)
			}
			advanced = true
			unavailable.Store(false)
		}
		return nil
	}
	r = runtimeOpen(t, backend, o)
	out, err := r.Run(ctx)
	if err != nil || !out.Completed || !out.Ready || !advanced || retries == 0 {
		t.Fatalf("result %+v, retries %d calls %v: %v", out, retries, calls, err)
	}
	reader := r.domains.BusinessReader()
	rows, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT chain_id::text AS chain,height::text AS height FROM seen ORDER BY chain_id,height")
	if err != nil || len(rows.Rows) != 8 {
		t.Fatalf("business rows %v: %v", rows.Rows, err)
	}
	for i, row := range rows.Rows {
		if row["chain"] != fmt.Sprint(i/4+1) || row["height"] != fmt.Sprint(i%4+1) {
			t.Fatalf("wrong row %d: %v", i, row)
		}
	}
	for _, id := range []uint64{1, 2} {
		if !slices.Equal(calls[id], []uint64{1, 2, 3, 4}) {
			t.Fatalf("chain %d callback heights %v", id, calls[id])
		}
	}
}
