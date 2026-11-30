//go:build simulation

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
)

// All three opening heads have the same timestamp. In the second poll the
// faster peers advance 36 seconds while Optimism holds the global watermark.
var wethLiveHeights = map[string][4]uint64{
	"mainnet":  {22_547_401, 22_547_404, 22_547_404, 22_547_650},
	"optimism": {136_213_345, 136_213_345, 136_213_363, 136_213_550},
	"base":     {30_618_060, 30_618_078, 30_618_078, 30_618_250},
}

type wethLiveHeads struct {
	phase     atomic.Uint32
	baseReads atomic.Uint32
}

func (h *wethLiveHeads) transports(f wethSimulation, remaining map[string]map[string]int) map[string]rpc.TransportFunc {
	clients := map[string]rpc.TransportFunc{}
	for name, archive := range f.transports {
		live := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
			if args, ok := params.([]any); method == "eth_getBlockByNumber" && ok && len(args) == 2 {
				phase := h.phase.Load()
				height := wethLiveHeights[name][phase]
				if args[0] == "latest" {
					if phase == 1 && name == "base" && h.baseReads.Add(1) == 1 {
						return nil, fmt.Errorf("Base live head unavailable")
					}
					return archive(ctx, method, []any{Hex(height), args[1]})
				}
				tag, _ := args[0].(string)
				n, err := Number(tag)
				if err != nil || n > height {
					return nil, fmt.Errorf("%s header %s above published head %d", name, tag, height)
				}
			}
			return archive(ctx, method, params)
		}
		clients[name] = withSimulationHeaderFailures(live, remaining[name])
	}
	return clients
}

func TestSimulationFeatureMultichainLiveRestart(t *testing.T) {
	f := readWETHSimulation(t)
	var want struct {
		InitialHeaderFailures map[string]map[string]int
		LaggedDeposits        int
		BeforeFailure         struct {
			Deposits, Rows                     int
			BalancesSHA256, Recipient, Balance string
		}
		OrderSHA256 string
	}
	raw, err := os.ReadFile(filepath.Join("..", "parity", "simulation", "feature-multichain", "live-restart.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	const failedHeight uint64 = 136_213_357
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			open := simulationStoreOpener(t, dialect, f.model, schema.Omnichain, filepath.Join(t.TempDir(), "weth"))
			db := open()
			var heads wethLiveHeads
			remaining := map[string]map[string]int{}
			for _, net := range wethNetworks {
				if len(want.InitialHeaderFailures[net.name]) == 0 {
					t.Fatalf("no seeded RPC failures for %s", net.name)
				}
				remaining[net.name] = maps.Clone(want.InitialHeaderFailures[net.name])
			}
			transports := heads.transports(f, remaining)
			counts := map[string]int{}
			order := sha256.New()
			committed := 0
			var last, interrupted string
			handle := func(ctx context.Context, c *Context) error {
				if c.Event.ID <= last {
					return fmt.Errorf("deposit %s did not advance past %s", c.Event.ID, last)
				}
				if err := simulationWETHDeposit(ctx, c); err != nil {
					return err
				}
				if interrupted == "" && c.Chain.ID == 10 && c.Event.Block.Number == Hex(failedHeight) && c.Event.Log.LogIndex == Hex(116) {
					if committed != want.BeforeFailure.Deposits || !strings.EqualFold(c.Event.Args.(map[string]any)["dst"].(string), want.BeforeFailure.Recipient) {
						return fmt.Errorf("wrong Optimism deposit after %d commits", committed)
					}
					interrupted = c.Event.ID
					_, err := c.DB.SQL(ctx, "SELECT 1 / 0")
					return err
				}
				fmt.Fprintf(order, "%d:%s:%s\n", c.Chain.ID, c.Event.Log.BlockHash, c.Event.Log.LogIndex)
				committed++
				counts[c.Chain.Name]++
				last = c.Event.ID
				return nil
			}
			indexer := f.indexer(t, db, transports, handle)
			err := indexer.RunIndexing(ctx, func(ready bool) {
				if !ready {
					return
				}
				switch heads.phase.Load() {
				case 0:
					heads.phase.Store(1)
				case 1:
					if committed != want.LaggedDeposits {
						t.Fatalf("Optimism held the watermark at %d deposits, got %d", want.LaggedDeposits, committed)
					}
					heads.phase.Store(2)
				default:
					t.Fatal("expected the Optimism write to fail")
				}
			})
			var sqlErr interface{ SQLState() string }
			if !errors.As(err, &sqlErr) || sqlErr.SQLState() != "22012" || heads.baseReads.Load() < 2 || interrupted == "" {
				t.Fatalf("Base reads %d, interrupted deposit %q: %v", heads.baseReads.Load(), interrupted, err)
			}
			db = open()
			// Ethereum has already finished the tied block. Optimism committed its
			// first deposit, and the tied Base block is still waiting to be indexed.
			for id, height := range map[uint64]uint64{1: 22_547_403, 10: failedHeight, 8453: 30_618_071} {
				saved, err := db.ChainProgress(ctx, id)
				position, decodeErr := checkpoint.Decode(saved)
				if err != nil || decodeErr != nil || position.ChainID != id || position.BlockNumber != height || (id == 10 && saved != last) {
					t.Fatalf("reopened checkpoint for chain %d: %q, want block %d: %v %v", id, saved, height, err, decodeErr)
				}
			}
			balances := readWETHBalances(t, db)
			digest := sha256.New()
			for _, addr := range slices.Sorted(maps.Keys(balances)) {
				fmt.Fprintf(digest, "%s:%s\n", addr, balances[addr])
			}
			prefix := want.BeforeFailure
			if len(balances) != prefix.Rows || hex.EncodeToString(digest.Sum(nil)) != prefix.BalancesSHA256 || balances[prefix.Recipient] != prefix.Balance {
				t.Fatalf("wrong balances after reopening: rows=%d hash=%x recipient balance=%s", len(balances), digest.Sum(nil), balances[prefix.Recipient])
			}
			indexer = f.indexer(t, db, transports, func(ctx context.Context, c *Context) error {
				switch committed - prefix.Deposits {
				case 0:
					if c.Event.ID != interrupted {
						return fmt.Errorf("reopened at %s, want interrupted deposit %s", c.Event.ID, interrupted)
					}
				case 1:
					if c.Chain.ID != 8453 || c.Event.Block.Number != Hex(30_618_072) {
						return fmt.Errorf("expected the tied Base block after the Optimism retry, got %s", c.Event.ID)
					}
				}
				return handle(ctx, c)
			})
			readyCount := 0
			err = indexer.RunIndexing(ctx, func(ready bool) {
				if ready {
					readyCount++
					heads.phase.Store(3)
				}
			})
			if err != nil || readyCount != 2 || hex.EncodeToString(order.Sum(nil)) != want.OrderSHA256 {
				t.Fatalf("ready polls %d, committed deposits %d, order %x: %v", readyCount, committed, order.Sum(nil), err)
			}
			for name, failures := range remaining {
				if len(failures) > 0 {
					t.Errorf("%s missed seeded RPC failures: %v", name, failures)
				}
			}
			f.compare(t, db, counts)
		})
	}
}
