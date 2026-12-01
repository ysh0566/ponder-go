package historical

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestSeedFinalizedFactoryDiscovery(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			ctx := t.Context()
			nodes := map[uint64]omniFactoryNode{
				101: mineOmniFactory(t, 101, 2, factoryChild, factoryOther, []int{10, 40, 55, 70, 95, 110}, true),
				202: mineOmniFactory(t, 202, 1, factoryOther, factoryChild, []int{20, 30, 60, 75, 96, 115}, true),
			}
			var donorCalls, targetCalls []string
			type reads struct{ early, later, peer atomic.Int32 }
			var cold, warm reads
			options := func(name string, window int, calls *[]string, count *reads) (RuntimeOptions, finiteFixture) {
				b := omniFactoryBuild(t, nodes, func(string) indexing.Handler {
					return func(ctx context.Context, a *indexing.HandlerArgs) error {
						id := finiteChain(a)
						n, err := continuousNumber(a)
						if err != nil {
							return err
						}
						hash, err := factoryTransactionProperty(a, "transaction", "hash")
						if err != nil || hash != nodes[id].txs[int(n)] {
							return fmt.Errorf("unexpected child transaction at %d/%d: %v, %v", id, n, hash, err)
						}
						key := fmt.Sprintf("%d/%d", id, n)
						_, err = a.Context.DB.InsertOne(ctx, "account", store.Row{"id": key, "value": hash}, store.Conflict{})
						*calls = append(*calls, key)
						return err
					}
				}, map[uint64]bool{101: true, 202: true}, window, 5)
				f := newManagedFiniteFixture(t, backend, b)
				omnichainGoldenStorage(&f)
				opts := RuntimeOptions{FactorySources: true, SourceCheckpoints: true, Historical: runtimeFixtureInput(f), OpenID: "initial", BuildID: name}
				opts.Requesters = func(context.Context, uint64) ([]rpc.Requester, error) {
					var clients []rpc.Requester
					for _, chain := range b.Executable().Chains {
						id := runtimeChainID(chain)
						node := rpc.New(nodes[id].url)
						node.RequestsPerSecond, node.Retries = 0, 0
						client, err := rpc.NewSourceTransportClient(8, func(ctx context.Context, method string, params any) (json.RawMessage, error) {
							if method == "eth_getLogs" {
								data, err := json.Marshal(params)
								if err != nil {
									return nil, err
								}
								if strings.Contains(strings.ToLower(string(data)), strings.ToLower(factoryCreated)) {
									if id == 202 {
										count.peer.Add(1)
									} else {
										var query []struct{ FromBlock string }
										if err := json.Unmarshal(data, &query); err != nil || len(query) != 1 {
											return nil, fmt.Errorf("invalid factory query %s", data)
										}
										from, err := uintQuantity(query[0].FromBlock)
										if err != nil {
											return nil, err
										}
										if from <= 2 {
											count.early.Add(1)
										} else {
											count.later.Add(1)
										}
									}
								}
							}
							var response json.RawMessage
							err := node.Call(ctx, method, params, &response)
							return response, err
						})
						if err != nil {
							return nil, err
						}
						clients = append(clients, client)
					}
					return clients, nil
				}
				return opts, f
			}
			run := func(r *RuntimeRunner) {
				t.Helper()
				if result, err := r.Run(ctx); err != nil || !result.Completed || !result.Ready {
					t.Fatalf("run %+v: %v", result, err)
				}
			}
			closeWriter := func(r *RuntimeRunner) {
				t.Helper()
				if err := r.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
			donorOpts, fixture := options("factory-donor", 30, &donorCalls, &cold)
			donorOpts.OmnichainFinalizedPrefix = true
			donor := runtimeOpen(t, backend, donorOpts)
			closeWriter(donor)
			// The donor opens at finalized height four. Later it acquires valid
			// registrations and coverage through five under the same deployment.
			for _, node := range nodes {
				mine := omniFactoryRPC(t, node.url)
				for _, offset := range []int{150, 180, 210} {
					mine("evm_setNextBlockTimestamp", 1700000000+offset)
					mine("evm_mine")
				}
			}
			donorOpts.OpenID = "backfill"
			donor = runtimeOpen(t, backend, donorOpts)
			run(donor)
			expected := []string{"202/1", "202/2", "101/2", "101/4", "202/4"}
			if !slices.Equal(donorCalls, expected) || cold.early.Load() == 0 || cold.peer.Load() == 0 {
				t.Fatalf("donor events %v, factory requests %d/%d", donorCalls, cold.early.Load(), cold.peer.Load())
			}
			eventFilter := donor.build.EventCallbacks[0][0]["filter"].(filter.Object)
			factory := filter.GetFilterFactories(eventFilter)[0]
			fragment := filter.FactoryFragmentIDs(factory)[0]
			targetOpts, _ := options("factory-finality-check", 0, &targetCalls, &warm)
			target := runtimeOpen(t, backend, targetOpts)
			withSeedTestSync(t, target, func(ctx context.Context, s *store.SourceSyncStore) error {
				return s.InsertChildAddresses(ctx, 101, []store.SourceFactoryChildren{{FragmentID: "unrelated"}})
			})
			checkPrefix := func(last float64) {
				t.Helper()
				withSeedTestSync(t, target, func(ctx context.Context, s *store.SourceSyncStore) error {
					births, err := s.GetChildAddresses(ctx, factory)
					if err != nil {
						return err
					}
					want := []store.SourceChildAddress{{Address: factoryChild, BlockNumber: 2}}
					if !slices.Equal(births.Entries, want) {
						return fmt.Errorf("imported births %v, want %v", births.Entries, want)
					}
					coverage, err := s.GetIntervals(ctx, []filter.Object{eventFilter})
					if err != nil {
						return err
					}
					fragments, ok := coverage.Get(factory)
					if !ok || len(fragments) != 1 || !slices.Equal(fragments[0].Intervals, []store.SourceInterval{{1, last}}) {
						return fmt.Errorf("imported factory coverage %v", fragments)
					}
					return nil
				})
			}
			if err := target.SeedFinalizedFactoryDiscovery(ctx, donor, 101); err != nil {
				t.Fatal(err)
			}
			checkPrefix(4)
			// Simulate a conflicting recipient scan that certified the same
			// heights without recording the child the donor observed.
			withSeedTestSync(t, target, func(ctx context.Context, s *store.SourceSyncStore) error {
				return s.PruneByChain(ctx, 101)
			})
			if err := target.SeedFinalizedFactoryDiscovery(ctx, donor, 101); err == nil || !strings.Contains(err.Error(), "conflicting finalized factory registrations") {
				t.Fatalf("missing target birth inside certified range: %v", err)
			}
			closeWriter(target)
			targetOpts, _ = options("factory-recipient", 0, &targetCalls, &warm)
			target = runtimeOpen(t, backend, targetOpts)
			closeWriter(donor)
			// Heights three and four distinguish a scan gap from a later island.
			// A stray registration on the island must never make the decoy eligible.
			fixture.options.Owned.Storage.BusinessDirectory = fixture.options.Owned.Storage.SyncDirectory
			managedInspect(t, fixture, func(db store.Backend) {
				ns := schema.Quote(fixture.options.Owned.Storage.SyncNamespace+"_rpc_1") + "."
				if rows := managedRows(t, db, "UPDATE "+ns+"intervals SET blocks='{[1,3],[4,6]}'::nummultirange WHERE fragment_id=$1 RETURNING fragment_id", fragment); len(rows) != 1 {
					t.Fatalf("missing donor coverage for %s", fragment)
				}
				if err := db.Exec(ctx, "INSERT INTO "+ns+"factory_addresses SELECT id,101,4,$2 FROM "+ns+"factories WHERE fragment_id=$1", fragment, factoryOther); err != nil {
					t.Fatal(err)
				}
			})
			donorOpts.OpenID = "inspect"
			donor = runtimeOpen(t, backend, donorOpts)
			withSeedTestSync(t, target, func(ctx context.Context, s *store.SourceSyncStore) error {
				return s.InsertChildAddresses(ctx, 101, []store.SourceFactoryChildren{
					{FragmentID: fragment, Children: []store.SourceChildAddress{{Address: factoryParent, BlockNumber: 1}}},
				})
			})
			if err := target.SeedFinalizedFactoryDiscovery(ctx, donor, 101); err == nil || !strings.Contains(err.Error(), "conflicting finalized factory registrations") {
				t.Fatalf("extra target birth: %v", err)
			}
			withSeedTestSync(t, target, func(ctx context.Context, s *store.SourceSyncStore) error {
				rows, err := s.GetChildAddresses(ctx, factory)
				if err != nil || len(rows.Entries) != 1 || rows.Entries[0].Address != factoryParent {
					return fmt.Errorf("conflict changed target registrations: %+v, %v", rows, err)
				}
				return s.PruneByChain(ctx, 101)
			})
			for range 2 {
				if err := target.SeedFinalizedFactoryDiscovery(ctx, donor, 101); err != nil {
					t.Fatal(err)
				}
			}
			checkPrefix(2)
			closeWriter(donor)
			closeWriter(target)
			targetOpts.OpenID = "reopen"
			target = runtimeOpen(t, backend, targetOpts)
			run(target)
			if !slices.Equal(targetCalls, expected) || warm.early.Load() != 0 || warm.later.Load() == 0 || warm.peer.Load() == 0 {
				t.Fatalf("recipient events %v, early/later/peer factory requests %d/%d/%d", targetCalls, warm.early.Load(), warm.later.Load(), warm.peer.Load())
			}
		})
	}
}
