package historical

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestRuntimeOmnichainSingleChainLive(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		for _, bounds := range []string{"open-ended", "finite"} {
			t.Run(backend+"/"+bounds, func(t *testing.T) {
				continuousRoot(t)
				node := newContinuousRPC(t, 4)
				run, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
				defer cancel()
				var visits []string
				handler := indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
					block, err := a.Event.BlockFields()
					if err != nil {
						return err
					}
					hash, err := block.Hash()
					if err != nil {
						return err
					}
					n, err := block.Number()
					if err != nil {
						return err
					}
					_, err = a.Context.DB.InsertOne(ctx, "account", store.Row{"id": string(hash), "balance": n}, store.Conflict{})
					visits = append(visits, string(hash))
					return err
				})
				end := ""
				if bounds == "finite" {
					end = `,"endBlock":6`
				}
				build := singleOmnichainBlockBuild(t, node, 1, end, handler)
				f := newManagedFiniteFixture(t, backend, build)
				o := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "one-chain-omnichain", OpenID: "first", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond, RetryInterval: time.Millisecond}}
				getHash := func(n uint64) string {
					node.mu.Lock()
					defer node.mu.Unlock()
					return fmt.Sprint(node.canonical[1][n]["hash"])
				}
				old := getHash(4)
				stop := errors.New("stop after verifying live head")
				var opened *RuntimeRunner
				var controls []string
				stopAt := uint64(5)
				interrupted := false
				if bounds == "finite" {
					o.Live.OnDurableReorg = func(_ context.Context, stage store.ManagedLiveDomainStage) error {
						if stage.Phase == "business" {
							interrupted = true
							return stop
						}
						return nil
					}
				}
				o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
					controls = append(controls, e.Type)
					if e.Type == "paused" || e.Type == "ready" {
						ready, err := opened.Ready(ctx)
						if err != nil || ready != (e.Type == "ready") {
							return fmt.Errorf("unexpected readiness %v at %s: %v", ready, e.Type, err)
						}
					}
					if e.Type != "block" {
						return nil
					}
					c, err := opened.Control(ctx)
					if err != nil {
						return err
					}
					if c.Cursors[1] != e.Head {
						return fmt.Errorf("callback observed different durable head")
					}
					n, err := checkpoint.Decode(e.Head.Checkpoint)
					if err != nil {
						return err
					}
					if e.Head.Hash == old {
						if c.SafeOrdinal >= c.Tail {
							return fmt.Errorf("tentative block already finalized")
						}
						node.fork(1, 4)
						node.setLatest(5)
					}
					if bounds == "open-ended" && n.BlockNumber == stopAt {
						return stop
					}
					return nil
				}
				opened = runtimeOpen(t, backend, o)
				result, err := opened.Run(metrics.WithHistorical(run, metrics.New()))
				if !errors.Is(err, stop) || result.HistoricalBlocks == 0 || result.LiveBlocks == 0 || !slices.Contains(controls, "paused") || !slices.Contains(controls, "ready") {
					t.Fatalf("first run %+v, controls %v: %v", result, controls, err)
				}
				wantVisits := []string{getHash(1), getHash(2), getHash(3), old}
				if bounds == "finite" {
					if !interrupted {
						t.Fatal("did not stop between business rollback and sync acknowledgement")
					}
				} else {
					if !slices.Contains(controls, "reorg") {
						t.Fatalf("missing completed reorg: %v", controls)
					}
					wantVisits = append(wantVisits, getHash(4), getHash(5))
				}
				if !slices.Equal(visits, wantVisits) {
					t.Fatalf("visits %v, want %v", visits, wantVisits)
				}
				if err := opened.Close(t.Context()); err != nil {
					t.Fatal(err)
				}

				node.setLatest(6)
				stopAt = 6
				visits = nil
				controls = nil
				o.Live.OnDurableReorg = nil
				o.OpenID = "second"
				opened = runtimeOpen(t, backend, o)
				result, err = opened.Run(run)
				if !result.Recovered {
					t.Fatalf("missing recovery: %+v, %v", result, err)
				}
				if bounds == "finite" {
					if err != nil || !result.Completed || !result.Ready {
						t.Fatalf("finite completion %+v: %v", result, err)
					}
				} else if !errors.Is(err, stop) || result.Completed {
					t.Fatalf("open-ended result %+v: %v", result, err)
				}
				if len(visits) == 0 || visits[len(visits)-1] != getHash(6) || slices.Contains(visits, old) {
					t.Fatalf("restart callbacks: %v", visits)
				}
				c, err := opened.Control(t.Context())
				if err != nil || !store.ManagedLiveReachedBlock(c, 1, 6) || c.Cursors[1].Hash != getHash(6) || len(c.ReplayTargets) != 0 {
					t.Fatalf("recovered control %+v: %v", c, err)
				}
				if err := opened.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
				managedInspect(t, f, func(db store.Backend) {
					rows := managedRows(t, db, "SELECT id,balance::text AS height FROM "+schema.Quote(f.options.Owned.Storage.BusinessNamespace)+".account ORDER BY balance")
					if len(rows) != 6 {
						t.Fatalf("recovered business rows: %v", rows)
					}
					for i, row := range rows {
						n := uint64(i + 1)
						if row["id"] != getHash(n) || row["height"] != fmt.Sprint(n) {
							t.Fatalf("wrong canonical row at %d: %v", n, row)
						}
					}
				})
			})
		}
	}
}

func singleOmnichainBlockBuild(t *testing.T, node *continuousRPC, start uint64, endField string, handler indexing.Handler) *config.SourceIndexingBuild {
	t.Helper()
	raw := fmt.Sprintf(`{"ordering":"omnichain","chains":{"one":{"id":1,"rpc":%q,"reorgWindow":2}},"blocks":{"Blocks":{"chain":"one","startBlock":%d,"interval":1%s}}}`, node.p.server.URL+"/1", start, endField)
	cfg, err := config.ParseSourceConfiguration([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	build, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{}, []config.SourceIndexingFunction{{Name: "Blocks:block", Fn: handler}})
	if err != nil {
		t.Fatal(err)
	}
	return build
}

func TestRuntimeOmnichainSingleChainFutureStart(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			node := newContinuousRPC(t, 2)
			var visits []uint64
			build := singleOmnichainBlockBuild(t, node, 4, `,"endBlock":4`, func(ctx context.Context, args *indexing.HandlerArgs) error {
				n, err := continuousNumber(args)
				if err != nil {
					return err
				}
				visits = append(visits, n)
				return nil
			})
			f := newManagedFiniteFixture(t, backend, build)
			runner := runtimeOpen(t, backend, RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "future-start", OpenID: "first", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}})
			node.setLatest(4)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
			defer cancel()
			result, err := runner.Run(ctx)
			if err != nil || !result.Ready || !result.Completed || !slices.Equal(visits, []uint64{4}) {
				t.Fatalf("result %+v, visits %v: %v", result, visits, err)
			}
		})
	}
}
