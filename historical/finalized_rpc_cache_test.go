package historical

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/store"
)

func TestSeedFinalizedRPCResults(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			continuousRoot(t)
			ctx := t.Context()
			const address = "0x1111111111111111111111111111111111111111"
			contractABI, err := abi.Parse(`[{"type":"function","name":"value","stateMutability":"view","inputs":[],"outputs":[{"type":"uint256"}]}]`)
			if err != nil {
				t.Fatal(err)
			}
			call := indexing.ContractCall{ABI: contractABI, Address: address, FunctionName: "value"}
			options := func(node *finiteRPC, name string, donor bool) RuntimeOptions {
				handler := func(ctx context.Context, a *indexing.HandlerArgs) error {
					height, err := finiteNumber(a)
					if err != nil {
						return err
					}
					reads := []indexing.BalanceOptions{{}}
					if height == 1 {
						reads = append(reads, indexing.BalanceOptions{Cache: "immutable"})
						if donor {
							// The test node answers this explicit read above the donor anchor.
							reads = append(reads, indexing.BalanceOptions{BlockNumber: big.NewInt(3)})
						}
					}
					for _, read := range reads {
						balance, err := a.Context.Client.GetBalance(ctx, address, read)
						if err != nil {
							return err
						}
						if balance.Cmp(big.NewInt(42)) != 0 {
							return fmt.Errorf("unexpected balance %s", balance)
						}
						value, err := a.Context.Client.ReadContract(ctx, call, indexing.ReadContractOptions{BlockOptions: read})
						if err != nil || fmt.Sprint(value) != "42" {
							return fmt.Errorf("contract value %v: %v", value, err)
						}
					}
					return finiteIncrement(ctx, a)
				}
				build := finiteBuild(t, node, node.end, true, handler, nil)
				if !donor {
					build.Executable().Chains[1]["cacheRpcRequests"] = false
				}
				f := newManagedFiniteFixture(t, backend, build)
				return RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: name, OpenID: "initial", Requesters: runtimeFactory(node, new([]uint64))}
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
			cold, warm := newFiniteRPC(t, 2), newFiniteRPC(t, 3)
			donor := runtimeOpen(t, backend, options(cold, "old", true))
			run(donor)
			opts := options(warm, "new", false)
			target := runtimeOpen(t, backend, opts)
			if err := target.SeedFinalizedRPCResults(ctx, donor, 2); err == nil || !strings.Contains(err.Error(), "caching enabled") {
				t.Fatalf("uncached chain: %v", err)
			}
			warm.setHook(func(_ context.Context, q finiteRPCRequest) error {
				if q.Chain == 1 && q.Method == "eth_getBlockByNumber" && q.Params[0] == "0x2" {
					return errors.New("donor anchor unavailable")
				}
				return nil
			})
			if err := target.SeedFinalizedRPCResults(ctx, donor, 1); err == nil || !strings.Contains(err.Error(), "donor anchor unavailable") {
				t.Fatalf("unverified donor: %v", err)
			}
			warm.setHook(nil)
			request := func(tag string) any {
				return map[string]any{"method": "eth_getBalance", "params": []any{address, tag}}
			}
			withSeedTestSync(t, target, func(ctx context.Context, sync *store.SourceSyncStore) error {
				height := uint64(2)
				return sync.InsertRPCRawRequestResults(ctx, 1, []store.SourceRPCRawResult{{Request: request("0x2"), BlockNumber: &height, Result: `"0xdead"`}})
			})
			if err := target.SeedFinalizedRPCResults(ctx, donor, 1); err == nil || !strings.Contains(err.Error(), "conflicting finalized cache row") {
				t.Fatalf("conflicting response: %v", err)
			}
			withSeedTestSync(t, target, func(ctx context.Context, sync *store.SourceSyncStore) error {
				rows, err := sync.GetRPCRawRequestResults(ctx, 1, []any{request("0x1"), request("0x2")})
				if err != nil {
					return err
				}
				if len(rows) != 2 || rows[0] != nil || rows[1] == nil || *rows[1] != `"0xdead"` {
					return fmt.Errorf("failed import did not roll back both responses")
				}
				return sync.PruneRPCRequestResults(ctx, 1, []uint64{2})
			})
			for range 2 {
				if err := target.SeedFinalizedRPCResults(ctx, donor, 1); err != nil {
					t.Fatal(err)
				}
			}
			closeWriter(donor)
			closeWriter(target)
			opts.OpenID = "reopen"
			target = runtimeOpen(t, backend, opts)
			run(target)
			db := target.domains.BusinessReader()
			rows, err := db.QueryReadOnlyInNamespace(ctx, db.Namespace(), "SELECT id, balance::text AS balance FROM account ORDER BY id")
			if err != nil || len(rows.Rows) != 2 {
				t.Fatalf("business rows %v: %v", rows, err)
			}
			for i, row := range rows.Rows {
				if row["id"] != fmt.Sprintf("chain%d", i+1) || row["balance"] != "3" {
					t.Fatalf("business rows %v", rows.Rows)
				}
			}
			for _, node := range []*finiteRPC{cold, warm} {
				for _, method := range []string{"eth_getBalance", "eth_call"} {
					calls := map[uint64]map[string]int{1: {}, 2: {}}
					for _, request := range node.snapshot() {
						if request.Method == method {
							calls[request.Chain][fmt.Sprint(request.Params[1])]++
						}
					}
					for _, tag := range []string{"0x1", "0x2", "0x3", "latest"} {
						seeded := node == warm && (tag == "0x1" || tag == "0x2")
						if (calls[1][tag] == 0) != seeded || calls[2][tag] == 0 {
							t.Fatalf("warm=%t selector %s %s RPC calls %v", node == warm, tag, method, calls)
						}
					}
				}
			}
		})
	}
}

func withSeedTestSync(t *testing.T, r *RuntimeRunner, fn func(context.Context, *store.SourceSyncStore) error) {
	t.Helper()
	ctx, scope, err := r.domains.NewRuntimeScope(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = r.domains.WithRuntimeSync(ctx, fn)
	if err = errors.Join(err, scope.Seal(t.Context())); err != nil {
		t.Fatal(err)
	}
}
