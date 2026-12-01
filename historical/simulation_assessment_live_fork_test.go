//go:build simulation

package historical

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/parity/simulation/assessment"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type assessmentSnapshot struct {
	Rows    []map[string]any
	Streams map[string]assessment.Stream
	Heads   map[uint64]store.ManagedLiveHead
}

func readArchivedJSON(t *testing.T, path string, dst any) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.UseNumber()
	if err := d.Decode(dst); err != nil {
		t.Fatal(err)
	}
}

func assessmentStateQuery(namespace string) string {
	return "SELECT chain_id, block_number::text, block_hash, log_index, transaction_hash, transaction_index FROM " + schema.Quote(namespace) + ".state ORDER BY chain_id"
}

func compareAssessmentRows(got, want []map[string]any) error {
	a, err := json.Marshal(got)
	if err != nil {
		return err
	}
	b, err := json.Marshal(want)
	if err != nil {
		return err
	}
	if !bytes.Equal(a, b) {
		return fmt.Errorf("state rows %s, want %s", a, b)
	}
	return nil
}

func compareAssessmentStreams(app *assessment.Application, expected map[string]assessment.Stream) error {
	for name, want := range expected {
		if got := app.Stream(name); got != want {
			return fmt.Errorf("%s callback stream %+v, want %+v", name, got, want)
		}
	}
	return nil
}

func TestSimulationAssessmentLiveFork(t *testing.T) {
	runAssessmentLiveFork(t, false)
}

func TestSimulationAssessmentInterruptedForkReplay(t *testing.T) {
	runAssessmentLiveFork(t, true)
}

func runAssessmentLiveFork(t *testing.T, interrupt bool) {
	t.Helper()
	root := filepath.Join("..", "parity", "simulation", "assessment")
	var first assessmentSnapshot
	var ref struct {
		Project           json.RawMessage
		Canonical, Finish assessmentSnapshot
		SiblingHash       string
		Restored          assessment.Stream
		AfterReopen       map[string]assessment.Stream
		Interrupted       struct {
			Callback, EventID string
			Stream            assessment.Stream
		}
	}
	readArchivedJSON(t, filepath.Join(root, "reference-first-block.json"), &first)
	readArchivedJSON(t, filepath.Join(root, "live-fork.json"), &ref)
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			rpc := loadAssessmentForkRPC(t, root)
			server := serveArchivedRPC(t, rpc.lookup)
			cfg, err := config.ParseSourceConfiguration(bytes.ReplaceAll(ref.Project, []byte("http://assessment.invalid/"), []byte(server.URL+"/")))
			if err != nil {
				t.Fatal(err)
			}
			var app *assessment.Application
			run := archivedForkRun{
				buildID: "assessment-live-fork", project: cfg, model: assessment.Schema(), node: rpc,
				forkID: 10, siblingHash: ref.SiblingHash, original: ref.Canonical.Heads, finish: ref.Finish.Heads,
				functions: func() []config.SourceIndexingFunction { app = assessment.New(); return app.Functions },
				check: func(stage, ns string, read forkRead) error {
					rows, err := read(assessmentStateQuery(ns))
					if err != nil {
						return err
					}
					want := ref.Canonical
					switch stage {
					case "empty", "cold":
						want.Rows = first.Rows
					case "interrupted":
						want.Rows = first.Rows
						want.Streams = maps.Clone(ref.AfterReopen)
						want.Streams["optimism"] = ref.Interrupted.Stream
					case "restored":
						want.Streams = map[string]assessment.Stream{"optimism": ref.Restored}
					case "finish":
						want.Rows, want.Streams = ref.Finish.Rows, ref.AfterReopen
					}
					if err := compareAssessmentRows(rows, want.Rows); err != nil {
						return err
					}
					return compareAssessmentStreams(app, want.Streams)
				},
			}
			if interrupt {
				point := ref.Interrupted
				count := point.Stream.Logs + point.Stream.Calls
				if point.Callback == "" || point.EventID == "" || count < 2 || count >= ref.Restored.Logs+ref.Restored.Calls {
					t.Fatal("expected a failure inside the canonical Optimism replay")
				}
				run.failReplayAfter, run.failReplayID = point.Callback, point.EventID
			}
			run.run(t, backend)
		})
	}
}
