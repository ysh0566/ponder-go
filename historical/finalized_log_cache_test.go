package historical

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/store"
)

func TestSeedFinalizedLogs(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			continuousRoot(t)
			g := loadOmniLogOnlyGolden(t)[0].Data
			expected := g.Cases[0].Snapshots[0].Calls
			donorRPC, _ := omniLogsRPC(t, g)
			var wrong atomic.Bool
			recipientRPC, counts := omniLogsRPCWithSelectors(t, g, nil, func(id uint64, height string) string {
				if wrong.Load() && id == 1 && height != "latest" {
					return "0x0"
				}
				return height
			})
			options := func(node *finiteRPC, name string, calls *[]string) RuntimeOptions {
				handlers := omniLogsHandlers(func() []omniLogsEvent { return expected }, calls, nil)
				if name == "new-indexer" {
					for event, original := range handlers {
						handlers[event] = func(ctx context.Context, a *indexing.HandlerArgs) error {
							if len(*calls) == 0 {
								_, err := a.Context.DB.InsertOne(ctx, "account", store.Row{"id": "deployment", "value": name}, store.Conflict{})
								if err != nil {
									return err
								}
							}
							return original(ctx, a)
						}
					}
				}
				f := newManagedFiniteFixture(t, backend, omniLogOnlyBuild(t, g, node, handlers))
				omnichainGoldenStorage(&f)
				return RuntimeOptions{Historical: runtimeFixtureInput(f), OpenID: name + "-open", BuildID: name, Requesters: runtimeFactory(node, new([]uint64))}
			}
			run := func(r *RuntimeRunner) {
				t.Helper()
				if result, err := r.Run(ctx); err != nil || !result.Ready || !result.Completed {
					t.Fatalf("run: %+v, %v", result, err)
				}
			}
			var original, rebuilt []string
			assertRows := func(r *RuntimeRunner, want ...map[string]any) {
				t.Helper()
				reader := r.domains.BusinessReader()
				rs, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT id,value FROM account ORDER BY id")
				if err != nil || !slices.EqualFunc(rs.Rows, want, maps.Equal[map[string]any, map[string]any]) {
					t.Fatalf("business rows: %v, %v; want %v", rs.Rows, err, want)
				}
			}
			donorOpts := options(donorRPC, "original-indexer", &original)
			recipientOpts := options(recipientRPC, "new-indexer", &rebuilt)
			donor := runtimeOpen(t, backend, donorOpts)
			run(donor)
			if len(original) != len(expected) {
				t.Fatalf("donor callbacks: %d, want %d", len(original), len(expected))
			}
			if err := donor.Close(ctx); err != nil {
				t.Fatal(err)
			}
			donorOpts.OpenID = "inspect-previous-deployment"
			donor = runtimeOpen(t, backend, donorOpts)
			var target *RuntimeRunner
			base := recipientOpts.Requesters
			var block atomic.Bool
			entered := make(chan struct{})
			recipientOpts.Requesters = func(ctx context.Context, generation uint64) ([]rpc.Requester, error) {
				if block.Load() {
					close(entered)
					for _, owner := range []*RuntimeRunner{target, donor} {
						if err := owner.Close(ctx); !errors.Is(err, store.ErrManagedLiveBusy) {
							return nil, fmt.Errorf("close inside cache verification: %w", err)
						}
					}
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return base(ctx, generation)
			}
			target = runtimeOpen(t, backend, recipientOpts)
			block.Store(true)
			pending, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			finished := make(chan error, 1)
			go func() { finished <- target.SeedFinalizedLogs(pending, donor, 1) }()
			select {
			case <-entered:
			case err := <-finished:
				t.Fatalf("seed stopped before verification: %v", err)
			case <-pending.Done():
				t.Fatal(pending.Err())
			}
			if _, err := target.Run(pending); !errors.Is(err, store.ErrManagedLiveBusy) {
				t.Fatalf("Run during seed: %v", err)
			}
			if err := donor.Close(pending); err != nil {
				t.Fatal(err)
			}
			if err := <-finished; !errors.Is(err, context.Canceled) {
				t.Fatalf("close during seed: %v", err)
			}
			block.Store(false)
			donorOpts.OpenID = "reopen-after-interrupted-seed"
			donor = runtimeOpen(t, backend, donorOpts)
			wrong.Store(true)
			if err := target.SeedFinalizedLogs(ctx, donor, 1); err == nil || !strings.Contains(err.Error(), "header differs") {
				t.Fatalf("mismatched finalized header: %v", err)
			}
			wrong.Store(false)
			// An existing log with a conflicting primary key must roll back the
			// preceding block inserts and leave every interval unpublished.
			if err := target.Close(ctx); err != nil {
				t.Fatal(err)
			}
			syncFixture := finiteFixture{backend: backend, options: recipientOpts.Historical}
			storage := &syncFixture.options.Owned.Storage
			storage.BusinessDirectory = storage.SyncDirectory
			ns := fmt.Sprintf("%q.", storage.SyncNamespace+"_rpc_1")
			managedInspect(t, syncFixture, func(db store.Backend) {
				err := db.Exec(ctx, "INSERT INTO "+ns+"logs (chain_id,block_number,log_index,transaction_index,block_hash,transaction_hash,address,data) VALUES (1,1,0,0,'0x00','0x00','0x00','0x00')")
				if err != nil {
					t.Fatal(err)
				}
			})
			recipientOpts.OpenID = "conflicting-cache-row"
			target = runtimeOpen(t, backend, recipientOpts)
			if err := target.SeedFinalizedLogs(ctx, donor, 1); err == nil || !strings.Contains(err.Error(), "conflicting finalized cache row") {
				t.Fatalf("cache conflict: %v", err)
			}
			if err := target.Close(ctx); err != nil {
				t.Fatal(err)
			}
			managedInspect(t, syncFixture, func(db store.Backend) {
				for _, table := range []string{"blocks", "transactions", "transaction_receipts", "intervals"} {
					if rows := managedRows(t, db, "SELECT 1 FROM "+ns+table+" LIMIT 1"); len(rows) != 0 {
						t.Fatalf("cache conflict published rows in %s", table)
					}
				}
				if rows := managedRows(t, db, "DELETE FROM "+ns+"logs RETURNING data"); len(rows) != 1 || rows[0]["data"] != "0x00" {
					t.Fatalf("conflict changed existing log: %v", rows)
				}
			})
			recipientOpts.OpenID = "retry-after-cache-conflict"
			target = runtimeOpen(t, backend, recipientOpts)
			for range 2 {
				if err := target.SeedFinalizedLogs(ctx, donor, 1); err != nil {
					t.Fatal(err)
				}
			}
			shared := map[string]any{"id": "shared", "value": strings.Join(original, "|")}
			assertRows(donor, shared)
			assertRows(target)
			if c, err := target.Control(ctx); err != nil || c.Batches != 0 || c.Activations != 0 || c.Serving {
				t.Fatalf("warm cache changed indexing progress: %+v, %v", c, err)
			}
			if err := donor.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if err := target.Close(ctx); err != nil {
				t.Fatal(err)
			}
			recipientOpts.OpenID = "reopen-seeded-deployment"
			target = runtimeOpen(t, backend, recipientOpts)
			run(target)
			if !slices.Equal(original, rebuilt) {
				t.Fatalf("rebuilt callbacks: %v, want %v", rebuilt, original)
			}
			assertRows(target, map[string]any{"id": "deployment", "value": "new-indexer"}, shared)
			counts.mu.Lock()
			defer counts.mu.Unlock()
			if counts.Logs[1] != 0 || counts.Logs[2] == 0 {
				t.Fatalf("log RPC requests, seeded chain 1 and cold chain 2: %v", counts.Logs)
			}
		})
	}
}
