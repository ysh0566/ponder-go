//go:build simulation

package historical

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type forkRead func(string) ([]map[string]any, error)

// Each application supplies its own independent expected tables, callback order
// and end-of-block checkpoints. Both backends execute the same fork schedule.
type archivedForkRun struct {
	buildID          string
	project          *config.SourceConfiguration
	model            schema.Schema
	node             *archiveForkRPC
	forkID           uint64
	siblingHash      string
	failReplayAfter  string // Optional callback to interrupt after its business writes.
	failReplayID     string // When set, interrupt only this occurrence of the callback.
	original, finish map[uint64]store.ManagedLiveHead
	functions        func() []config.SourceIndexingFunction
	selectCallbacks  func(*config.SourceIndexingBuild) error
	check            func(stage, namespace string, read forkRead) error
}

func (f archivedForkRun) run(t *testing.T, backend string) {
	t.Helper()
	build := func(functions []config.SourceIndexingFunction) *config.SourceIndexingBuild {
		b, err := config.BuildRuntimeSourceIndexing(t.Context(), f.project, config.SourceBuildOptions{}, functions)
		if err != nil {
			t.Fatal(err)
		}
		if f.selectCallbacks != nil {
			if err := f.selectCallbacks(b); err != nil {
				t.Fatal(err)
			}
		}
		return b
	}
	fixture := newManagedFiniteFixture(t, backend, build(f.functions()))
	fixture.options.Owned.Storage.Schema = f.model
	ns := fixture.options.Owned.Storage.BusinessNamespace
	sibling := maps.Clone(f.original)
	h := sibling[f.forkID]
	h.Hash = f.siblingHash
	sibling[f.forkID] = h
	var r *RuntimeRunner
	check := func(ctx context.Context, stage string) error {
		reader := r.domains.BusinessReader()
		return f.check(stage, ns, func(sql string) ([]map[string]any, error) {
			rows, err := reader.QueryReadOnlyInNamespace(ctx, ns, sql)
			return rows.Rows, err
		})
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	firstRun, stop := context.WithCancel(ctx)
	defer stop()
	stage := 0
	live := &RuntimeLiveOptions{PollingInterval: 10 * time.Millisecond, RetryInterval: 10 * time.Millisecond}
	live.OnProgress = func(ctx context.Context, p RuntimeLiveProgress) error {
		if p.Type != "ready" && p.Type != "block" {
			return nil
		}
		c, err := r.Control(ctx)
		if err != nil || !c.Serving {
			return err
		}
		switch {
		case stage == 0 && maps.Equal(c.Cursors, f.original):
			if err := check(ctx, "canonical"); err != nil {
				return err
			}
			stage++
			f.node.stage.Store(1)
		case stage == 1 && maps.Equal(c.Cursors, sibling):
			if c.Reorgs != 1 || f.node.siblingReads.Load() < 2 {
				return fmt.Errorf("expected retry and fork, reorgs=%d replacement head reads=%d", c.Reorgs, f.node.siblingReads.Load())
			}
			if err := check(ctx, "empty"); err != nil {
				return err
			}
			stage++
			stop()
		case stage == 2 && maps.Equal(c.Cursors, f.original):
			if err := check(ctx, "restored"); err != nil {
				return err
			}
			stage++
			f.node.stage.Store(2)
		}
		return nil
	}
	o := RuntimeOptions{BuildID: f.buildID, OpenID: "initial", Historical: runtimeFixtureInput(fixture), SourceCheckpoints: true, Live: live}
	r = runtimeOpen(t, backend, o)
	_, err := r.Run(firstRun)
	if !errors.Is(err, context.Canceled) || stage != 2 {
		t.Fatalf("before restart stage %d: %v", stage, err)
	}
	if err = r.Close(ctx); err != nil {
		t.Fatal(err)
	}
	checkCold := func(stage string, heads map[uint64]store.ManagedLiveHead) {
		managedInspect(t, fixture, func(db store.Backend) {
			if err := f.check(stage, ns, func(sql string) ([]map[string]any, error) {
				rows, err := db.Query(ctx, sql)
				return rows.Rows, err
			}); err != nil {
				t.Fatal(err)
			}
			rows := managedRows(t, db, "SELECT payload::text AS payload FROM "+schema.Quote(ns)+"._ponder_go_live_control WHERE key='control'")
			var control store.ManagedLiveControl
			if len(rows) != 1 {
				t.Fatalf("persisted control: %v", rows)
			}
			if err := json.Unmarshal([]byte(fmt.Sprint(rows[0]["payload"])), &control); err != nil {
				t.Fatal(err)
			}
			if stage == "interrupted" && (control.Serving || control.Recoveries != 1) {
				t.Fatalf("%s control serving=%v recoveries=%d", stage, control.Serving, control.Recoveries)
			}
			if !maps.Equal(control.Cursors, heads) || control.Reorgs != 1 {
				t.Fatalf("%s stored cursors %+v after %d reorgs, want %+v after one reorg", stage, control.Cursors, control.Reorgs, heads)
			}
		})
	}
	checkCold("cold", sibling)
	if f.failReplayAfter != "" {
		functions := f.functions()
		for i, binding := range functions {
			if binding.Name == f.failReplayAfter {
				handler := binding.Fn.(indexing.Handler)
				functions[i].Fn = indexing.Handler(func(ctx context.Context, args *indexing.HandlerArgs) error {
					if err := handler(ctx, args); err != nil {
						return err
					}
					if f.failReplayID != "" {
						id, err := args.Event.EventID()
						if err != nil {
							return err
						}
						if id != f.failReplayID {
							return nil
						}
					}
					_, err := args.Context.DB.SQL(ctx, "SELECT 1 / 0")
					return err
				})
			}
		}
		o.Historical.Build = build(functions)
		o.OpenID = "interrupted-replay"
		r = runtimeOpen(t, backend, o)
		f.node.stage.Store(0)
		_, err := r.Run(ctx)
		if err == nil || !strings.Contains(err.Error(), "division by zero") || stage != 2 {
			t.Fatalf("replay at stage %d: %v", stage, err)
		}
		if err := r.Close(ctx); err != nil {
			t.Fatal(err)
		}
		heads := maps.Clone(sibling)
		parent := f.node.nodes[f.node.forkChain].byHeight[f.node.forkHeight-1]
		ancestor, err := runtimeHead(f.forkID, parent.Block)
		if err != nil {
			t.Fatal(err)
		}
		heads[f.forkID] = ancestor
		// Restart rewinds the unfinalized sibling before retrying the canonical block.
		checkCold("interrupted", heads)
	}
	o.Historical.Build = build(f.functions())
	o.OpenID = "reopened"
	r = runtimeOpen(t, backend, o)
	f.node.stage.Store(0)
	result, err := r.Run(ctx)
	if err != nil || stage != 3 || !result.Recovered || !result.Completed || !result.Ready {
		t.Fatalf("reopened stage %d: %+v, %v", stage, result, err)
	}
	control, err := r.Control(ctx)
	if err != nil || !maps.Equal(control.Cursors, f.finish) {
		t.Fatalf("final cursors %+v, %v", control.Cursors, err)
	}
	if err := check(ctx, "finish"); err != nil {
		t.Fatal(err)
	}
}
