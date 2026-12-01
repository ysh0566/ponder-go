//go:build simulation

package historical

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	compact "github.com/ysh0566/ponder-go/parity/simulation/the-compact"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func compactForkRPC(t *testing.T, root string) *archiveForkRPC {
	t.Helper()
	var capture map[string][]map[string]any
	var history map[string]struct{ Logs []json.RawMessage }
	readArchivedGzip(t, filepath.Join(root, "live-blocks.json.gz"), &capture)
	readArchivedGzip(t, filepath.Join(root, "archive.json.gz"), &history)
	rpc := newArchiveForkRPC("mainnet", 21_131_315)
	for name, blocks := range capture {
		node := newArchiveForkNode()
		byHash := map[string][]json.RawMessage{}
		for _, log := range history[name].Logs {
			var row struct{ BlockHash, Address string }
			if err := json.Unmarshal(log, &row); err != nil {
				t.Fatal(err)
			}
			address := strings.ToLower(row.Address)
			if len(node.addresses) != 0 && !node.addresses[address] {
				t.Fatalf("unexpected Compact log address %s", row.Address)
			}
			node.addresses[address] = true
			byHash[row.BlockHash] = append(byHash[row.BlockHash], log)
		}
		for i, block := range blocks {
			b := &archiveForkBlock{Block: block}
			if i > 0 {
				logs := byHash[block["hash"].(string)]
				if logs == nil {
					logs = []json.RawMessage{}
				}
				var err error
				b.Logs, err = json.Marshal(logs)
				if err != nil {
					t.Fatal(err)
				}
			}
			h := node.add(t, b)
			if i == 1 {
				node.start = h
			}
		}
		if name == rpc.forkChain {
			rpc.makeSibling(node, "compact-empty-v1")
		}
		rpc.nodes[name] = node
	}
	return rpc
}

func TestSimulationTheCompactLiveFork(t *testing.T) {
	runCompactLiveFork(t, "")
}

func TestSimulationTheCompactReplayWriteFailure(t *testing.T) {
	runCompactLiveFork(t, "TheCompact:Transfer")
}

func runCompactLiveFork(t *testing.T, failAfter string) {
	t.Helper()
	root := filepath.Join("..", "parity", "simulation", "the-compact")
	var ref struct {
		Project             json.RawMessage
		Heads, Finish       map[uint64]store.ManagedLiveHead
		SiblingHash         string
		Canonical, Empty    map[string][]map[string]any
		Callbacks, Restored map[string][][2]string
	}
	readArchivedJSON(t, filepath.Join(root, "live-fork.json"), &ref)
	var model schema.Schema
	readArchivedJSON(t, filepath.Join(root, "schema.json"), &model)
	if len(model.Tables) != 12 || len(ref.Canonical) != 12 || len(ref.Empty) != 12 || len(ref.Heads) != 4 || len(ref.Finish) != 4 {
		t.Fatal("incomplete four-chain reference")
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			rpc := compactForkRPC(t, root)
			server := serveArchivedRPC(t, rpc.lookup)
			project, err := config.ParseSourceConfiguration(bytes.ReplaceAll(ref.Project, []byte("http://compact.invalid/"), []byte(server.URL+"/")))
			if err != nil {
				t.Fatal(err)
			}
			var calls map[string][][2]string
			run := archivedForkRun{
				buildID: "compact-live-fork", project: project, model: model, node: rpc,
				failReplayAfter: failAfter, forkID: 1, siblingHash: ref.SiblingHash, original: ref.Heads, finish: ref.Finish,
				functions: func() []config.SourceIndexingFunction {
					calls = map[string][][2]string{}
					fns, err := compact.Functions(func(chain, id, name string) { calls[chain] = append(calls[chain], [2]string{id, name}) })
					if err != nil {
						t.Fatal(err)
					}
					return fns
				},
				check: func(stage, ns string, read forkRead) error {
					want, transcript := ref.Canonical, ref.Callbacks
					switch stage {
					case "empty", "cold":
						want = ref.Empty
					case "interrupted":
						want, transcript = ref.Empty, ref.Restored
					case "restored", "finish":
						transcript = ref.Restored
					}
					if !reflect.DeepEqual(calls, transcript) {
						return fmt.Errorf("%s callbacks %v, want %v", stage, calls, transcript)
					}
					for _, table := range model.Tables {
						rows, err := read(compact.RowsQuery(ns, table))
						if err != nil {
							return err
						}
						expected, ok := want[table.Name]
						if !ok || len(rows) != len(expected) {
							return fmt.Errorf("%s %s has %d rows, want %d", stage, table.Name, len(rows), len(expected))
						}
						for i, row := range rows {
							if !reflect.DeepEqual(row, expected[i]) {
								return fmt.Errorf("%s %s row %d: %v, want %v", stage, table.Name, i, row, expected[i])
							}
						}
					}
					return nil
				},
			}
			run.run(t, backend)
		})
	}
}
