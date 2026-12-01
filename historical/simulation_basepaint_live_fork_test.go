//go:build simulation

package historical

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/parity/simulation/basepaint"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestSimulationBasePaintLiveFork(t *testing.T) { runBasePaintLiveFork(t, "") }

func TestSimulationBasePaintReplayWriteFailure(t *testing.T) {
	runBasePaintLiveFork(t, "BasePaintBrush:Transfer")
}

func runBasePaintLiveFork(t *testing.T, failAfter string) {
	t.Helper()
	root := filepath.Join("..", "parity", "simulation", "basepaint")
	var capture struct {
		Blocks []map[string]any
		Logs   []json.RawMessage
		Calls  []struct{ To, Data, Result string }
	}
	var ref struct {
		Project          json.RawMessage
		Canonical, Empty map[string][]string
		Callback         [3]string
		SiblingHash      string
		Heads, Finish    map[uint64]store.ManagedLiveHead
	}
	var model schema.Schema
	readArchivedJSON(t, filepath.Join(root, "schema.json"), &model)
	readArchivedJSON(t, filepath.Join(root, "live-fork.json"), &ref)
	readArchivedGzip(t, filepath.Join(root, "live-blocks.json.gz"), &capture)
	if len(capture.Blocks) != 4 || len(capture.Logs) != 1 || len(capture.Calls) != 1 || len(ref.Canonical) != 8 || len(ref.Empty) != 8 || len(model.Tables) != 8 {
		t.Fatal("incomplete BasePaint mint fixture")
	}
	var contracts struct {
		Contracts map[string]struct{ Address string }
	}
	if err := json.Unmarshal(ref.Project, &contracts); err != nil {
		t.Fatal(err)
	}
	var log struct{ BlockHash string }
	if err := json.Unmarshal(capture.Logs[0], &log); err != nil {
		t.Fatal(err)
	}
	if log.BlockHash != ref.Heads[8453].Hash {
		t.Fatal("mint log is not on the canonical tip")
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			node := newArchiveForkNode()
			for _, c := range contracts.Contracts {
				node.addresses[strings.ToLower(c.Address)] = true
			}
			fork := newArchiveForkRPC("base", 2_385_595)
			fork.nodes["base"] = node
			for i, block := range capture.Blocks {
				b := &archiveForkBlock{Block: block}
				if i > 0 {
					b.Logs = json.RawMessage("[]")
				}
				if block["hash"] == log.BlockHash {
					var err error
					b.Logs, err = json.Marshal(capture.Logs)
					if err != nil {
						t.Fatal(err)
					}
				}
				h := node.add(t, b)
				if i == 1 {
					node.start = h
				}
			}
			fork.makeSibling(node, "basepaint-empty-v1")
			call := capture.Calls[0]
			callKey := assessmentRPCKey("eth_call", []any{map[string]string{"to": call.To, "data": call.Data}, node.byHeight[fork.forkHeight].Block["number"]})
			var reads atomic.Int32
			server := serveArchivedRPC(t, func(chain, key string) (json.RawMessage, error) {
				if chain == "base" && strings.EqualFold(key, callKey) && fork.stage.Load() != 1 {
					reads.Add(1)
					return json.Marshal(call.Result)
				}
				return fork.lookup(chain, key)
			})
			source := bytes.ReplaceAll(ref.Project, []byte("http://basepaint.invalid/"), []byte(server.URL+"/"))
			project, err := config.ParseSourceConfiguration(source)
			if err != nil {
				t.Fatal(err)
			}
			var calls [][3]string
			run := archivedForkRun{
				buildID: "basepaint-brush-fork", project: project, model: model, node: fork,
				failReplayAfter: failAfter, forkID: 8453, siblingHash: ref.SiblingHash, original: ref.Heads, finish: ref.Finish,
				functions: func() []config.SourceIndexingFunction {
					calls = nil
					fns, err := basepaint.Functions(source, func(name, id, tx string) { calls = append(calls, [3]string{name, id, tx}) })
					if err != nil {
						t.Fatal(err)
					}
					return fns
				},
				check: func(stage, ns string, read forkRead) error {
					want, wantReads := ref.Canonical, int32(1)
					switch stage {
					case "empty", "cold":
						want = ref.Empty
					case "interrupted":
						want, wantReads = ref.Empty, 2
					case "restored", "finish":
						wantReads = 2
						if failAfter != "" {
							wantReads++
						}
					}
					if !slices.Equal(calls, [][3]string{ref.Callback}) || reads.Load() != wantReads {
						return fmt.Errorf("%s: got callbacks %v and %d strength reads, want %v and %d", stage, calls, reads.Load(), ref.Callback, wantReads)
					}
					for _, table := range model.Tables {
						rows, err := read("SELECT row_to_json(t)::text AS row FROM " + schema.Quote(ns) + "." + schema.Quote(table.Name) + " AS t ORDER BY 1")
						if err != nil {
							return err
						}
						expected, ok := want[table.Name]
						if !ok || len(rows) != len(expected) {
							return fmt.Errorf("%s %s has %d rows, want %d", stage, table.Name, len(rows), len(expected))
						}
						for i, row := range rows {
							if row["row"] != expected[i] {
								return fmt.Errorf("%s %s row %d: %v, want %s", stage, table.Name, i, row["row"], expected[i])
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
