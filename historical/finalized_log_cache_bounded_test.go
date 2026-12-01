package historical

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestBoundedFinalizedLogCache(t *testing.T) {
	g := loadOmniLogOnlyGolden(t)[0].Data
	for _, backend := range []string{"postgres", "pglite"} {
		for _, order := range []string{"multichain", string(schema.Isolated)} {
			t.Run(backend+"/"+order, func(t *testing.T) {
				continuousRoot(t)
				ctx := t.Context()
				options := func(rpc *finiteRPC, secondEnd int, buildID string) RuntimeOptions {
					var mu sync.Mutex
					positions := map[uint64]int{}
					chains := map[string]any{}
					for i, name := range []string{"one", "two"} {
						chains[name] = map[string]any{"id": i + 1, "rpc": fmt.Sprintf("%s/%d", rpc.server.URL, i+1), "reorgWindow": 0}
					}
					contracts := map[string]any{}
					var callbacks []config.SourceIndexingFunction
					for _, kind := range []string{"A", "B"} {
						name := "Token" + kind
						contracts[name] = map[string]any{"abi": []any{g.ABIItem}, "address": g.Address, "startBlock": 1, "chain": map[string]any{"one": map[string]any{"endBlock": 3}, "two": map[string]any{"endBlock": secondEnd}}}
						callbacks = append(callbacks, config.SourceIndexingFunction{Name: name + ":Value", Fn: indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
							id := finiteChain(a)
							args, err := omniLogsFields(a.Event.Get("args"), "value")
							if err != nil {
								return err
							}
							mu.Lock()
							positions[id]++
							pos := positions[id]
							mu.Unlock()
							_, err = a.Context.DB.InsertOne(ctx, "seen", store.Row{"chainId": int(id), "pos": pos, "event": fmt.Sprint(a.Event.Get("id")) + ":" + kind, "value": fmt.Sprint(args["value"])}, store.Conflict{})
							return err
						})})
					}
					block := map[string]any{"chain": map[string]any{"one": map[string]any{"endBlock": 3}, "two": map[string]any{"endBlock": secondEnd}}, "startBlock": 1, "interval": 1}
					callbacks = append(callbacks, config.SourceIndexingFunction{Name: "Head:block", Fn: indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
						n, err := continuousNumber(a)
						if err != nil {
							return err
						}
						_, err = a.Context.DB.InsertOne(ctx, "seen", store.Row{"chainId": int(finiteChain(a)), "pos": -int(n), "event": "block", "value": fmt.Sprint(n)}, store.Conflict{})
						return err
					})})
					build := compileOmniLogsConfig(t, map[string]any{"ordering": order, "chains": chains, "contracts": contracts, "blocks": map[string]any{"Head": block}}, callbacks)
					f := newManagedFiniteFixture(t, backend, build)
					f.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{Name: "seen", PrimaryKey: []string{"chain_id", "pos"}, Columns: []schema.Column{
						{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true}, {Name: "pos", Type: "integer", NotNull: true}, {Name: "event", Type: "text", NotNull: true}, {Name: "value", Type: "text", NotNull: true},
					}}}}
					return RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: buildID, OpenID: buildID + "-open", SourceCheckpoints: true, Requesters: runtimeFactory(rpc, new([]uint64))}
				}
				run := func(r *RuntimeRunner) {
					t.Helper()
					res, err := r.Run(ctx)
					if err != nil || !res.Ready || !res.Completed {
						t.Fatalf("run: %+v, %v", res, err)
					}
				}
				donorRPC, donorCounts := omniLogsRPC(t, g)
				donor := runtimeOpen(t, backend, options(donorRPC, 1, "donor"))
				run(donor)
				if !maps.Equal(donorCounts.Logs, map[uint64]int{1: 3, 2: 1}) {
					t.Fatalf("cold donor log requests: %v", donorCounts.Logs)
				}
				newRPC, counts := omniLogsRPC(t, g)
				opts := options(newRPC, 3, "recipient")
				target := runtimeOpen(t, backend, opts)
				for _, chain := range []uint64{1, 2} {
					if err := target.SeedFinalizedLogs(ctx, donor, chain); err != nil {
						t.Fatal(err)
					}
				}
				if err := donor.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if err := target.Close(ctx); err != nil {
					t.Fatal(err)
				}
				opts.OpenID = "reopen"
				target = runtimeOpen(t, backend, opts)
				run(target)
				if counts.Logs[1] != 0 || counts.Logs[2] != 2 {
					t.Fatalf("warm chain 1 and partially warm chain 2 made log requests: %v", counts.Logs)
				}
				reader := target.domains.BusinessReader()
				rows, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT chain_id::text AS chain,event,value FROM seen ORDER BY chain_id,pos")
				if err != nil {
					t.Fatal(err)
				}
				for _, chain := range []string{"1", "2"} {
					var got, want, blocks []string
					for _, row := range rows.Rows {
						if row["chain"] != chain {
							continue
						}
						if row["event"] == "block" {
							blocks = append(blocks, fmt.Sprint(row["value"]))
						} else {
							got = append(got, fmt.Sprint(row["event"], "=", row["value"]))
						}
					}
					if !slices.Equal(blocks, []string{"3", "2", "1"}) {
						t.Fatalf("chain %s stored block callbacks: %v", chain, blocks)
					}
					for _, e := range g.Cases[0].Snapshots[0].Calls {
						parts := strings.Split(e.Key, ":")
						if parts[0] == chain {
							want = append(want, e.Checkpoint+":"+parts[2]+"="+*e.Value)
						}
					}
					if !slices.Equal(got, want) {
						t.Fatalf("chain %s callbacks: %v, want %v", chain, got, want)
					}
				}
			})
		}
	}
}
