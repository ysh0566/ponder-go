package historical

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

// Chain one has a five-minute polling interval and receives one notification.
// Chain two loses its subscription and advances twice by polling canonical RPC.
func TestRuntimeHeadNotifications(t *testing.T) {
	for _, order := range []schema.Ordering{schema.Multichain, schema.Isolated} {
		for _, backend := range []string{"postgres", "pglite"} {
			t.Run(string(order)+"/"+backend, func(t *testing.T) { testRuntimeHeadNotifications(t, order, backend) })
		}
	}
}

func testRuntimeHeadNotifications(t *testing.T, order schema.Ordering, backend string) {
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	node := newContinuousRPC(t, 1)
	var connected [2]sync.Once
	up := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	notify := make(chan struct{})
	upgrader := websocket.Upgrader{}
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		var sub struct {
			ID     int
			Method string
			Params []string
		}
		if err := ws.ReadJSON(&sub); err != nil || sub.Method != "eth_subscribe" || len(sub.Params) != 1 || sub.Params[0] != "newHeads" {
			t.Errorf("subscription %+v: %v", sub, err)
			return
		}
		if err := ws.WriteJSON(map[string]any{"jsonrpc": "2.0", "id": sub.ID, "result": "sub"}); err != nil {
			return
		}
		if req.URL.Path == "/2" {
			reason := websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "subscription unavailable")
			_ = ws.WriteControl(websocket.CloseMessage, reason, time.Now().Add(time.Second))
			connected[1].Do(func() { close(up[1]) })
			return
		}
		connected[0].Do(func() { close(up[0]) })
		select {
		case <-notify:
		case <-ctx.Done():
			return
		}
		// An untrusted notification only wakes the worker. The canonical head is 4.
		head := map[string]any{"number": "0xff", "hash": "untrusted"}
		err = ws.WriteJSON(map[string]any{
			"jsonrpc": "2.0", "method": "eth_subscription",
			"params": map[string]any{"subscription": "sub", "result": head},
		})
		if err == nil {
			_, _, _ = ws.ReadMessage()
		}
	}))
	defer gateway.Close()
	wsURL := "ws" + strings.TrimPrefix(gateway.URL, "http")
	cfg := fmt.Sprintf(`{
		"ordering": %q,
		"chains": {
			"one": {"id":1, "rpc":%q, "ws":%q, "pollingInterval":300000, "reorgWindow":600},
			"two": {"id":2, "rpc":%q, "ws":%q, "pollingInterval":150, "reorgWindow":600}
		},
		"blocks": {"Blocks":{"chain":{"one":{},"two":{}},"startBlock":1,"endBlock":4,"interval":1}}
	}`, order, node.p.server.URL+"/1", wsURL+"/1", node.p.server.URL+"/2", wsURL+"/2")
	handler := indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
		n, err := continuousNumber(a)
		if err != nil {
			return err
		}
		_, err = a.Context.DB.InsertOne(ctx, "seen", store.Row{"chainId": int(finiteChain(a)), "height": int(n)}, store.Conflict{})
		return err
	})
	b := runtimeSourceBuild(t, cfg, config.SourceIndexingFunction{Name: "Blocks:block", Fn: handler})
	f := newManagedFiniteFixture(t, backend, b)
	f.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{
		Name: "seen", PrimaryKey: []string{"chain_id", "height"},
		Columns: []schema.Column{
			{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true},
			{Name: "height", Type: "integer", NotNull: true},
		},
	}}}
	commits := make(chan [2]uint64, 12)
	opts := RuntimeOptions{BuildID: "live-head-notifications", OpenID: "first", Historical: runtimeFixtureInput(f), Live: &RuntimeLiveOptions{}}
	opts.OnCommitted = func(_ context.Context, g RuntimeCommit) error {
		at, err := checkpoint.Decode(g.Head.Checkpoint)
		if err != nil {
			return err
		}
		commits <- [2]uint64{g.ChainID, at.BlockNumber}
		return nil
	}
	// Exercise the public clock override together with WS on PostgreSQL. PGlite
	// uses the built-in timer. Both paths must keep the two chains independent.
	var waits sync.Map
	if backend == "postgres" {
		opts.Live.Wait = func(wait context.Context, d time.Duration) error {
			switch d {
			case 5 * time.Minute, 150 * time.Millisecond:
				waits.Store(d, true)
			default:
				return fmt.Errorf("unexpected poll interval %v", d)
			}
			timer := time.NewTimer(d)
			defer timer.Stop()
			select {
			case <-wait.Done():
				return wait.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	r := runtimeOpen(t, backend, opts)
	done := make(chan struct{})
	var result RuntimeResult
	var runErr error
	go func() {
		defer close(done)
		result, runErr = r.Run(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	seen := map[[2]uint64]bool{}
	waitFor := func(id, n uint64) {
		t.Helper()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		for !seen[[2]uint64{id, n}] {
			select {
			case group := <-commits:
				seen[group] = true
			case <-done:
				t.Fatalf("runner stopped before chain %d block %d: %+v %v", id, n, result, runErr)
			case <-timer.C:
				t.Fatalf("waiting for chain %d block %d, have %v", id, n, seen)
			}
		}
	}
	for _, ch := range up {
		select {
		case <-ch:
		case <-done:
			t.Fatalf("runner failed during subscription: %v", runErr)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	waitFor(1, 1)
	waitFor(2, 1)
	for _, tip := range []uint64{2, 3, 4} {
		node.mu.Lock()
		node.latest[2] = tip
		node.mu.Unlock()
		waitFor(2, tip)
	}
	node.mu.Lock()
	node.latest[1] = 4
	node.mu.Unlock()
	close(notify)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("notification did not advance chain one")
	}
	if runErr != nil || !result.Completed || !result.Ready {
		t.Fatalf("result %+v, error %v", result, runErr)
	}
	if backend == "postgres" {
		for _, d := range []time.Duration{5 * time.Minute, 150 * time.Millisecond} {
			if _, ok := waits.Load(d); !ok {
				t.Errorf("did not observe source poll interval %s", d)
			}
		}
	}
	if err := r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	managedInspect(t, f, func(db store.Backend) {
		rows := managedRows(t, db, "SELECT chain_id, height FROM "+schema.Quote(f.options.Owned.Storage.BusinessNamespace)+".seen ORDER BY chain_id,height")
		if len(rows) != 8 {
			t.Fatalf("expected eight committed blocks, got %v", rows)
		}
		for i, row := range rows {
			if fmt.Sprint(row["chain_id"], "/", row["height"]) != fmt.Sprintf("%d/%d", i/4+1, i%4+1) {
				t.Fatalf("unexpected row %v", row)
			}
		}
	})
}

func TestRuntimeHeadSchedule(t *testing.T) {
	for _, tc := range []struct {
		raw            any
		override, want time.Duration
	}{
		{nil, 0, time.Second},
		{253.75, 0, 253 * time.Millisecond},
		{uint64(710), 0, 710 * time.Millisecond},
		{uint64(710), 17 * time.Millisecond, 17 * time.Millisecond},
	} {
		plan, err := newRuntimeHeadSchedule(indexing.Object{"name": "one", "pollingInterval": tc.raw, "ws": "ws://localhost"}, tc.override)
		if err != nil || plan.interval != tc.want || plan.ws != "ws://localhost" {
			t.Fatalf("schedule %+v: %+v %v", tc, plan, err)
		}
	}
	for _, bad := range []indexing.Object{{"pollingInterval": -1}, {"pollingInterval": 99}, {"pollingInterval": uint64(1) << 60}, {"ws": "https://localhost"}} {
		if _, err := newRuntimeHeadSchedule(bad, 0); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	heads := make(chan struct{}, 1)
	heads <- struct{}{}
	joined := false
	r := &RuntimeRunner{options: RuntimeOptions{Live: &RuntimeLiveOptions{}}}
	r.options.Live.Wait = func(clock context.Context, d time.Duration) error {
		<-clock.Done()
		joined = true
		return clock.Err()
	}
	if err := r.liveWait(ctx, time.Hour, heads); err != nil || !joined {
		t.Fatalf("head did not interrupt and join clock: %v", err)
	}
	failure := errors.New("clock failed")
	r.options.Live.Wait = func(context.Context, time.Duration) error { return failure }
	if err := r.liveWait(ctx, time.Hour, heads); !errors.Is(err, failure) {
		t.Fatalf("lost clock error: %v", err)
	}
}
