//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/schema"
)

func TestSimulationReferenceERC20LiveRestart(t *testing.T) {
	f := readSimulationERC20(t)
	// Both fault heights belong to the pinned simulation's seeded RPC schedule.
	// The second contains three events, so a SQL failure can follow real writes.
	const opening, rpcHeight, failedHeight, end uint64 = 13_145_019, 13_145_021, 13_145_159, 13_147_000
	if f.failures[Hex(rpcHeight)] != 1 || f.failures[Hex(failedHeight)] != 1 {
		t.Fatal("fault heights differ from the upstream seed")
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			open := simulationStoreOpener(t, dialect, f.model, schema.Omnichain, filepath.Join(t.TempDir(), "erc20"))
			db := open()
			var head, rpcReads atomic.Uint64
			head.Store(opening)
			transport := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
				if args, ok := params.([]any); method == "eth_getBlockByNumber" && ok && len(args) == 2 {
					tag, _ := args[0].(string)
					if tag == "latest" {
						return f.transport(ctx, method, []any{Hex(head.Load()), args[1]})
					}
					height, err := Number(tag)
					if err != nil || height > head.Load() {
						return nil, fmt.Errorf("unpublished archive height %s", tag)
					}
					if height == rpcHeight && args[1] == true && rpcReads.Add(1) == 1 {
						return nil, fmt.Errorf("seeded archive RPC outage at %d", height)
					}
				}
				return f.transport(ctx, method, params)
			}
			var attempted []string
			handler := func(ctx context.Context, c *Context) error {
				if err := simulationERC20Event(ctx, c); err != nil {
					return err
				}
				if c.Event.Block.Number == Hex(failedHeight) {
					attempted = append(attempted, c.Event.ID)
					if len(attempted) == 2 {
						_, err := c.DB.SQL(ctx, "SELECT 1 / 0")
						return err
					}
				}
				return nil
			}
			indexer := f.indexer(t, db, transport, handler)
			err := indexer.RunIndexing(ctx, func(ready bool) {
				if ready {
					head.Store(failedHeight)
				}
			})
			var dbError interface{ SQLState() string }
			if !errors.As(err, &dbError) || dbError.SQLState() != "22012" || len(attempted) != 2 || rpcReads.Load() < 2 {
				t.Fatalf("expected live RPC retry and SQL failure after two writes: reads=%d events=%v err=%v", rpcReads.Load(), attempted, err)
			}
			db = open()
			// The header and the first event committed separately. The second
			// event's writes and checkpoint must roll back together.
			progress, err := db.ChainProgress(ctx, 1)
			if err != nil || progress != attempted[0] {
				t.Fatalf("reopened business checkpoint %q, want %q: %v", progress, attempted[0], err)
			}
			height, exists, err := db.LatestSyncedHeight(ctx, 1)
			if err != nil || !exists || height != failedHeight {
				t.Fatalf("stored header %d, want %d: %v", height, failedHeight, err)
			}
			var replayed []string
			handler = func(ctx context.Context, c *Context) error {
				if c.Event.Block.Number == Hex(failedHeight) {
					replayed = append(replayed, c.Event.ID)
				} else if len(replayed) == 0 {
					return fmt.Errorf("restart dispatched block %s before replay", c.Event.Block.Number)
				}
				return simulationERC20Event(ctx, c)
			}
			indexer = f.indexer(t, db, transport, handler)
			var advances int
			err = indexer.RunIndexing(ctx, func(ready bool) {
				if ready {
					advances++
					head.Store(end)
				}
			})
			if err != nil || advances != 2 || len(replayed) != 2 || replayed[0] != attempted[1] || replayed[1] <= replayed[0] {
				t.Fatalf("replayed %v, attempted %v, ready polls %d: %v", replayed, attempted, advances, err)
			}
			height, exists, err = db.LatestSyncedHeight(ctx, 1)
			if err != nil || !exists || height != end {
				t.Fatalf("final committed height %d, want %d: %v", height, end, err)
			}
			progress, err = db.ChainProgress(ctx, 1)
			at, decodeErr := checkpoint.Decode(progress)
			if err != nil || decodeErr != nil || at.BlockNumber != end || at.ChainID != 1 {
				t.Fatalf("final business checkpoint %q: %v %v", progress, err, decodeErr)
			}
			f.compare(t, db)
		})
	}
}
