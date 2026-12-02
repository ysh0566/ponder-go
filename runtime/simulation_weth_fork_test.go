//go:build simulation

package runtime

import (
	"context"
	"crypto/sha256"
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
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type wethOrder struct {
	Counts map[uint64]int
	SHA256 string
}

type wethSnapshot struct {
	Rows   int
	SHA256 string
}

type wethPeerFailure struct {
	BlockHash, LogIndex, Recipient, BalanceAfter string
	Committed, Resumed                           wethOrder
	BalancesBefore                               wethSnapshot
}

func (s wethPeerFailure) failDeposit(ctx context.Context, c *Context) error {
	rows, err := c.DB.SQL(ctx, "SELECT balance::text AS balance FROM account WHERE address = $1", s.Recipient)
	if err != nil {
		return err
	}
	if len(rows.Rows) != 1 || rows.Rows[0]["balance"] != s.BalanceAfter {
		return fmt.Errorf("replayed Optimism deposit did not set %s's balance to %s", s.Recipient, s.BalanceAfter)
	}
	_, err = c.DB.SQL(ctx, "SELECT 1 / 0")
	return err
}

func (s wethSnapshot) check(t *testing.T, db *store.Store) {
	t.Helper()
	balances := readWETHBalances(t, db)
	digest := sha256.New()
	for _, address := range slices.Sorted(maps.Keys(balances)) {
		fmt.Fprintf(digest, "%s:%s\n", address, balances[address])
	}
	if len(balances) != s.Rows || fmt.Sprintf("%x", digest.Sum(nil)) != s.SHA256 {
		t.Fatalf("balances: got %d rows %x, want %d rows %s", len(balances), digest.Sum(nil), s.Rows, s.SHA256)
	}
}

func TestSimulationFeatureMultichainLiveFork(t *testing.T) {
	f := readWETHSimulation(t)
	read := func(name string, dest any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "parity", "simulation", "feature-multichain", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dest); err != nil {
			t.Fatal(err)
		}
	}
	var fork struct {
		Ordering                                       schema.Ordering
		CacheRPCRequests                               bool
		ReorgWindow, Height, Time, Cut                 uint64
		CanonicalHash, EmptyHash                       string
		Canonical, EmptyReplay, RestoredReplay, Finish wethOrder
		CanonicalBalances, EmptyBalances               wethSnapshot
		InterruptedPeer                                wethPeerFailure
	}
	read("live-fork.json", &fork)
	if fork.Ordering != schema.Omnichain || fork.ReorgWindow != 50 || fork.CacheRPCRequests ||
		fork.EmptyReplay.Counts[1] == 0 || fork.EmptyReplay.Counts[10] == 0 || fork.EmptyReplay.Counts[8453] != 0 {
		t.Fatal("expected an unfinalized Base fork with real deposits on both peers")
	}
	settings := f.input.Value()
	settings["ordering"] = fork.Ordering
	for _, item := range settings["chains"].(map[string]any) {
		chain := item.(map[string]any)
		chain["reorgWindow"], chain["cacheRpcRequests"] = fork.ReorgWindow, fork.CacheRPCRequests
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	project, err := config.ParseSourceConfiguration(raw)
	if err != nil {
		t.Fatal(err)
	}
	var headers map[string][]Block
	read("confirmation-headers.json", &headers)
	type stage struct {
		published, progress map[string]Block
		sibling             bool
		order               wethOrder
		balances            *wethSnapshot
	}
	initial := stage{order: fork.Canonical, balances: &fork.CanonicalBalances}
	empty := stage{order: fork.EmptyReplay, balances: &fork.EmptyBalances, sibling: true}
	afterError := stage{progress: map[string]Block{}, balances: &fork.InterruptedPeer.BalancesBefore}
	finish := stage{order: fork.Finish}
	for _, s := range []*stage{&initial, &empty, &finish} {
		s.published, s.progress = map[string]Block{}, map[string]Block{}
	}
	nodes := map[string]rpc.TransportFunc{}
	var baseSibling rpc.TransportFunc
	for _, n := range wethNetworks {
		archive := f.archives[n.name]
		original := archive.Blocks
		pre := []Block(nil)
		if n.name == "mainnet" {
			pre = headers["beforeMainnet"]
		}
		archive.Blocks = slices.Concat(pre, original, headers[n.name])
		for i, b := range archive.Blocks {
			if i > 0 && archive.Blocks[i-1].Hash != b.ParentHash {
				t.Fatalf("disconnected %s header %s", n.name, b.Number)
			}
		}
		nodes[n.name] = archive.transport(n.id, n.address, depositTopic)
		// Base limits the common prefix. The peers' published heads stay ahead across the fork.
		for _, b := range original {
			ts, err := Number(b.Timestamp)
			if err != nil {
				t.Fatal(err)
			}
			if ts <= fork.Cut {
				initial.progress[n.name] = b
			}
			if ts <= fork.Time {
				empty.progress[n.name] = b
			}
			// At the tied timestamp Ethereum finishes its block before Optimism's first deposit fails.
			if ts < fork.Time || (ts == fork.Time && n.id == 1) {
				afterError.progress[n.name] = b
			}
			if ts > fork.Cut && initial.published[n.name].Hash == "" {
				initial.published[n.name] = b
			}
		}
		if n.name == "base" {
			initial.published[n.name] = initial.progress[n.name]
			b := empty.progress[n.name]
			if b.Number != Hex(fork.Height) || b.Hash != fork.CanonicalHash || b.Timestamp != Hex(fork.Time) || b.Hash == fork.EmptyHash {
				t.Fatal("seeded sibling does not match the canonical archive")
			}
			b.raw = nil
			b.Hash, b.LogsBloom, b.Transactions = fork.EmptyHash, "0x"+strings.Repeat("0", 512), []map[string]any{}
			branch := simulationArchive{Blocks: slices.Concat(archive.Blocks, []Block{b}), Logs: archive.Logs}
			baseSibling = branch.transport(n.id, n.address, depositTopic)
			empty.published[n.name], empty.progress[n.name] = b, b
		} else {
			empty.published[n.name] = initial.published[n.name]
		}
		finish.published[n.name] = archive.Blocks[len(archive.Blocks)-1]
		finish.progress[n.name] = original[len(original)-1]
	}
	restored := initial
	restored.order = fork.RestoredReplay
	failingEmpty, resumedEmpty := empty, empty
	resumedEmpty.order = fork.InterruptedPeer.Resumed
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			open := simulationStoreOpener(t, dialect, f.model, fork.Ordering, filepath.Join(t.TempDir(), "weth"))
			db := open()
			checkProgress := func(s stage) {
				t.Helper()
				for _, n := range wethNetworks {
					b := s.progress[n.name]
					height, err := Number(b.Number)
					if err != nil {
						t.Fatal(err)
					}
					stored, err := db.SyncedBlock(t.Context(), n.id, height)
					if err != nil || stored == nil || stored.Hash != b.Hash {
						t.Fatalf("%s stored header at %d: %v, want %s: %v", n.name, height, stored, b.Hash, err)
					}
					cursor, err := db.ChainProgress(t.Context(), n.id)
					ts, tsErr := Number(b.Timestamp)
					if err != nil || tsErr != nil || cursor != checkpoint.MustEncode(checkpoint.Block(ts, n.id, height, true)) {
						t.Fatalf("%s checkpoint %s, want end of %s: %v", n.name, cursor, b.Number, err)
					}
				}
				if s.balances != nil {
					s.balances.check(t, db)
				}
			}
			var interruptedID string
			run := func(stages []*stage, stop bool) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var active atomic.Pointer[stage]
				active.Store(stages[0])
				clients := map[string]rpc.TransportFunc{}
				for name, node := range nodes {
					clients[name] = func(ctx context.Context, method string, params any) (json.RawMessage, error) {
						s := active.Load()
						if args, ok := params.([]any); ok && method == "eth_getBlockByNumber" && len(args) == 2 {
							head := s.published[name].Number
							if args[0] == "latest" {
								params = []any{head, args[1]}
							} else {
								n, err := Number(fmt.Sprint(args[0]))
								tip, _ := Number(head)
								if err != nil || n > tip {
									return nil, fmt.Errorf("%s header %v above %s", name, args[0], head)
								}
							}
						}
						if name == "base" && s.sibling {
							return baseSibling(ctx, method, params)
						}
						return node(ctx, method, params)
					}
				}
				digest := sha256.New()
				counts := map[uint64]int{}
				handler := Handler(func(ctx context.Context, c *Context) error {
					if err := simulationWETHDeposit(ctx, c); err != nil {
						return err
					}
					target := fork.InterruptedPeer
					if active.Load() == &failingEmpty && c.Chain.ID == 10 && c.Event.Log.BlockHash == target.BlockHash && c.Event.Log.LogIndex == target.LogIndex {
						interruptedID = c.Event.ID
						return target.failDeposit(ctx, c)
					}
					if active.Load() == &resumedEmpty && c.Event.ID != interruptedID {
						return fmt.Errorf("retried deposit %s, want %s", c.Event.ID, interruptedID)
					}
					counts[c.Chain.ID]++
					fmt.Fprintf(digest, "%d:%s:%s\n", c.Chain.ID, c.Event.Log.BlockHash, c.Event.Log.LogIndex)
					return nil
				})
				indexer, err := NewSourceIndexer(ctx, project, config.SourceBuildOptions{RPCTransports: clients},
					[]config.SourceIndexingFunction{{Name: "weth9:Deposit", Fn: handler}}, db, Options{})
				if err != nil {
					t.Fatal(err)
				}
				i := 0
				err = indexer.RunIndexing(ctx, func(ready bool) {
					if !ready {
						return
					}
					if i >= len(stages) || stages[i] == &failingEmpty {
						t.Fatal("unexpected extra ready poll")
					}
					s := stages[i]
					if !maps.Equal(counts, s.order.Counts) || fmt.Sprintf("%x", digest.Sum(nil)) != s.order.SHA256 {
						t.Fatalf("stage %d (Base %s) callbacks: got %v %x, want %v %s", i, s.published["base"].Hash, counts, digest.Sum(nil), s.order.Counts, s.order.SHA256)
					}
					checkProgress(*s)
					clear(counts)
					digest.Reset()
					i++
					if i < len(stages) {
						active.Store(stages[i])
					} else if stop {
						cancel()
					}
				})
				if stages[len(stages)-1] == &failingEmpty {
					var sqlErr interface{ SQLState() string }
					want := fork.InterruptedPeer.Committed
					if i != len(stages)-1 || interruptedID == "" || !errors.As(err, &sqlErr) || sqlErr.SQLState() != "22012" ||
						!maps.Equal(counts, want.Counts) || fmt.Sprintf("%x", digest.Sum(nil)) != want.SHA256 {
						t.Fatalf("interrupted deposit %q after %v callbacks (%x): %v", interruptedID, counts, digest.Sum(nil), err)
					}
					return
				}
				if i != len(stages) || (stop && !errors.Is(err, context.Canceled)) || (!stop && err != nil) {
					t.Fatalf("processed %d of %d heads: %v", i, len(stages), err)
				}
			}
			run([]*stage{&initial, &empty}, true)
			db = open()
			checkProgress(empty)
			run([]*stage{&restored, &failingEmpty}, false)
			db = open()
			checkProgress(afterError)
			run([]*stage{&resumedEmpty, &restored, &finish}, false)
			if !maps.Equal(readWETHBalances(t, db), f.balances) {
				t.Fatal("final balances differ from the upstream account table")
			}
		})
	}
}
