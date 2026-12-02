//go:build simulation

package historical

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	superassessment "github.com/ysh0566/ponder-go/parity/simulation/super-assessment"
	"github.com/ysh0566/ponder-go/store"
)

type superForkSnapshot struct {
	Tables map[string][]map[string]any
	Events map[string][][2]string
}

func TestSimulationSuperAssessmentLiveFork(t *testing.T) {
	runSuperAssessmentLiveFork(t, "")
}

func TestSimulationSuperAssessmentReplayWriteFailure(t *testing.T) {
	runSuperAssessmentLiveFork(t, "c:Transfer")
}

func runSuperAssessmentLiveFork(t *testing.T, failAfter string) {
	t.Helper()
	root := filepath.Join("..", "parity", "simulation", "super-assessment")
	var blocks map[string][]*archiveForkBlock
	var ref struct {
		Project, Selected json.RawMessage
		Canonical, Empty  superForkSnapshot
		Heads, Finish     map[uint64]store.ManagedLiveHead
		SiblingHash       string
	}
	readArchivedJSON(t, filepath.Join(root, "live-fork.json"), &ref)
	readArchivedGzip(t, filepath.Join(root, "live-blocks.json.gz"), &blocks)
	var selected map[string][]superassessment.Source
	if err := json.Unmarshal(ref.Selected, &selected); err != nil {
		t.Fatal(err)
	}
	if len(blocks["mainnet"]) != 2 || len(blocks["optimism"]) != 2 || len(blocks["base"]) != 4 || len(ref.Canonical.Tables) != 6 || len(ref.Empty.Tables) != 6 {
		t.Fatal("incomplete three-chain capture")
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			fork := newArchiveForkRPC("base", 10_500_062)
			for name, captured := range blocks {
				node := newArchiveForkNode()
				for _, src := range selected[name] {
					if src.Filter["type"] != "log" {
						continue
					}
					switch addr := src.Filter["address"].(type) {
					case string:
						node.addresses[strings.ToLower(addr)] = true
					case []any:
						for _, a := range addr {
							node.addresses[strings.ToLower(a.(string))] = true
						}
					default:
						t.Fatalf("unexpected %s log address %T", name, addr)
					}
				}
				for i, b := range captured {
					h := node.add(t, b)
					if i == 1 {
						node.start = h
					}
				}
				fork.nodes[name] = node
			}
			fork.makeSibling(fork.nodes["base"], "super-mint-empty-v1")
			server := serveArchivedRPC(t, fork.lookup)
			project, err := config.ParseSourceConfiguration(bytes.ReplaceAll(ref.Project, []byte("http://super-assessment.invalid/"), []byte(server.URL+"/")))
			if err != nil {
				t.Fatal(err)
			}
			var observed map[string][][2]string
			run := archivedForkRun{
				buildID: "super-assessment-live-fork", project: project, model: superassessment.Schema(), node: fork,
				failReplayAfter: failAfter, forkID: 8453, siblingHash: ref.SiblingHash, original: ref.Heads, finish: ref.Finish,
				functions: func() []config.SourceIndexingFunction {
					observed = make(map[string][][2]string)
					var fns []config.SourceIndexingFunction
					for _, f := range superassessment.Functions() {
						if f.Name == "b:block" {
							continue
						} // This seed's Base block sampler is outside the mint window.
						handler := f.Fn.(indexing.Handler)
						f.Fn = indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
							chain, _, err := a.Context.ChainIdentity()
							if err != nil {
								return err
							}
							id, err := a.Event.EventID()
							if err != nil {
								return err
							}
							observed[chain] = append(observed[chain], [2]string{f.Name, id})
							if err := handler(ctx, a); err != nil {
								return err
							}
							if f.Name == failAfter && chain == "base" {
								return checkSuperMintWrites(ctx, a.Context.DB, id)
							}
							return nil
						})
						fns = append(fns, f)
					}
					return fns
				},
				selectCallbacks: func(build *config.SourceIndexingBuild) error {
					graph := build.Executable()
					for i, c := range graph.Chains {
						var err error
						graph.EventCallbacks[i], err = superassessment.SelectCallbacks(graph.EventCallbacks[i], selected[c["name"].(string)])
						if err != nil {
							return err
						}
					}
					return nil
				},
				check: func(stage, ns string, read forkRead) error {
					tables := ref.Canonical.Tables
					if stage == "empty" || stage == "cold" || stage == "interrupted" {
						tables = ref.Empty.Tables
					}
					// A reopened writer retries only the Base mint, including the failed attempt.
					replaying := stage == "interrupted" || stage == "restored" || stage == "finish"
					for _, chain := range []string{"mainnet", "optimism", "base"} {
						want := ref.Canonical.Events[chain]
						if replaying && chain != "base" {
							want = nil
						}
						if !slices.Equal(observed[chain], want) {
							return fmt.Errorf("%s %s callbacks %v, want %v", stage, chain, observed[chain], want)
						}
					}
					return superassessment.CompareTables(t.Context(), func(_ context.Context, sql string, _ ...any) (store.Result, error) {
						rows, err := read(sql)
						return store.Result{Rows: rows}, err
					}, ns, tables)
				},
			}
			run.run(t, backend)
		})
	}
}

// Read all five rows from the event transaction before the injected SQL error.
func checkSuperMintWrites(ctx context.Context, db *indexing.Database, eventID string) error {
	rows, err := db.SQL(ctx, `SELECT blocks.id FROM blocks
		JOIN transactions USING (chain_id, name, id)
		JOIN transaction_receipts USING (chain_id, name, id)
		JOIN logs USING (chain_id, name, id)
		JOIN checkpoints USING (chain_id, id)
		WHERE blocks.chain_id = 8453 AND blocks.name = 'c:Transfer' AND blocks.id = $1`, eventID)
	if err != nil {
		return err
	}
	if len(rows.Rows) != 1 || rows.Rows[0]["id"] != eventID {
		return fmt.Errorf("Base mint %s did not write all five rows in its transaction", eventID)
	}
	return nil
}
