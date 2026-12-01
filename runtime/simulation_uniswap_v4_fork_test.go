//go:build simulation

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

type v4ForkRange struct {
	Start, End, FinalHead, InitialHead, InitialProgress, EmptyProgress uint64
}

type v4Fork struct {
	Ranges                   map[string]v4ForkRange
	Window                   uint64
	CanonicalHash, EmptyHash string
	Callbacks                map[string]struct {
		Count  int
		SHA256 string
	}
	Snapshots map[string]map[string][]map[string]any
}

type v4Stage struct {
	name, snapshot string
	heads          map[string]uint64
	progress       map[string]Block
}

func TestSimulationUniswapV4LiveFork(t *testing.T) {
	f := readV4Simulation(t)
	var fork v4Fork
	readSimulationGzip(t, filepath.Join("..", "parity", "simulation", "uniswap-v4", "live-fork.json.gz"), &fork)
	settings := f.project.Value()
	contracts := settings["contracts"].(map[string]any)["PoolManager"].(map[string]any)["chain"].(map[string]any)
	initial := v4Stage{"initial", "initial", map[string]uint64{}, map[string]Block{}}
	empty := v4Stage{"empty", "empty", map[string]uint64{}, map[string]Block{}}
	finish := v4Stage{"finish", "finish", map[string]uint64{}, map[string]Block{}}
	var sibling rpc.TransportFunc
	for _, n := range v4Networks {
		r := fork.Ranges[n.name]
		contracts[n.name].(map[string]any)["startBlock"] = r.Start
		contracts[n.name].(map[string]any)["endBlock"] = r.End
		settings["chains"].(map[string]any)[n.name].(map[string]any)["reorgWindow"] = fork.Window
		a := f.chains[n.name]
		blocks := map[uint64]Block{}
		for _, b := range a.Blocks {
			height, err := Number(b.Number)
			if err != nil {
				t.Fatal(err)
			}
			blocks[height] = b
		}
		initial.heads[n.name], initial.progress[n.name] = r.InitialHead, blocks[r.InitialProgress]
		empty.heads[n.name], empty.progress[n.name] = r.InitialHead, blocks[r.EmptyProgress]
		finish.heads[n.name], finish.progress[n.name] = r.FinalHead, blocks[r.End]
		if n.name == "base" {
			b := blocks[r.EmptyProgress]
			if b.Hash != fork.CanonicalHash || fork.EmptyHash == b.Hash {
				t.Fatal("wrong Base fork point")
			}
			b.raw = nil
			b.Hash, b.LogsBloom, b.Transactions = fork.EmptyHash, "0x"+strings.Repeat("0", 512), []map[string]any{}
			a.Blocks = slices.Concat(a.Blocks, []Block{b})
			sibling = a.transport(n.id, n.address, v4InitializeTopic, v4SwapTopic)
			empty.heads[n.name], empty.progress[n.name] = r.EmptyProgress, b
		}
	}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	project, err := config.ParseSourceConfiguration(raw)
	if err != nil {
		t.Fatal(err)
	}
	restored := initial
	restored.name = "restored"

	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			open := simulationStoreOpener(t, dialect, f.model, schema.Omnichain, filepath.Join(t.TempDir(), "v4"))
			db := open()
			var active atomic.Pointer[v4Stage]
			var emptyReads atomic.Int32
			nodes := map[string]rpc.TransportFunc{}
			for name, transport := range f.transports {
				nodes[name] = func(ctx context.Context, method string, params any) (json.RawMessage, error) {
					stage := active.Load()
					node := transport
					onSibling := name == "base" && stage == &empty
					if onSibling {
						node = sibling
					}
					if args, ok := params.([]any); ok && method == "eth_getBlockByNumber" && len(args) == 2 {
						if args[0] == "latest" {
							if onSibling && emptyReads.Add(1) == 1 {
								return nil, fmt.Errorf("simulated Base head read failure")
							}
							params = []any{Hex(stage.heads[name]), args[1]}
						} else if h, err := Number(fmt.Sprint(args[0])); err != nil || h > stage.heads[name] {
							return nil, fmt.Errorf("%s height %v above published head %d", name, args[0], stage.heads[name])
						}
					}
					return node(ctx, method, params)
				}
			}
			runV4Stages(t, project, db, nodes, fork, &active, []*v4Stage{&initial, &empty}, true)
			if emptyReads.Load() < 2 {
				t.Fatal("Base head read was not retried")
			}
			db = open()
			empty.check(t, db, fork)
			runV4Stages(t, project, db, nodes, fork, &active, []*v4Stage{&restored, &finish}, false)
		})
	}
}

func (s *v4Stage) check(t *testing.T, db *store.Store, fork v4Fork) {
	t.Helper()
	for _, table := range []string{"pool", "swap"} {
		rows, err := db.Read(t.Context(), table)
		if err != nil {
			t.Fatal(err)
		}
		compareSimulationRows(t, table, rows.Rows, fork.Snapshots[s.snapshot][table])
	}
	for _, n := range v4Networks {
		b := s.progress[n.name]
		h, e1 := Number(b.Number)
		ts, e2 := Number(b.Timestamp)
		if e1 != nil || e2 != nil {
			t.Fatalf("%s %s invalid reference block: %v %v", s.name, n.name, e1, e2)
		}
		stored, err := db.SyncedBlock(t.Context(), n.id, h)
		if err != nil || stored == nil || stored.Hash != b.Hash {
			t.Fatalf("%s %s block %d: got %v, want %s: %v", s.name, n.name, h, stored, b.Hash, err)
		}
		cursor, err := db.ChainProgress(t.Context(), n.id)
		if err != nil || cursor != checkpoint.MustEncode(checkpoint.Block(ts, n.id, h, true)) {
			t.Fatalf("%s %s checkpoint %s, want end of %d: %v", s.name, n.name, cursor, h, err)
		}
	}
}

func runV4Stages(t *testing.T, project *config.SourceConfiguration, db *store.Store, nodes map[string]rpc.TransportFunc,
	fork v4Fork, active *atomic.Pointer[v4Stage], stages []*v4Stage, stop bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	active.Store(stages[0])
	order := sha256.New()
	count := 0
	handler := func(ctx context.Context, c *Context) error {
		if err := simulationPoolManager(ctx, c); err != nil {
			return err
		}
		fmt.Fprintln(order, c.Event.ID)
		count++
		return nil
	}
	indexer, err := NewSourceIndexer(ctx, project, config.SourceBuildOptions{RPCTransports: nodes}, v4Callbacks(handler), db, Options{})
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	err = indexer.RunIndexing(ctx, func(ready bool) {
		if !ready {
			return
		}
		if i == len(stages) {
			t.Fatal("extra ready poll")
		}
		s := stages[i]
		want := fork.Callbacks[s.name]
		if count != want.Count || fmt.Sprintf("%x", order.Sum(nil)) != want.SHA256 {
			t.Fatalf("%s callbacks: got %d %x, want %d %s", s.name, count, order.Sum(nil), want.Count, want.SHA256)
		}
		s.check(t, db, fork)
		count = 0
		order.Reset()
		i++
		if i < len(stages) {
			active.Store(stages[i])
		} else if stop {
			cancel()
		}
	})
	if i != len(stages) || (stop && !errors.Is(err, context.Canceled)) || (!stop && err != nil) {
		t.Fatalf("processed %d/%d heads: %v", i, len(stages), err)
	}
}
