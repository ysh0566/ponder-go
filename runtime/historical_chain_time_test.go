package runtime

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/internal/testanvil"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func chainTimeNode(t *testing.T, id uint64, offsets ...int) string {
	t.Helper()
	const genesis = 1700000000
	url := testanvil.StartChain(t, id, "--no-mining", "--timestamp", "1700000000")
	client := rpc.New(url)
	for _, offset := range offsets {
		var result any
		if err := client.Call(t.Context(), "evm_setNextBlockTimestamp", []any{genesis + offset}, &result); err != nil {
			t.Fatal(err)
		}
		if err := client.Call(t.Context(), "evm_mine", []any{}, &result); err != nil {
			t.Fatal(err)
		}
	}
	return url
}

func checkChainTime(t *testing.T, r *metrics.Registry, name string, total, cached, completed int) {
	t.Helper()
	body, err := r.Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for kind, want := range map[string]int{"total": total, "cached": cached, "completed": completed} {
		sample := fmt.Sprintf("ponder_historical_%s_indexing_seconds{chain=%q} %d\n", kind, name, want)
		if !strings.Contains(body, sample) {
			for _, line := range strings.Split(body, "\n") {
				if strings.Contains(line, "_indexing_seconds{") {
					t.Log(line)
				}
			}
			t.Fatalf("missing sample %s", sample)
		}
	}
}

// Reopen the database and construct a new indexer and metrics registry for
// each run. A successful ready transition also ends an unbounded test run.
func runChainTime(t *testing.T, cfg config.Config, dialect, dir, namespace string, r *metrics.Registry, handler Handler) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(metrics.WithHistorical(t.Context(), r), 60*time.Second)
	defer cancel()
	b := stagedBackend(t, ctx, dialect, dir)
	defer b.Close()
	model := schema.Schema{Tables: []schema.Table{{Name: "entry", PrimaryKey: []string{"chain_id", "id"}, Columns: []schema.Column{
		{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true}, {Name: "id", Type: "text", NotNull: true},
	}}}}
	db, err := store.New(ctx, b, model, namespace, cfg.Ordering)
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := NewIndexerWithOptions(cfg, db, map[string]Handler{"head:block": handler}, Options{DisableCache: dialect == "pglite"})
	if err != nil {
		t.Fatal(err)
	}
	ready := false
	err = indexer.RunIndexing(ctx, func(v bool) {
		if v {
			ready = true
			cancel()
		}
	})
	if ready && errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

func TestAtomicChainTimeRecovery(t *testing.T) {
	url := chainTimeNode(t, 1, 10, 24, 41, 70, 82, 120)
	window := 45
	cfg := config.Config{Ordering: schema.Multichain, Chains: []config.Chain{{Name: "A", ID: 1, RPC: []string{url}, ReorgWindow: &window, PollingIntervalMS: 10}},
		Blocks: []config.BlockSource{{Name: "head", Chain: "A", StartBlock: 1, Interval: 1}}}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "db")
			ns := fmt.Sprintf("ponder_go_time_%x", time.Now().UnixNano())
			stop := errors.New("abort after two durable blocks")
			initial := metrics.New()
			err := runChainTime(t, cfg, dialect, dir, ns, initial, func(ctx context.Context, c *Context) error {
				switch c.Event.Block.Number {
				case "0x1":
					checkChainTime(t, initial, "A", 60, 0, 0)
				case "0x3":
					return stop
				}
				return nil
			})
			if !errors.Is(err, stop) {
				t.Fatalf("initial run: %v", err)
			}
			checkChainTime(t, initial, "A", 60, 0, 14)

			reopened := metrics.New()
			failures := 0
			err = runChainTime(t, cfg, dialect, dir, ns, reopened, func(ctx context.Context, c *Context) error {
				switch c.Event.Block.Number {
				case "0x3":
					checkChainTime(t, reopened, "A", 60, 14, 0)
				case "0x4":
					checkChainTime(t, reopened, "A", 60, 14, 17)
					if failures == 0 {
						failures++
						return errIndexingFork
					}
				case "0x5", "0x6":
					checkChainTime(t, reopened, "A", 60, 14, 46)
				}
				return nil
			})
			if err != nil || failures != 1 {
				t.Fatalf("reopened run: %v, failures %d", err, failures)
			}
			checkChainTime(t, reopened, "A", 60, 14, 46)

			warm := metrics.New()
			err = runChainTime(t, cfg, dialect, dir, ns, warm, func(context.Context, *Context) error { return errors.New("unexpected repeated callback") })
			if err != nil {
				t.Fatal(err)
			}
			checkChainTime(t, warm, "A", 60, 60, 0)
		})
	}
}

func TestAtomicChainTimeOrdering(t *testing.T) {
	a := chainTimeNode(t, 1, 10, 24, 41, 70, 90, 120)
	b := chainTimeNode(t, 2, 20, 35, 60, 85, 110, 130)
	windowA, windowB := 45, 15
	endA, endB := uint64(2), uint64(5)
	for _, order := range []schema.Ordering{schema.Multichain, schema.Isolated, schema.Omnichain} {
		for _, dialect := range []string{"postgres", "pglite"} {
			t.Run(string(order)+"/"+dialect, func(t *testing.T) {
				cfg := config.Config{Ordering: order, Chains: []config.Chain{
					{Name: "A", ID: 1, RPC: []string{a}, ReorgWindow: &windowA},
					{Name: "B", ID: 2, RPC: []string{b}, ReorgWindow: &windowB}},
					Blocks: []config.BlockSource{
						{Name: "head", Chain: "A", StartBlock: 1, EndBlock: &endA, Interval: 1},
						{Name: "head", Chain: "B", StartBlock: 1, EndBlock: &endB, Interval: 1}}}
				dir := filepath.Join(t.TempDir(), "db")
				ns := fmt.Sprintf("ponder_go_order_time_%x", time.Now().UnixNano())
				handler := func(context.Context, *Context) error { return nil }
				if order == schema.Omnichain {
					initial := metrics.New()
					retried := false
					stop := errors.New("stop at the first block beyond common finality")
					err := runChainTime(t, cfg, dialect, dir, ns, initial, func(ctx context.Context, c *Context) error {
						if c.Chain.Name == "B" && c.Event.Block.Number == "0x4" {
							checkChainTime(t, initial, "A", 60, 0, 50)
							checkChainTime(t, initial, "B", 60, 0, 50)
							if !retried {
								retried = true
								return errIndexingFork
							}
							return stop
						}
						return nil
					})
					if !errors.Is(err, stop) {
						t.Fatalf("initial run: %v", err)
					}
					checkChainTime(t, initial, "A", 60, 0, 50)
					checkChainTime(t, initial, "B", 60, 0, 50)
				}
				for _, warm := range []bool{false, true} {
					r := metrics.New()
					if err := runChainTime(t, cfg, dialect, dir, ns, r, handler); err != nil {
						t.Fatal(err)
					}
					if order == schema.Omnichain {
						// Each chain shares [10,70], including the one ending
						// at 24. Its own recovered checkpoint only covers 14s.
						if warm {
							checkChainTime(t, r, "A", 60, 14, 46)
							checkChainTime(t, r, "B", 60, 60, 0)
						} else {
							checkChainTime(t, r, "A", 60, 14, 46)
							checkChainTime(t, r, "B", 60, 50, 10)
						}
					} else if warm {
						checkChainTime(t, r, "A", 14, 14, 0)
						checkChainTime(t, r, "B", 90, 90, 0)
					} else {
						checkChainTime(t, r, "A", 14, 0, 14)
						checkChainTime(t, r, "B", 90, 0, 90)
					}
				}
			})
		}
	}
}

func TestStagedHistoricalChainTime(t *testing.T) {
	url := chainTimeNode(t, 1, 10, 24, 41, 70, 82, 120)
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			registry := metrics.New()
			ctx := metrics.WithHistorical(t.Context(), registry)
			backend := stagedBackend(t, ctx, dialect, "memory://")
			defer backend.Close()
			db, err := store.NewLifecycle(backend, stagedBlockModel(), fmt.Sprintf("ponder_go_staged_time_%x", time.Now().UnixNano()), schema.Multichain, store.LifecycleOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			cfg := stagedBlockConfig(url)
			window := 45
			cfg.Chains[0].ReorgWindow = &window
			cfg.Blocks[0].StartBlock = 1
			engine, err := NewStaged(cfg, db, stagedBlockHandlers(nil), StagedOptions{BuildID: "staged-time"})
			if err != nil {
				t.Fatal(err)
			}
			if err := engine.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			checkChainTime(t, registry, "local", 60, 0, 60)
			if err := engine.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			checkChainTime(t, registry, "local", 60, 60, 0)
		})
	}
}
