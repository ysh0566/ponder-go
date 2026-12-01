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
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestRuntimeOmnichainLiveMultiChain(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			node := newContinuousRPC(t, 2)
			node.latest[1] = 4
			var callbacks []string
			var r *RuntimeRunner
			registry := metrics.New()
			run, cancel := context.WithTimeout(metrics.WithRealtime(t.Context(), registry), 4*time.Minute)
			defer cancel()
			build := sharedOmnichainBlocks(t, node, 2, `{"one":{"endBlock":5},"two":{"endBlock":6}}`, &callbacks)
			fixture := omnichainSharedFixture(t, backend, build)
			o := RuntimeOptions{Historical: runtimeFixtureInput(fixture), BuildID: "go-ordered-live", OpenID: "one", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond, RetryInterval: time.Millisecond}}
			read := func(want string) error { return checkOmnichainShared(run, r, want) }
			prefix := "1.1 2.1 1.2 2.2"
			original := prefix + " 1.3 2.3 1.4"
			replayed := prefix + " 1.3 1.4r 2.3 2.4 1.5r 2.5 2.6"
			advanced, forked, reorged := false, false, false
			o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
				switch e.Type {
				case "ready":
					if !advanced {
						if err := read(prefix); err != nil {
							return err
						}
						node.setLatest(4)
						advanced = true
					}
				case "block":
					at, _ := checkpoint.Decode(e.Head.Checkpoint)
					if !forked && at.ChainID == 1 && at.BlockNumber == 4 {
						if err := read(original); err != nil {
							return err
						}
						node.fork(1, 4)
						node.setLatest(8)
						forked = true
					}
				case "reorg":
					if err := read(prefix + " 1.3"); err != nil {
						return err
					}
					reorged = true
				}
				return nil
			}
			waits := 0
			o.Live.Wait = func(ctx context.Context, _ time.Duration) error {
				waits++
				if waits > 12 {
					return fmt.Errorf("no progress after %d polls, callbacks %v", waits, callbacks)
				}
				return ctx.Err()
			}
			r = runtimeOpen(t, backend, o)
			result, err := r.Run(run)
			if err != nil || !advanced || !reorged || !result.Completed || !result.Ready || result.HistoricalBlocks == 0 || result.LiveBlocks == 0 {
				t.Fatalf("result %+v, callbacks %v: %v", result, callbacks, err)
			}
			body, err := registry.Collect(run)
			if err != nil {
				t.Fatal(err)
			}
			// Only A4 on the original branch and B2 were polled heads at commit.
			for _, name := range []string{"ponder_realtime_latency", "ponder_realtime_block_arrival_latency"} {
				for _, chain := range []string{"one", "two"} {
					if !strings.Contains(body, fmt.Sprintf("%s_count{chain=%q} 1\n", name, chain)) {
						t.Fatalf("unexpected head count for %s/%s", name, chain)
					}
				}
			}
			transcript := strings.Fields(original + " 1.4r 2.3 2.4 1.5r 2.5 2.6")
			if !slices.Equal(callbacks, transcript) {
				t.Fatalf("callback sequence %v", callbacks)
			}
			if err = read(replayed); err != nil {
				t.Fatal(err)
			}
			c, err := r.Control(run)
			if err != nil || len(c.ReplayTargets) != 0 || c.OrderedCheckpoint != c.OrderedSafeCheckpoint {
				t.Fatalf("final control %+v: %v", c, err)
			}
			if err = r.Close(run); err != nil {
				t.Fatal(err)
			}
			o.OpenID = "reopen"
			o.Live.OnProgress = nil
			r = runtimeOpen(t, backend, o)
			result, err = r.Run(run)
			if err != nil || !result.Recovered || !result.Completed || !result.Ready || !slices.Equal(callbacks, transcript) {
				t.Fatalf("reopen %+v, callbacks %v: %v", result, callbacks, err)
			}
			if err = read(replayed); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func sharedOmnichainBlocks(t *testing.T, node *continuousRPC, window int, sources string, callbacks *[]string) *config.SourceIndexingBuild {
	t.Helper()
	raw := fmt.Sprintf(`{"ordering":"omnichain","chains":{"one":{"id":1,"rpc":%q,"reorgWindow":%d},"two":{"id":2,"rpc":%q,"reorgWindow":%d}},"blocks":{"Blocks":{"chain":%s,"startBlock":1,"interval":1}}}`, node.p.server.URL+"/1", window, node.p.server.URL+"/2", window, sources)
	return runtimeSourceBuild(t, raw, config.SourceIndexingFunction{Name: "Blocks:block", Fn: omnichainSharedHandler(node, callbacks)})
}

func omnichainSharedHandler(node *continuousRPC, callbacks *[]string) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		n, e := continuousNumber(a)
		if e != nil {
			return e
		}
		id := finiteChain(a)
		block, e := a.Event.BlockFields()
		if e != nil {
			return e
		}
		hash, e := block.Hash()
		if e != nil {
			return e
		}
		node.mu.Lock()
		replacement := node.forked[string(hash)]
		node.mu.Unlock()
		key := fmt.Sprintf("%d.%d", id, n)
		if replacement {
			key += "r"
		}
		row, e := a.Context.DB.Find(ctx, "account", store.Row{"id": "shared"})
		if e != nil {
			return e
		}
		if row == nil {
			_, e = a.Context.DB.InsertOne(ctx, "account", store.Row{"id": "shared", "value": key}, store.Conflict{})
		} else {
			_, e = a.Context.DB.Update(ctx, "account", store.Row{"id": "shared"}, store.Row{"value": row["value"].(string) + " " + key})
		}
		if e == nil {
			*callbacks = append(*callbacks, key)
		}
		return e
	}
}

func omnichainSharedFixture(t *testing.T, backend string, build *config.SourceIndexingBuild) finiteFixture {
	t.Helper()
	fixture := newManagedFiniteFixture(t, backend, build)
	fixture.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{Name: "account", PrimaryKey: []string{"id"}, Columns: []schema.Column{{Name: "id", Type: "text", NotNull: true}, {Name: "value", Type: "text", NotNull: true}}}}}
	return fixture
}

func checkOmnichainShared(run context.Context, r *RuntimeRunner, want string) error {
	reader := r.domains.BusinessReader()
	rows, err := reader.QueryReadOnlyInNamespace(run, reader.Namespace(), "SELECT value FROM account WHERE id='shared'")
	if err != nil {
		return err
	}
	if len(rows.Rows) != 1 || rows.Rows[0]["value"] != want {
		return fmt.Errorf("shared value want %q: %v", want, rows.Rows)
	}
	return nil
}

func TestRuntimeOmnichainLivePendingFork(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			node := newContinuousRPC(t, 2)
			// The old A3 follows B4. Its replacement shares A2's time and precedes B2.
			for n := uint64(3); n <= 32; n++ {
				node.canonical[1][n]["timestamp"] = fmt.Sprintf("0x%x", 1002+n)
			}
			var callbacks []string
			build := sharedOmnichainBlocks(t, node, 30, `{"one":{},"two":{}}`, &callbacks)
			fixture := omnichainSharedFixture(t, backend, build)
			var epochs []uint64
			o := RuntimeOptions{Requesters: runtimeFactory(node.p, &epochs), Historical: runtimeFixtureInput(fixture), BuildID: "pending-omnichain-fork", OpenID: "first", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond, RetryInterval: time.Millisecond}}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
			defer cancel()
			var r *RuntimeRunner
			stop := errors.New("interrupt after durable business rewind")
			var advanced, retried, forked, paused, interrupted bool
			polls := 0
			o.Live.Wait = func(ctx context.Context, _ time.Duration) error {
				polls++
				if polls > 16 {
					return fmt.Errorf("stalled with callbacks %v", callbacks)
				}
				return ctx.Err()
			}
			o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
				switch e.Type {
				case "ready":
					if !advanced {
						if err := checkOmnichainShared(ctx, r, "1.1 2.1 1.2"); err != nil {
							return err
						}
						node.setLatest(4)
						node.mu.Lock()
						node.failLatest[1]++
						node.mu.Unlock()
						advanced = true
					}
				case "fetch-retry":
					ready, err := r.Ready(ctx)
					if err != nil || ready {
						return fmt.Errorf("readiness during outage %t: %v", ready, err)
					}
					retried = true
				case "block":
					at, _ := checkpoint.Decode(e.Head.Checkpoint)
					if !forked && at.ChainID == 2 && at.BlockNumber == 3 {
						node.fork(1, 3)
						forked = true
					}
				case "paused":
					ready, err := r.Ready(ctx)
					if err != nil || ready {
						return fmt.Errorf("readiness before rollback %t: %v", ready, err)
					}
					paused = true
					return checkOmnichainShared(ctx, r, "1.1 2.1 1.2 2.2 2.3 2.4")
				case "reorg":
					return errors.New("reorg completed before the business interruption")
				}
				return nil
			}
			o.Live.OnDurableReorg = func(_ context.Context, stage store.ManagedLiveDomainStage) error {
				if stage.Phase == "business" {
					interrupted = true
					return stop
				}
				return nil
			}
			r = runtimeOpen(t, backend, o)
			result, err := r.Run(ctx)
			if !errors.Is(err, stop) || result.Ready || !advanced || !retried || !forked || !paused || !interrupted {
				t.Fatalf("first run %+v, progress %t/%t/%t/%t/%t, callbacks %v: %v", result, advanced, retried, forked, paused, interrupted, callbacks, err)
			}
			if err = checkOmnichainShared(ctx, r, "1.1 2.1 1.2"); err != nil {
				t.Fatal(err)
			}
			if err = r.Close(ctx); err != nil {
				t.Fatal(err)
			}
			o.OpenID = "recovered"
			o.Live.OnDurableReorg = nil
			node.setLatest(6)
			o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
				if e.Type == "ready" {
					if err := checkOmnichainShared(ctx, r, "1.1 2.1 1.2 1.3r 2.2 2.3 1.4r 2.4 1.5r 2.5 1.6r"); err != nil {
						return err
					}
					return stop
				}
				return nil
			}
			r = runtimeOpen(t, backend, o)
			result, err = r.Run(ctx)
			if !result.Recovered || !errors.Is(err, stop) || slices.Contains(callbacks, "1.3") {
				t.Fatalf("reopen %+v, callbacks %v: %v", result, callbacks, err)
			}
		})
	}
}

func TestRuntimeOmnichainLiveLogs(t *testing.T) {
	testRuntimeOmnichainLiveLogs(t, false)
}

func TestRuntimeOmnichainLiveLogOnlyHistory(t *testing.T) {
	testRuntimeOmnichainLiveLogs(t, true)
}

func testRuntimeOmnichainLiveLogs(t *testing.T, seed bool) {
	t.Helper()
	g := loadOmniLogOnlyGolden(t)[0]
	if g.Name != "small" {
		t.Fatal("expected two-chain log oracle")
	}
	want := g.Data.Cases[0].Snapshots[0]
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			var advanced atomic.Bool
			node, counts := omniLogsRPCWithSelectors(t, g.Data, nil, func(_ uint64, number string) string {
				if number == "latest" && !advanced.Load() {
					return "0x1"
				}
				return number
			})
			var calls []string
			handlers := omniLogsHandlers(func() []omniLogsEvent { return want.Calls }, &calls, nil)
			build := omniLogsBuildWithSetup(t, g.Data, node, handlers, 1, 3, false, nil, 2)
			fixture := newManagedFiniteFixture(t, backend, build)
			omnichainGoldenStorage(&fixture)
			var epochs []uint64
			o := RuntimeOptions{Historical: runtimeFixtureInput(fixture), BuildID: "omni-live-logs", OpenID: "one", Requesters: runtimeFactory(node, &epochs), Live: &RuntimeLiveOptions{}}
			o.Live.Wait = func(ctx context.Context, _ time.Duration) error {
				if advanced.Swap(true) {
					return errors.New("failed to drain the final log range")
				}
				return ctx.Err()
			}
			r := runtimeOpen(t, backend, o)
			if seed {
				noop := func(context.Context, *indexing.HandlerArgs) error { return nil }
				prior := omniLogsBuildRange(t, g.Data, node, map[string]indexing.Handler{"A": noop, "B": noop}, 1, 1, false)
				donorFixture := newManagedFiniteFixture(t, backend, prior)
				omnichainGoldenStorage(&donorFixture)
				donor := runtimeOpen(t, backend, RuntimeOptions{Historical: runtimeFixtureInput(donorFixture), SourceCheckpoints: true, BuildID: "old-logs", OpenID: "first", Requesters: runtimeFactory(node, new([]uint64))})
				if result, err := donor.Run(t.Context()); err != nil || !result.Completed {
					t.Fatalf("donor %+v: %v", result, err)
				}
				if err := r.SeedFinalizedLogs(t.Context(), donor, 1); err != nil {
					t.Fatal(err)
				}
				if err := donor.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				counts.mu.Lock()
				counts.LogRanges = make(map[uint64][][2]uint64)
				counts.mu.Unlock()
			}
			result, err := r.Run(t.Context())
			if err != nil || !result.Completed || !result.Ready || result.HistoricalBlocks == 0 || result.LiveBlocks == 0 || len(calls) != len(want.Calls) {
				t.Fatalf("result %+v, %d callbacks: %v", result, len(calls), err)
			}
			if seed {
				counts.mu.Lock()
				ranges := counts.LogRanges
				counts.LogRanges = nil
				counts.mu.Unlock()
				atOne := make(map[uint64]int)
				for chain, requests := range ranges {
					for _, span := range requests {
						if span[0] <= 1 && 1 <= span[1] {
							atOne[chain]++
						}
					}
				}
				if atOne[1] != 0 || atOne[2] == 0 {
					t.Fatalf("height 1 log requests on seeded and uncached chains: %v, ranges %v", atOne, ranges)
				}
			}
			if err = r.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertOmniLogsRows(t, fixture, want)
		})
	}
}

func TestRuntimeOmnichainLiveInvalidTime(t *testing.T) {
	continuousRoot(t)
	node := newContinuousRPC(t, 2)
	var calls []string
	build := sharedOmnichainBlocks(t, node, 30, `{"one":{},"two":{}}`, &calls)
	f := omnichainSharedFixture(t, "postgres", build)
	var epochs []uint64
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "invalid-head-time", OpenID: "one", Requesters: runtimeFactory(node.p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
	o.Live.OnProgress = func(_ context.Context, e RuntimeLiveProgress) error {
		if e.Type == "ready" {
			node.mu.Lock()
			node.canonical[1][3]["timestamp"] = node.canonical[1][1]["timestamp"]
			node.latest[1], node.latest[2] = 4, 4
			node.mu.Unlock()
		}
		return nil
	}
	r := runtimeOpen(t, "postgres", o)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	result, err := r.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "precedes its parent") || result.Ready || slices.Contains(calls, "1.3") {
		t.Fatalf("inconsistent parent timestamp, result %+v, callbacks %v: %v", result, calls, err)
	}
}
