//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
)

func TestSimulationERC20RepeatedRPCRestart(t *testing.T) {
	var schedule struct {
		Ordering                              schema.Ordering
		Start, End, FailedHeight, ReorgWindow uint64
		CacheRPCRequests                      bool
		Failures                              map[string]int
		IDs                                   []string
		BeforeRestart, Finished               erc20Snapshot
	}
	readERC20ForkData(t, "repeated-rpc.json", &schedule)
	if schedule.Ordering != schema.Multichain || schedule.ReorgWindow != 0 || schedule.CacheRPCRequests ||
		schedule.Start != 13_145_877 || schedule.End != 13_145_975 || schedule.FailedHeight != 13_145_958 ||
		schedule.Failures[Hex(schedule.FailedHeight)] != 2 || len(schedule.IDs) != 4 {
		t.Fatal("unexpected published RPC schedule or event IDs")
	}
	f := readSimulationERC20(t)
	settings := f.input.Value()
	settings["ordering"] = string(schedule.Ordering)
	contract := settings["contracts"].(map[string]any)["ERC20"].(map[string]any)
	contract["startBlock"], contract["endBlock"] = schedule.Start, schedule.End
	chain := settings["chains"].(map[string]any)["mainnet"].(map[string]any)
	chain["reorgWindow"], chain["cacheRpcRequests"] = schedule.ReorgWindow, schedule.CacheRPCRequests
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	f.input, err = config.ParseSourceConfiguration(raw)
	if err != nil {
		t.Fatal(err)
	}

	// The first node view ends at the start height. The next one exposes
	// the whole recorded window after the application first reports readiness.
	through := func(height uint64) rpc.TransportFunc {
		var a simulationArchive
		included := make(map[string]bool)
		for _, block := range f.archive.Blocks {
			number, err := Number(block.Number)
			if err != nil {
				t.Fatal(err)
			}
			if number >= schedule.Start-1 && number <= height {
				a.Blocks = append(a.Blocks, block)
				included[block.Hash] = true
			}
		}
		for _, log := range f.archive.Logs {
			if included[log.BlockHash] {
				a.Logs = append(a.Logs, log)
			}
		}
		return simulationERC20RPC(a)
	}
	opening, published := through(schedule.Start), through(schedule.End)
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			ctx := t.Context()
			open := simulationStoreOpener(t, backend, f.model, schedule.Ordering, filepath.Join(t.TempDir(), "erc20"))
			db := open()
			var live atomic.Bool
			remaining := maps.Clone(schedule.Failures)
			node := withSimulationHeaderFailures(func(ctx context.Context, method string, params any) (json.RawMessage, error) {
				if live.Load() {
					return published(ctx, method, params)
				}
				return opening(ctx, method, params)
			}, remaining)
			var attempted []string
			writer := f.indexer(t, db, node, func(ctx context.Context, c *Context) error {
				if err := simulationERC20Event(ctx, c); err != nil {
					return err
				}
				if c.Event.Block.Number == Hex(schedule.FailedHeight) {
					attempted = append(attempted, c.Event.ID)
					if len(attempted) == 3 {
						_, err := c.DB.SQL(ctx, "SELECT 1 / 0")
						return err
					}
				}
				return nil
			})
			err := writer.RunIndexing(ctx, func(ready bool) {
				if ready {
					live.Store(true)
				}
			})
			var state interface{ SQLState() string }
			if !live.Load() || !errors.As(err, &state) || state.SQLState() != "22012" || !slices.Equal(attempted, schedule.IDs[:3]) {
				t.Fatalf("faulted event IDs %v, expected %v after RPC recovery: %v", attempted, schedule.IDs[:3], err)
			}
			for tag, count := range schedule.Failures {
				n, err := Number(tag)
				if err != nil || (n <= schedule.FailedHeight && remaining[tag] != 0) || (n > schedule.FailedHeight && remaining[tag] != count) {
					t.Fatalf("remaining faults at %s: %d of %d, %v", tag, remaining[tag], count, err)
				}
			}
			db = open()
			checkERC20Snapshot(t, db, schedule.BeforeRestart)
			if at, err := db.ChainProgress(ctx, 1); err != nil || at != schedule.IDs[1] {
				t.Fatalf("reopened at %s, want %s: %v", at, schedule.IDs[1], err)
			}
			var replayed []string
			writer = f.indexer(t, db, node, func(ctx context.Context, c *Context) error {
				if c.Event.Block.Number == Hex(schedule.FailedHeight) {
					replayed = append(replayed, c.Event.ID)
				} else if len(replayed) == 0 {
					return fmt.Errorf("dispatched %s before the interrupted event", c.Event.ID)
				}
				return simulationERC20Event(ctx, c)
			})
			ready := false
			err = writer.RunIndexing(ctx, func(v bool) { ready = v })
			if err != nil || !ready || len(remaining) != 0 || !slices.Equal(replayed, schedule.IDs[2:]) {
				t.Fatalf("ready %v, replayed %v, remaining RPC faults %v: %v", ready, replayed, remaining, err)
			}
			at, err := db.ChainProgress(ctx, 1)
			cp, decodeErr := checkpoint.Decode(at)
			if err != nil || decodeErr != nil || cp.ChainID != 1 || cp.BlockNumber != schedule.End {
				t.Fatalf("final checkpoint %q: %v, %v", at, err, decodeErr)
			}
			checkERC20Snapshot(t, db, schedule.Finished)
		})
	}
}
