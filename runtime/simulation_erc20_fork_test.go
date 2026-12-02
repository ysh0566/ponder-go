//go:build simulation

package runtime

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

type erc20ForkSettings struct {
	Ordering         schema.Ordering
	ReorgWindow      uint64
	CacheRPCRequests bool
	Forks            []erc20Fork
	cacheFrom        uint64
	fullBlock        func(Block, string, bool) (json.RawMessage, error)
	checkCache       func(*testing.T, *store.Store, erc20ForkStage)
}

type erc20ForkStage struct {
	height         uint64
	wantHash       string
	emptyHash      string
	want           erc20Snapshot
	ids            []string
	removedThrough uint64
}

// The pinned simulator preserves all other header fields when publishing its empty sibling.
func erc20FullBlocks(directory string) func(Block, string, bool) (json.RawMessage, error) {
	return func(want Block, empty string, full bool) (json.RawMessage, error) {
		n, err := Number(want.Number)
		if err != nil {
			return nil, err
		}
		file, err := os.Open(filepath.Join(directory, fmt.Sprintf("%d-block.json.gz", n)))
		if err != nil {
			return nil, err
		}
		defer file.Close()
		reader, err := gzip.NewReader(file)
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		raw, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		var header struct{ Number, Hash, ParentHash, Timestamp, LogsBloom string }
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, err
		}
		if header.Number != want.Number || header.Hash != want.Hash || header.ParentHash != want.ParentHash || header.Timestamp != want.Timestamp || (want.LogsBloom != "" && header.LogsBloom != want.LogsBloom) {
			return nil, fmt.Errorf("full RPC block differs at %d", n)
		}
		if empty == "" && full {
			return raw, nil
		}
		var block map[string]json.RawMessage
		if err := json.Unmarshal(raw, &block); err != nil {
			return nil, err
		}
		if empty != "" {
			block["hash"], _ = json.Marshal(empty)
			block["logsBloom"], _ = json.Marshal("0x" + strings.Repeat("0", 512))
			block["transactions"] = json.RawMessage("[]")
		} else {
			var txs []struct{ Hash string }
			if err := json.Unmarshal(block["transactions"], &txs); err != nil {
				return nil, err
			}
			hashes := make([]string, len(txs))
			for i, tx := range txs {
				hashes[i] = tx.Hash
			}
			block["transactions"], _ = json.Marshal(hashes)
		}
		return json.Marshal(block)
	}
}

func readERC20ForkData(t *testing.T, name string, out any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "parity", "simulation", "reference-erc20", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatal(err)
	}
}

func TestSimulationReferenceERC20LiveForks(t *testing.T) {
	var schedule erc20ForkSettings
	readERC20ForkData(t, "live-forks.json", &schedule)
	if schedule.Ordering != schema.Omnichain || schedule.ReorgWindow != 50 || schedule.CacheRPCRequests || len(schedule.Forks) != 2 {
		t.Fatal("incomplete seeded fork schedule")
	}
	first, second := schedule.Forks[0], schedule.Forks[1]
	if len(first.IDs) == 0 || len(second.IDs) == 0 {
		t.Fatal("missing canonical event IDs at a shallow fork")
	}
	before := []erc20ForkStage{
		{height: first.Height - 1, want: first.Before},
		{height: first.Height, want: first.Canonical, ids: first.IDs},
		{height: first.Height, emptyHash: first.EmptyHash, want: first.Before},
		{height: first.Height, want: first.Canonical, ids: first.IDs},
		{height: second.Height, want: second.Canonical, ids: second.IDs},
		{height: second.Height, emptyHash: second.EmptyHash, want: second.Before},
	}
	after := []erc20ForkStage{{height: second.Height, want: second.Canonical, ids: second.IDs}}
	replayERC20Forks(t, schedule, before, after, func(n uint64) bool { return n == first.Height || n == second.Height })
}

func replayERC20Forks(t *testing.T, schedule erc20ForkSettings, before, after []erc20ForkStage, watch func(uint64) bool) {
	t.Helper()
	f := readSimulationERC20(t)
	settings := f.input.Value()
	settings["ordering"] = schedule.Ordering
	chain := settings["chains"].(map[string]any)["mainnet"].(map[string]any)
	chain["reorgWindow"], chain["cacheRpcRequests"] = schedule.ReorgWindow, schedule.CacheRPCRequests
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseSourceConfiguration(raw)
	if err != nil {
		t.Fatal(err)
	}

	const start, end = 13_145_000, 13_147_000
	archive := f.archive
	var tail []Block
	readERC20ForkData(t, "completion-headers.json", &tail)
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
		if block.Hash != fork.CanonicalHash {
			t.Fatalf("fork does not match source at %d", fork.Height)
		}
		// rpc-sim substitutes only the hash, bloom and transaction list.
		block.raw = nil
		block.Hash, block.LogsBloom = fork.EmptyHash, "0x"+strings.Repeat("0", 512)
		block.Transactions = []map[string]any{}
		branch := simulationArchive{Blocks: slices.Concat(archive.Blocks, []Block{block}), Logs: archive.Logs}
		nodes[fork.EmptyHash] = simulationERC20RPC(branch)
	}

	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			open := simulationStoreOpener(t, dialect, f.model, schedule.Ordering, filepath.Join(t.TempDir(), "erc20"))
			db := open()
			var head atomic.Pointer[erc20ForkStage]
			transport := func(ctx context.Context, method string, params any) (json.RawMessage, error) {
				s := head.Load()
				if args, ok := params.([]any); ok && method == "eth_getBlockByNumber" && len(args) == 2 {
					tag, _ := args[0].(string)
					if tag == "latest" {
						tag = Hex(s.height)
					}
					n, err := Number(tag)
					if err != nil || n > s.height {
						return nil, fmt.Errorf("unpublished archive block %s, head %d", tag, s.height)
					}
					params = []any{tag, args[1]}
					if schedule.fullBlock != nil && n >= schedule.cacheFrom && n <= finalHead {
						empty := ""
						if s.emptyHash != "" && n == s.height {
							empty = s.emptyHash
						}
						return schedule.fullBlock(archive.Blocks[n-start], empty, args[1] == true)
					}
				}
				return nodes[s.emptyHash](ctx, method, params)
			}
			checkHead := func(height uint64, hash string) {
				t.Helper()
				header, err := db.SyncedBlock(t.Context(), 1, height)
				if err != nil || header == nil {
					t.Fatalf("missing stored header at %d: %v", height, err)
				}
				if header.Hash != hash {
					t.Fatalf("stored header at %d: got %s, want %s", height, header.Hash, hash)
				}
				progress, err := db.ChainProgress(t.Context(), 1)
				cp, decodeErr := checkpoint.Decode(progress)
				if err != nil || decodeErr != nil || cp.BlockNumber != height || cp.ChainID != 1 {
					t.Fatalf("business progress %q, want block %d: %v %v", progress, height, err, decodeErr)
				}
			}
			checkRemoved := func(s erc20ForkStage) {
				t.Helper()
				for h := s.height + 1; h <= s.removedThrough; h++ {
					b, err := db.SyncedBlock(t.Context(), 1, h)
					if err != nil {
						t.Fatal(err)
					}
					if b != nil {
						t.Fatalf("displaced header %d persisted with hash %s", h, b.Hash)
					}
				}
			}
			run := func(stages []erc20ForkStage, stop, cached bool) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				head.Store(&stages[0])
				var seen []string
				handler := Handler(func(ctx context.Context, c *Context) error {
					height, err := Number(c.Event.Block.Number)
					if err != nil {
						return err
					}
					if watch(height) {
						seen = append(seen, c.Event.ID)
					}
					return simulationERC20Event(ctx, c)
				})
				functions := []config.SourceIndexingFunction{{Name: "ERC20:Transfer", Fn: handler}, {Name: "ERC20:Approval", Fn: handler}}
				build := config.SourceBuildOptions{RPCTransports: map[string]rpc.TransportFunc{"mainnet": transport}}
				indexer, err := NewSourceIndexer(ctx, cfg, build, functions, db, Options{DisableCache: !cached})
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
					if s.wantHash != "" {
						hash = s.wantHash
					}
					checkHead(h, hash)
					checkRemoved(s)
					if cached && schedule.checkCache != nil {
						schedule.checkCache(t, db, s)
					}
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
			if schedule.cacheFrom != 0 {
				// Populate finalized business state with the checked-in event archive.
				run([]erc20ForkStage{{height: schedule.cacheFrom}}, true, false)
				db = open()
			}
			run(before, true, schedule.CacheRPCRequests)
			db = open()
			last := before[len(before)-1]
			checkHead(last.height, last.emptyHash)
			checkRemoved(last)
			if schedule.checkCache != nil {
				schedule.checkCache(t, db, last)
			}
			checkERC20Snapshot(t, db, last.want)
			run(slices.Concat(after, []erc20ForkStage{{height: finalHead}}), false, schedule.CacheRPCRequests)
			f.compare(t, db)
		})
	}
}
