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
	"github.com/ysh0566/ponder-go/indexing"
	source "github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestRuntimeOmnichainFinalizedPrefix(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			ctx := t.Context()
			node := newContinuousRPC(t, 4)
			var calls []string
			handler := indexing.Handler(func(ctx context.Context, args *indexing.HandlerArgs) error {
				n, err := continuousNumber(args)
				if err != nil {
					return err
				}
				event := fmt.Sprintf("%d/%d", finiteChain(args), n)
				pk := store.Row{"id": "order"}
				row, err := args.Context.DB.Find(ctx, "account", pk)
				if err != nil {
					return err
				}
				if row == nil {
					_, err = args.Context.DB.InsertOne(ctx, "account", store.Row{"id": "order", "value": event}, store.Conflict{})
				} else {
					_, err = args.Context.DB.Update(ctx, "account", pk, store.Row{"value": row["value"].(string) + "," + event})
				}
				calls = append(calls, event)
				return err
			})
			build := omnichainRuntimeBuild(t, node.p, 4, handler)
			for _, chain := range build.Executable().Chains {
				chain["reorgWindow"] = uint64(0)
			}
			fixture := newManagedFiniteFixture(t, backend, build)
			omnichainGoldenStorage(&fixture)
			opts := RuntimeOptions{Historical: runtimeFixtureInput(fixture), BuildID: "finalized-prefix", OmnichainFinalizedPrefix: true}
			opts.Historical.QuerySize = 1
			for i, stage := range []struct {
				one, two uint64
				done     bool
				events   []string
				value    string
			}{
				{1, 4, false, []string{"1/1"}, "1/1"},
				{1, 4, false, nil, "1/1"},
				{3, 4, false, []string{"2/1", "1/2", "2/2", "1/3"}, "1/1,2/1,1/2,2/2,1/3"},
				{4, 4, true, []string{"2/3", "1/4", "2/4"}, "1/1,2/1,1/2,2/2,1/3,2/3,1/4,2/4"},
				{4, 4, true, nil, "1/1,2/1,1/2,2/2,1/3,2/3,1/4,2/4"},
			} {
				node.mu.Lock()
				node.latest[1], node.latest[2] = stage.one, stage.two
				node.mu.Unlock()
				opts.OpenID = fmt.Sprintf("prefix-%d", i)
				calls = nil
				activated := false
				opts.OnActivated = func(context.Context) error { activated = true; return nil }
				r := runtimeOpen(t, backend, opts)
				result, err := r.Run(ctx)
				if err != nil || result.Ready != stage.done || result.Completed != stage.done || activated != stage.done || result.Recovered != (i > 0) || !slices.Equal(calls, stage.events) {
					t.Fatalf("opening %d: %+v, callbacks %v, error %v", i, result, calls, err)
				}
				control, err := r.Control(ctx)
				if err != nil || control.Serving != stage.done || control.SafeOrdinal != control.Tail {
					t.Fatalf("opening %d: control %+v, error %v", i, control, err)
				}
				for _, id := range []uint64{1, 2} {
					p, err := checkpoint.Decode(store.ManagedLiveCursorCheckpoint(control, id))
					want := stage.one
					if id == 2 && !stage.done {
						want--
					}
					// Before chain 2's first callback its durable cursor is the
					// inclusive start. Both its number and its Down position matter.
					if err != nil || p.BlockNumber != max(1, want) || store.ManagedLiveReachedBlock(control, id, p.BlockNumber) != (want != 0) {
						t.Fatalf("opening %d: cursor %d is %+v: %v", i, id, p, err)
					}
				}
				if !stage.done {
					if err := r.domains.ActivateRuntime(ctx, "premature-activation", control.Cursors); !errors.Is(err, store.ErrManagedLivePendingActions) {
						t.Fatalf("opening %d: premature direct activation: %v", i, err)
					}
				}
				if err := r.Close(ctx); err != nil {
					t.Fatal(err)
				}
				managedInspect(t, fixture, func(db store.Backend) {
					rows := managedRows(t, db, "SELECT value FROM "+schema.Quote(fixture.options.Owned.Storage.BusinessNamespace)+".account WHERE id='order'")
					if len(rows) != 1 || rows[0]["value"] != stage.value {
						t.Fatalf("opening %d: durable order %v, want %s", i, rows, stage.value)
					}
				})
			}
		})
	}
}

func TestRuntimeOmnichainFinalizedPrefixLogs(t *testing.T) {
	golden := loadOmniLogsGolden(t)
	var logs []omniLogsEvent
	for _, ev := range omniLogsNamedCase(t, golden, "default").Snapshots[0].Calls {
		if !strings.Contains(ev.Key, ":block:") {
			logs = append(logs, ev)
		}
	}
	if len(logs) != 32 {
		t.Fatalf("original snapshot has %d log callbacks", len(logs))
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			continuousRoot(t)
			var slow atomic.Uint64
			slow.Store(3)
			p, _ := omniLogsRPCWithSelectors(t, golden, nil, func(id uint64, selector string) string {
				if selector == "latest" {
					if id == 2 {
						return fmt.Sprintf("0x%x", slow.Load())
					}
					return "0x3"
				}
				return selector
			})
			var expected []omniLogsEvent
			var calls []string
			var fault string
			failure := errors.New("stop inside log callback")
			handlers := omniLogsHandlers(func() []omniLogsEvent { return expected }, &calls, func(key string) error {
				if key == fault {
					return failure
				}
				return nil
			})
			// Chain 1 checks uncached logs on its own RPC. Chain 2 uses the sync store.
			build := omniLogsBuildWithSetup(t, golden, p, handlers, 1, 3, false, nil, 1)
			f := newManagedFiniteFixture(t, dialect, build)
			omnichainGoldenStorage(&f)
			opts := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "partial-logs", OmnichainFinalizedPrefix: true}
			opts.Historical.QuerySize = 1
			for i, stage := range []struct {
				slow                     uint64
				from, attempted, durable int
				fault                    string
			}{
				{1, 0, 8, 8, ""},
				{2, 8, 10, 8, logs[9].Key},
				{2, 8, 16, 16, ""},
				{3, 16, 32, 32, ""},
			} {
				slow.Store(stage.slow)
				expected, calls, fault = logs[stage.from:stage.attempted], nil, stage.fault
				opts.OpenID = fmt.Sprintf("log-prefix-%d", i)
				r := runtimeOpen(t, dialect, opts)
				out, err := r.Run(t.Context())
				if stage.fault != "" {
					if err == nil || !strings.Contains(err.Error(), failure.Error()) {
						t.Fatalf("opening %d: expected injected failure, got %v", i, err)
					}
				} else if err != nil {
					t.Fatalf("opening %d: %v", i, err)
				}
				done := stage.durable == len(logs)
				if out.Ready != done || out.Completed != done || len(calls) != len(expected) {
					t.Fatalf("opening %d: %+v calls %v", i, out, calls)
				}
				c, err := r.Control(t.Context())
				if err != nil || c.Serving != done || (len(c.LogOnlyScanHeads) != 0) != done {
					t.Fatalf("opening %d: unexpected scan heads or serving state %+v: %v", i, c, err)
				}
				if err := r.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				keys := make([]string, 0, stage.durable)
				for _, ev := range logs[:stage.durable] {
					keys = append(keys, ev.Key)
				}
				managedInspect(t, f, func(db store.Backend) {
					rows := managedRows(t, db, "SELECT value FROM "+schema.Quote(f.options.Owned.Storage.BusinessNamespace)+".account WHERE id='shared'")
					if len(rows) != 1 || rows[0]["value"] != strings.Join(keys, "|") {
						t.Fatalf("opening %d: unexpected committed callbacks: %v", i, rows)
					}
				})
			}
		})
	}
}

func TestRuntimeOmnichainFinalizedPrefixAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, want string
	}{
		{"poll", "OmnichainFinalizedPrefix"},
		{"live", "OmnichainFinalizedPrefix"},
		{"other-ordering", "OmnichainFinalizedPrefix"},
		{"future-start", "start block 3 exceeds chain finality"},
		{"unfinalized-start", "start block 3 exceeds chain finality"},
		{"future-setup-at-end", "setup block exceeds chain finality"},
		{"setup-after-peer", "exceeds global finalized watermark"},
		{"invalid-peer", "chain 2 end block 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opening atomic.Bool
			g := loadOmniLogsGolden(t)
			p, _ := omniLogsRPCWithSelectors(t, g, nil, func(id uint64, selector string) string {
				if opening.Load() {
					slow := uint64(1)
					if tc.name == "setup-after-peer" {
						slow = 2
					}
					if selector == "latest" && tc.name == "unfinalized-start" {
						return "0x3"
					}
					if selector == "latest" && id == slow {
						return "0x2"
					}
					if tc.name == "invalid-peer" && id == 2 && selector == "0x3" {
						return "0x2"
					}
				}
				return selector
			})
			unexpected := indexing.Handler(func(context.Context, *indexing.HandlerArgs) error { return errors.New("unexpected callback") })
			start := uint64(1)
			var setup map[string]any
			switch tc.name {
			case "future-start", "unfinalized-start":
				start = 3
			case "future-setup-at-end", "setup-after-peer":
				setup = map[string]any{"one": map[string]any{"startBlock": 3}}
			}
			handlers := map[string]indexing.Handler{"A": unexpected, "B": unexpected, "block": unexpected, "setup": unexpected}
			build := omniLogsBuildWithSetup(t, g, p, handlers, start, 3, true, setup)
			opts := RuntimeOptions{Historical: Options{Build: build}, BuildID: "prefix-admission", OpenID: "one", OmnichainFinalizedPrefix: true}
			switch tc.name {
			case "poll":
				opts.OmnichainFinalityPollInterval = time.Second
			case "live":
				opts.Live = &RuntimeLiveOptions{}
			case "unfinalized-start":
				build.Executable().Chains[0]["reorgWindow"] = uint64(1)
			case "other-ordering":
				build.Executable().Ordering = "multichain"
			}
			opening.Store(true)
			_, err := openRuntime(t.Context(), opts, func(context.Context, store.IndependentStorageOptions, store.ManagedLiveRuntimeOptions) (*store.ManagedLiveDomains, error) {
				t.Fatal("invalid snapshot opened storage")
				return nil, nil
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

func TestRuntimeOmnichainFinalizedPrefixApplicationResult(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			node := newContinuousRPC(t, 2)
			calls := 0
			build := omnichainRuntimeBuild(t, node.p, 2, func(context.Context, *indexing.HandlerArgs) error {
				calls++
				return nil
			})
			for _, chain := range build.Executable().Chains {
				chain["reorgWindow"] = uint64(0)
			}
			f := newManagedFiniteFixture(t, backend, build)
			omnichainGoldenStorage(&f)
			opts := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "app-prefix-readiness", OmnichainFinalizedPrefix: true}
			for _, head := range []uint64{1, 2} {
				node.mu.Lock()
				node.latest[1] = head
				node.mu.Unlock()
				opts.OpenID = fmt.Sprintf("head-%d", head)
				r := runtimeOpen(t, backend, opts)
				var worker source.ApplicationIndexerWithResult = r
				var notifications []bool
				caughtUp, err := worker.RunIndexingWithResult(t.Context(), func(v bool) { notifications = append(notifications, v) })
				want := head == 2
				if err != nil || caughtUp != want || !slices.Equal(notifications, []bool{false, want}) {
					t.Fatalf("head %d: caughtUp=%v readiness=%v err=%v", head, caughtUp, notifications, err)
				}
				serving, err := r.Ready(t.Context())
				if err != nil || serving != want || (!want && calls != 1) || (want && calls != 4) {
					t.Fatalf("head %d: durable readiness=%v calls=%d err=%v", head, serving, calls, err)
				}
				if err := r.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
