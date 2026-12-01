package historical

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestSeedFinalizedTraces(t *testing.T) {
	nodes := map[uint64]omniAccountChain{
		101: mineOmniAccountChain(t, 101, []uint64{10, 40, 70}),
		202: mineOmniAccountChain(t, 202, []uint64{20, 30, 75}),
	}
	for _, backend := range []string{"postgres", "pglite"} {
		for _, ordering := range []schema.Ordering{schema.Multichain, schema.Isolated, schema.Omnichain} {
			t.Run(backend+"/"+string(ordering), func(t *testing.T) {
				continuousRoot(t)
				ctx := t.Context()
				counts := map[uint64]*atomic.Int64{101: {}, 202: {}}
				options := func(buildID string) RuntimeOptions {
					build := omniAccountBuild(t, nodes, ordering, func(name string) indexing.Handler {
						return func(ctx context.Context, a *indexing.HandlerArgs) error {
							height, err := continuousNumber(a)
							if err != nil {
								return err
							}
							value := name
							if name == "call" {
								value = fmt.Sprint(a.Event.Get("args"), "=", a.Event.Get("result"))
							} else if name == "transfer_from" || name == "transfer_to" {
								value = fmt.Sprint(a.Event.Get("transfer").(map[string]any)["value"])
							}
							if name != "block" {
								status, err := factoryTransactionProperty(a, "transactionReceipt", "status")
								if err != nil || status != "success" {
									return fmt.Errorf("receipt status %v: %v", status, err)
								}
							}
							_, err = a.Context.DB.InsertOne(ctx, "account", store.Row{"chainId": int(finiteChain(a)), "id": fmt.Sprintf("%d/%s", height, name), "value": value}, store.Conflict{})
							return err
						}
					})
					f := newManagedFiniteFixture(t, backend, build)
					f.options.Owned.Storage.Ordering = ordering
					f.options.Owned.Storage.Schema = schema.Schema{Tables: []schema.Table{{Name: "account", PrimaryKey: []string{"chain_id", "id"}, Columns: []schema.Column{
						{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true}, {Name: "id", Type: "text", NotNull: true}, {Name: "value", Type: "text", NotNull: true},
					}}}}
					o := RuntimeOptions{Historical: runtimeFixtureInput(f), SourceCheckpoints: true, BuildID: buildID, OpenID: "first-open"}
					o.Historical.QuerySize = 1
					o.Requesters = func(context.Context, uint64) ([]rpc.Requester, error) {
						var requests []rpc.Requester
						for _, chain := range build.Executable().Chains {
							id := runtimeChainID(chain)
							node := rpc.New(nodes[id].url)
							node.RequestsPerSecond = 0
							node.Retries = 0
							client, err := rpc.NewSourceTransportClient(2, func(ctx context.Context, method string, params any) (json.RawMessage, error) {
								if method == "debug_traceBlockByNumber" {
									counts[id].Add(1)
								}
								var reply json.RawMessage
								err := node.Call(ctx, method, params, &reply)
								return reply, err
							})
							if err != nil {
								return nil, err
							}
							requests = append(requests, client)
						}
						return requests, nil
					}
					return o
				}
				closeWriter := func(r *RuntimeRunner) {
					t.Helper()
					if err := r.Close(ctx); err != nil {
						t.Fatal(err)
					}
				}
				run := func(r *RuntimeRunner) []map[string]any {
					t.Helper()
					if result, err := r.Run(ctx); err != nil || !result.Ready || !result.Completed {
						t.Fatalf("run %+v: %v", result, err)
					}
					reader := r.domains.BusinessReader()
					rows, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT chain_id::text,id,value FROM account ORDER BY chain_id,id")
					if err != nil {
						t.Fatal(err)
					}
					return rows.Rows
				}
				donor := runtimeOpen(t, backend, options("donor"))
				want := run(donor)
				coldOne, coldTwo := counts[101].Swap(0), counts[202].Swap(0)
				if len(want) != 14 || coldOne != 2 || coldTwo != 2 {
					t.Fatalf("cold run rows %v, trace requests %v/%v", want, coldOne, coldTwo)
				}
				expected := map[string]string{"1/transfer_to": "10", "2/transfer_from": "13", "2/call": "[7]=42", "1/block": "block", "2/block": "block", "1/tx_to": "tx_to", "2/tx_from": "tx_from"}
				for _, row := range want {
					if value, ok := expected[fmt.Sprint(row["id"])]; !ok || value != row["value"] {
						t.Fatalf("unexpected cold callback row: %v", row)
					}
				}
				o := options("recipient")
				target := runtimeOpen(t, backend, o)
				for range 2 {
					if err := target.SeedFinalizedTraces(ctx, donor, 101); err != nil {
						t.Fatal(err)
					}
				}
				closeWriter(target)
				closeWriter(donor)
				o.OpenID = "restart-before-backfill"
				target = runtimeOpen(t, backend, o)
				got := run(target)
				closeWriter(target)
				if counts[101].Load() != 0 || counts[202].Load() != 2 || !reflect.DeepEqual(got, want) {
					t.Fatalf("warm trace reads %d/%d rows %v, expected %v", counts[101].Load(), counts[202].Load(), got, want)
				}
			})
		}
	}
}

// A fresh deployment with a later finality boundary can reuse factory-derived
// CALLs and previously scanned empty blocks. The donor's live suffix is cold.
func TestSeedFactoryTraceCoverage(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			ctx := t.Context()
			g := factoryTraceGoldens(t)
			node, _ := factoryTraceRPC(t, 4, g)
			options := func(id string, window uint64, receipts bool) (RuntimeOptions, finiteFixture) {
				build := factoryTraceBuild(t, node.p, g, 1, window, true, receipts, factoryTraceHandler(g, receipts))
				f := newManagedFiniteFixture(t, backend, build)
				return RuntimeOptions{Historical: runtimeFixtureInput(f), SourceCheckpoints: true, FactorySources: true, BuildID: id, OpenID: "first", Requesters: runtimeFactory(node.p, new([]uint64))}, f
			}
			donorOpts, _ := options("donor", 1, true)
			donor := runtimeOpen(t, backend, donorOpts)
			if out, err := donor.Run(ctx); err != nil || !out.Completed || !out.Ready {
				t.Fatalf("donor run %+v: %v", out, err)
			}
			targetOpts, fixture := options("recipient", 0, false)
			target := runtimeOpen(t, backend, targetOpts)
			if err := target.Close(ctx); err != nil {
				t.Fatal(err)
			}
			syncFixture := finiteFixture{backend: backend, options: targetOpts.Historical}
			storage := &syncFixture.options.Owned.Storage
			storage.BusinessDirectory = storage.SyncDirectory
			ns := fmt.Sprintf("%q.", storage.SyncNamespace+"_rpc_1")
			// The oracle has a root CALL at chain 1, block 2, transaction 0.
			managedInspect(t, syncFixture, func(db store.Backend) {
				if err := db.Exec(ctx, "INSERT INTO "+ns+`traces (chain_id,block_number,transaction_index,trace_address,"from",input,type,gas,gas_used) VALUES (1,2,0,'{}','0x00','0x','CALL',0,0)`); err != nil {
					t.Fatal(err)
				}
			})
			targetOpts.OpenID = "conflicting-trace"
			target = runtimeOpen(t, backend, targetOpts)
			if err := target.SeedFinalizedTraces(ctx, donor, 1); err == nil || !strings.Contains(err.Error(), "conflicting finalized cache row") {
				t.Fatalf("trace conflict: %v", err)
			}
			if err := target.Close(ctx); err != nil {
				t.Fatal(err)
			}
			managedInspect(t, syncFixture, func(db store.Backend) {
				for _, table := range []string{"blocks", "transactions", "transaction_receipts", "factory_addresses", "intervals"} {
					if rows := managedRows(t, db, "SELECT 1 FROM "+ns+table+" LIMIT 1"); len(rows) != 0 {
						t.Fatalf("trace conflict published rows in %s", table)
					}
				}
				if rows := managedRows(t, db, "DELETE FROM "+ns+`traces RETURNING "from"`); len(rows) != 1 || rows[0]["from"] != "0x00" {
					t.Fatalf("trace conflict changed existing rows: %v", rows)
				}
			})
			targetOpts.OpenID = "retry-after-trace-conflict"
			target = runtimeOpen(t, backend, targetOpts)
			if err := target.SeedFinalizedTraces(ctx, donor, 1); err != nil {
				t.Fatal(err)
			}
			if err := donor.Close(ctx); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			requests := map[string]int{}
			node.mu.Lock()
			node.gate = func(_ context.Context, chain uint64, method string, params []any) error {
				if method == "debug_traceBlockByNumber" {
					mu.Lock()
					requests[fmt.Sprintf("%d/%v", chain, params[0])]++
					mu.Unlock()
				}
				return nil
			}
			node.mu.Unlock()
			if out, err := target.Run(ctx); err != nil || !out.Completed || !out.Ready {
				t.Fatalf("target run %+v: %v", out, err)
			}
			if err := target.Close(ctx); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := map[string]int{"1/0x4": 1, "2/0x1": 1, "2/0x2": 1, "2/0x3": 1, "2/0x4": 1}
			if !reflect.DeepEqual(requests, want) {
				t.Fatalf("trace reads %v, want %v", requests, want)
			}
			factoryTransferRows(t, fixture, factoryTraceExpected(g, map[uint64]string{1: "old", 2: "old"}, 1))
		})
	}
}
