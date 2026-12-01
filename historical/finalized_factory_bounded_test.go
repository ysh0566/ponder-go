package historical

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestSeedBoundedFactoryDiscovery(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		for _, ordering := range []schema.Ordering{schema.Multichain, schema.Isolated} {
			t.Run(backend+"/"+string(ordering), func(t *testing.T) {
				continuousRoot(t)
				ctx := t.Context()
				node, _ := factoryRPC(t, 5, 2, true)
				options := func(name string) (RuntimeOptions, finiteFixture) {
					event := map[string]any{"type": "event", "name": "Created", "inputs": []any{map[string]any{"name": "child", "type": "address", "indexed": false}}}
					ping := map[string]any{"type": "event", "name": "Ping", "inputs": []any{map[string]any{"name": "value", "type": "uint256", "indexed": false}}}
					chains := map[string]any{}
					for i, key := range []string{"one", "two"} {
						chains[key] = map[string]any{"id": i + 1, "rpc": fmt.Sprintf("%s/%d", node.p.server.URL, i+1), "cacheRpcRequests": i == 0, "reorgWindow": 0}
					}
					factory := map[string]any{"address": []any{factoryParent, "0x4444444444444444444444444444444444444444"}, "event": event, "parameter": "child", "startBlock": 1, "endBlock": 3}
					contract := map[string]any{"abi": []any{ping}, "address": factory, "chain": map[string]any{"one": map[string]any{}, "two": map[string]any{}}, "startBlock": 1, "endBlock": 4}
					onPing := indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
						height, err := continuousNumber(a)
						if err != nil {
							return err
						}
						address, err := factoryTransactionProperty(a, "log", "address")
						if err != nil {
							return err
						}
						chain := finiteChain(a)
						key := fmt.Sprintf("%d:%s:%d", chain, address, height)
						_, err = a.Context.DB.InsertOne(ctx, "account", store.Row{"chainId": int(chain), "id": key, "balance": fmt.Sprint(height)}, store.Conflict{})
						return err
					})
					build := compileOmniLogsConfig(t, map[string]any{"ordering": string(ordering), "chains": chains, "contracts": map[string]any{"C": contract}}, []config.SourceIndexingFunction{{Name: "C:Ping", Fn: onPing}})
					f := newManagedFiniteFixture(t, backend, build)
					f.options.Owned.Storage.Ordering = ordering
					f.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{Name: "account", PrimaryKey: []string{"chain_id", "id"}, Columns: []schema.Column{
						{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true}, {Name: "id", Type: "text", NotNull: true}, {Name: "balance", Type: "bigint", NotNull: true},
					}}}}
					return RuntimeOptions{FactorySources: true, SourceCheckpoints: true, Historical: runtimeFixtureInput(f), BuildID: name, OpenID: "initial", Requesters: runtimeFactory(node.p, new([]uint64))}, f
				}
				run := func(r *RuntimeRunner) {
					t.Helper()
					if res, err := r.Run(ctx); err != nil || !res.Ready || !res.Completed {
						t.Fatalf("run %+v: %v", res, err)
					}
				}
				closeWriter := func(r *RuntimeRunner) {
					t.Helper()
					if err := r.Close(ctx); err != nil {
						t.Fatal(err)
					}
				}
				donorOpts, _ := options("donor")
				donor := runtimeOpen(t, backend, donorOpts)
				run(donor)
				// Reopening its durable cursor warms hash-addressed discovery
				// responses, including blocks on which no child was born.
				closeWriter(donor)
				donorOpts.OpenID = "warm-factory-recovery"
				donor = runtimeOpen(t, backend, donorOpts)
				run(donor)
				f := donor.build.EventCallbacks[0][0]["filter"].(filter.Object)
				parent := filter.GetFilterFactories(f)[0]
				withSeedTestSync(t, donor, func(ctx context.Context, s *store.SourceSyncStore) error {
					m, err := s.GetIntervals(ctx, []filter.Object{f})
					if err != nil {
						return err
					}
					parts, ok := m.Get(parent)
					if !ok || len(parts) != 2 {
						return fmt.Errorf("donor factory fragments: %v", parts)
					}
					for _, part := range parts {
						if len(part.Intervals) != 1 || part.Intervals[0] != (store.SourceInterval{1, 3}) {
							return fmt.Errorf("donor did not certify its discovery range: %v", part)
						}
					}
					return nil
				})
				opts, fixture := options("target")
				target := runtimeOpen(t, backend, opts)
				if err := target.SeedFinalizedFactoryDiscovery(ctx, donor, 1); err != nil {
					t.Fatal(err)
				}
				if err := target.SeedFinalizedRPCResults(ctx, donor, 1); err != nil {
					t.Fatal(err)
				}
				withSeedTestSync(t, target, func(ctx context.Context, s *store.SourceSyncStore) error {
					filterParams := filter.MergeLogFiltersToBlockRequest(nil, []filter.Object{parent}).(filter.Object)
					var requests []any
					for height := uint64(1); height <= 3; height++ {
						query := filter.Object{"address": filterParams["address"], "topics": filterParams["topics"], "blockHash": node.canonical[1][height]["hash"]}
						requests = append(requests, filter.Object{"method": "eth_getLogs", "params": []any{query}})
					}
					rows, err := s.GetRPCRawRequestResults(ctx, 1, requests)
					if err != nil {
						return err
					}
					for i, want := range []int{0, 1, 0} {
						var logs []filter.Object
						if rows[i] == nil || json.Unmarshal([]byte(*rows[i]), &logs) != nil || logs == nil || len(logs) != want {
							return fmt.Errorf("imported discovery logs at height %d: %v", i+1, logs)
						}
						if want == 1 && (logs[0]["address"] != factoryParent || logs[0]["blockHash"] != node.canonical[1][uint64(i+1)]["hash"]) {
							return fmt.Errorf("imported a different factory registration: %v", logs[0])
						}
					}
					return nil
				})
				closeWriter(donor)
				closeWriter(target)
				// The two parent fragments cover different ends. Discovery at
				// height three must be requested, even for the already known child.
				syncFixture := fixture
				syncFixture.options.Owned.Storage.BusinessDirectory = fixture.options.Owned.Storage.SyncDirectory
				managedInspect(t, syncFixture, func(db store.Backend) {
					table := schema.Quote(fixture.options.Owned.Storage.SyncNamespace+"_rpc_1") + ".intervals"
					fragment := filter.FactoryFragmentIDs(parent)[1]
					if rows := managedRows(t, db, "UPDATE "+table+" SET blocks='{[1,3]}'::nummultirange WHERE fragment_id=$1 RETURNING fragment_id", fragment); len(rows) != 1 {
						t.Fatalf("missing parent fragment %s", fragment)
					}
				})
				opts.OpenID = "cold-reopen"
				var mu sync.Mutex
				counts := map[uint64]map[string]int{1: {}, 2: {}}
				hashReads := map[uint64]map[string]int{1: {}, 2: {}}
				node.mu.Lock()
				node.gate = func(_ context.Context, id uint64, method string, params []any) error {
					if method == "eth_getLogs" {
						query := params[0].(map[string]any)
						if topics := fmt.Sprint(query["topics"]); topics == "["+factoryCreated+"]" || topics == "[["+factoryCreated+"]]" {
							mu.Lock()
							if from, ranged := query["fromBlock"].(string); ranged {
								counts[id][from]++
							} else if hash, ok := query["blockHash"].(string); ok {
								hashReads[id][hash]++
							}
							mu.Unlock()
						}
					}
					return nil
				}
				node.mu.Unlock()
				target = runtimeOpen(t, backend, opts)
				run(target)
				closeWriter(target)
				opts.OpenID = "recover-finalized-cursor"
				target = runtimeOpen(t, backend, opts)
				run(target)
				closeWriter(target)
				mu.Lock()
				defer mu.Unlock()
				if len(counts[1]) != 1 || counts[1]["0x3"] == 0 || counts[2]["0x1"] == 0 || counts[2]["0x2"] == 0 || counts[2]["0x3"] == 0 {
					t.Fatalf("cached and uncached factory queries: %v", counts)
				}
				if len(hashReads[1]) != 0 || len(hashReads[2]) != 3 {
					t.Fatalf("hash-addressed factory lookups across recovery: %v", hashReads)
				}
				factoryBusinessRows(t, fixture, boundedFactoryLogs(map[uint64]string{1: "old", 2: "old"}))
			})
		}
	}
}
