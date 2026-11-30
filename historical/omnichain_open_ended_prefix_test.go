package historical

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestRuntimeOmnichainOpenEndedPrefix(t *testing.T) {
	g := loadOmniLogsGolden(t)
	var expected []omniLogsEvent
	for _, event := range omniLogsNamedCase(t, g, "default").Snapshots[0].Calls {
		if strings.HasPrefix(event.Key, "1:") && strings.Contains(event.Key, ":block:") ||
			strings.HasPrefix(event.Key, "2:") && strings.Contains(event.Key, ":A:") ||
			strings.HasPrefix(event.Key, "2:1:B:") {
			expected = append(expected, event)
		}
	}
	if len(expected) != 15 {
		t.Fatalf("unexpected pinned fixture %v", omniLogsKeys(expected))
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			var peer atomic.Uint64
			peer.Store(1)
			p, _ := omniLogsRPCWithSelectors(t, g, nil, func(id uint64, selector string) string {
				if selector == "latest" {
					if id == 2 {
						return fmt.Sprintf("0x%x", peer.Load())
					}
					return "0x3"
				}
				return selector
			})
			var want []omniLogsEvent
			var calls []string
			handlers := omniLogsHandlers(func() []omniLogsEvent { return want }, &calls, nil)
			build := compileOmniLogsConfig(t, map[string]any{
				"ordering": "omnichain",
				"chains": map[string]any{
					"one": map[string]any{"id": 1, "rpc": p.server.URL + "/1", "reorgWindow": 0},
					"two": map[string]any{"id": 2, "rpc": p.server.URL + "/2", "reorgWindow": 0, "cacheRpcRequests": backend == "postgres"},
				},
				"blocks": map[string]any{"Blocks": map[string]any{"chain": "one", "startBlock": 1, "interval": 1}},
				"contracts": map[string]any{
					"TokenA": map[string]any{"abi": []any{g.ABIItem}, "address": g.Address, "chain": "two", "startBlock": 1},
					"TokenB": map[string]any{"abi": []any{g.ABIItem}, "address": g.Address, "chain": "two", "startBlock": 1, "endBlock": 1},
				},
			}, []config.SourceIndexingFunction{{Name: "Blocks:block", Fn: handlers["block"]}, {Name: "TokenA:Value", Fn: handlers["A"]}, {Name: "TokenB:Value", Fn: handlers["B"]}})
			f := newManagedFiniteFixture(t, backend, build)
			omnichainGoldenStorage(&f)
			opts := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "open-ended-prefix", OmnichainFinalizedPrefix: true}
			opts.Historical.QuerySize = 1
			opts.OnActivated = func(context.Context) error { return fmt.Errorf("open-ended job activated") }
			previous := 0
			for i, stage := range []struct {
				height uint64
				count  int
			}{{1, 8}, {1, 8}, {3, 14}, {4, 15}} {
				peer.Store(stage.height)
				opts.OpenID = fmt.Sprintf("snapshot-%d", i)
				want, calls = expected[previous:stage.count], nil
				r := runtimeOpen(t, backend, opts)
				out, err := r.Run(metrics.WithHistorical(t.Context(), metrics.New()))
				if err != nil || out.Ready || out.Completed || out.Recovered != (i > 0) || !slices.Equal(calls, omniLogsKeys(want)) {
					t.Fatalf("opening %d: %+v calls=%v want=%v err=%v", i, out, calls, omniLogsKeys(want), err)
				}
				control, err := r.Control(t.Context())
				if err != nil || control.Serving || control.Tail != control.SafeOrdinal {
					t.Fatalf("control %+v: %v", control, err)
				}
				if err := r.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				managedInspect(t, f, func(db store.Backend) {
					rows := managedRows(t, db, "SELECT value FROM "+schema.Quote(f.options.Owned.Storage.BusinessNamespace)+".account WHERE id='shared'")
					if len(rows) != 1 || rows[0]["value"] != strings.Join(omniLogsKeys(expected[:stage.count]), "|") {
						t.Fatalf("opening %d persisted %v", i, rows)
					}
				})
				previous = stage.count
			}
		})
	}
}
