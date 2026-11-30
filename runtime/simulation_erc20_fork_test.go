//go:build simulation

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

type erc20Snapshot map[string]struct {
	Rows   int
	SHA256 string
}

type erc20Fork struct {
	Height                   uint64
	CanonicalHash, EmptyHash string
	IDs                      []string
	Before, Canonical        erc20Snapshot
}

func checkERC20Snapshot(t *testing.T, db *store.Store, expected erc20Snapshot) {
	t.Helper()
	for _, table := range []string{"account", "allowance", "transfer_event", "approval_event"} {
		want, ok := expected[table]
		if !ok {
			t.Fatalf("missing upstream snapshot for %s", table)
		}
		result, err := db.Read(t.Context(), table)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, row := range result.Rows {
			data, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			lines = append(lines, string(data))
		}
		slices.Sort(lines)
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(lines, "\n"))))
		if len(lines) != want.Rows || hash != want.SHA256 {
			t.Fatalf("%s snapshot: got %d rows, digest %s; want %d rows, digest %s", table, len(lines), hash, want.Rows, want.SHA256)
		}
	}
}

func TestSimulationReferenceERC20LiveForks(t *testing.T) {
	f := readSimulationERC20(t)
	var schedule struct {
		Ordering         schema.Ordering
		ReorgWindow      uint64
		CacheRPCRequests bool
		Forks            []erc20Fork
	}
	read := func(name string, dst any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "parity", "simulation", "reference-erc20", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dst); err != nil {
			t.Fatal(err)
		}
	}
	read("live-forks.json", &schedule)
	if schedule.Ordering != schema.Omnichain || schedule.ReorgWindow != 50 || schedule.CacheRPCRequests || len(schedule.Forks) != 2 {
		t.Fatal("incomplete seeded fork schedule")
	}
	settings := f.input.Value()
	settings["ordering"] = schedule.Ordering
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

	const start, end = 13_145_000, 13_147_000
	archive := f.archive
	var tail []Block
	read("completion-headers.json", &tail)
	last := archive.Blocks[len(archive.Blocks)-1]
	for i, header := range tail {
		if header.ParentHash != last.Hash || header.Number != Hex(uint64(end+1+i)) {
			t.Fatalf("disconnected finality header %s", header.Number)
		}
		last = header
	}
	finalHead, err := Number(last.Number)
	endTime, endErr := Number(f.archive.Blocks[len(f.archive.Blocks)-1].Timestamp)
	confirmedTime, tipErr := Number(last.Timestamp)
	if err != nil || endErr != nil || tipErr != nil || finalHead <= end || confirmedTime < endTime+schedule.ReorgWindow {
		t.Fatal("missing confirmation headers", err)
	}
	archive.Blocks = slices.Concat(archive.Blocks, tail)
	nodes := map[string]rpc.TransportFunc{"": simulationERC20RPC(archive)}
	for _, fork := range schedule.Forks {
		index := fork.Height - start
		if index >= uint64(len(f.archive.Blocks)) {
			t.Fatal("fork outside captured application range")
		}
		block := archive.Blocks[index]
		if block.Hash != fork.CanonicalHash || len(fork.IDs) == 0 {
			t.Fatalf("fork does not match source at %d", fork.Height)
		}
		// rpc-sim substitutes only the hash, bloom and transaction list.
		block.raw = nil
		block.Hash, block.LogsBloom = fork.EmptyHash, "0x"+strings.Repeat("0", 512)
		block.Transactions = []map[string]any{}
		branch := simulationArchive{Blocks: slices.Concat(archive.Blocks, []Block{block}), Logs: archive.Logs}
		nodes[fork.EmptyHash] = simulationERC20RPC(branch)
	}

	type stage struct {
		height    uint64
		emptyHash string
		want      erc20Snapshot
		ids       []string
	}
	first, second := schedule.Forks[0], schedule.Forks[1]
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			open := simulationStoreOpener(t, dialect, f.model, schedule.Ordering, filepath.Join(t.TempDir(), "erc20"))
			db := open()
			var head atomic.Pointer[stage]
			transport := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
				s := head.Load()
				if args, ok := params.([]any); ok && method == "eth_getBlockByNumber" && len(args) == 2 {
					tag, _ := args[0].(string)
					if tag == "latest" {
						params = []any{Hex(s.height), args[1]}
					} else if n, err := Number(tag); err != nil || n > s.height {
						return nil, fmt.Errorf("unpublished archive block %s, head %d", tag, s.height)
					}
				}
				return nodes[s.emptyHash](ctx, method, params)
			}
			checkHead := func(height uint64, hash string) {
				t.Helper()
				header, err := db.SyncedBlock(t.Context(), 1, height)
				if err != nil || header == nil || header.Hash != hash {
					t.Fatalf("stored header at %d: %v, want %s: %v", height, header, hash, err)
				}
				progress, err := db.ChainProgress(t.Context(), 1)
				cp, decodeErr := checkpoint.Decode(progress)
				if err != nil || decodeErr != nil || cp.BlockNumber != height || cp.ChainID != 1 {
					t.Fatalf("business progress %q, want block %d: %v %v", progress, height, err, decodeErr)
				}
			}
			run := func(stages []stage, stop bool) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				head.Store(&stages[0])
				var seen []string
				handler := Handler(func(ctx context.Context, c *Context) error {
					if c.Event.Block.Number == Hex(first.Height) || c.Event.Block.Number == Hex(second.Height) {
						seen = append(seen, c.Event.ID)
					}
					return simulationERC20Event(ctx, c)
				})
				functions := []config.SourceIndexingFunction{{Name: "ERC20:Transfer", Fn: handler}, {Name: "ERC20:Approval", Fn: handler}}
				build := config.SourceBuildOptions{RPCTransports: map[string]rpc.TransportFunc{"mainnet": transport}}
				indexer, err := NewSourceIndexer(ctx, f.input, build, functions, db, Options{})
				if err != nil {
					t.Fatal(err)
				}
				i := 0
				err = indexer.RunIndexing(ctx, func(ready bool) {
					if !ready {
						return
					}
					if i >= len(stages) {
						t.Fatal("unexpected extra ready poll")
					}
					s := stages[i]
					if !slices.Equal(s.ids, seen) {
						t.Fatalf("callbacks at head %d: got %v, want %v", s.height, seen, s.ids)
					}
					seen = nil
					h := min(s.height, uint64(end))
					hash := archive.Blocks[h-start].Hash
					if s.emptyHash != "" {
						hash = s.emptyHash
					}
					checkHead(h, hash)
					if s.want != nil {
						checkERC20Snapshot(t, db, s.want)
					}
					i++
					if i < len(stages) {
						head.Store(&stages[i])
					} else if stop {
						cancel()
					}
				})
				if i != len(stages) || (stop && !errors.Is(err, context.Canceled)) || (!stop && err != nil) {
					t.Fatalf("processed %d of %d heads: %v", i, len(stages), err)
				}
			}
			run([]stage{
				{height: first.Height - 1, want: first.Before},
				{height: first.Height, want: first.Canonical, ids: first.IDs},
				{height: first.Height, emptyHash: first.EmptyHash, want: first.Before},
				{height: first.Height, want: first.Canonical, ids: first.IDs},
				{height: second.Height, want: second.Canonical, ids: second.IDs},
				{height: second.Height, emptyHash: second.EmptyHash, want: second.Before},
			}, true)
			db = open()
			checkHead(second.Height, second.EmptyHash)
			checkERC20Snapshot(t, db, second.Before)
			run([]stage{{height: second.Height, want: second.Canonical, ids: second.IDs}, {height: finalHead}}, false)
			f.compare(t, db)
		})
	}
}
