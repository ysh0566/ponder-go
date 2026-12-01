//go:build simulation

package historical

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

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

func readAssessmentReference(t *testing.T, path string, dst any) {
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
	root := filepath.Join("..", "parity", "simulation", "assessment")
	var first assessmentSnapshot
	var ref struct {
		Project           json.RawMessage
		Canonical, Finish assessmentSnapshot
		SiblingHash       string
		Restored          assessment.Stream
		AfterReopen       map[string]assessment.Stream
	}
	readAssessmentReference(t, filepath.Join(root, "reference-first-block.json"), &first)
	readAssessmentReference(t, filepath.Join(root, "live-fork.json"), &ref)
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			rpc := loadAssessmentForkRPC(t, root)
			server := serveAssessmentRPC(t, rpc.lookup)
			cfg, err := config.ParseSourceConfiguration(bytes.ReplaceAll(ref.Project, []byte("http://assessment.invalid/"), []byte(server.URL+"/")))
			if err != nil {
				t.Fatal(err)
			}
			newBuild := func(app *assessment.Application) *config.SourceIndexingBuild {
				build, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{}, app.Functions)
				if err != nil {
					t.Fatal(err)
				}
				return build
			}
			app := assessment.New()
			f := newManagedFiniteFixture(t, backend, newBuild(app))
			f.options.Owned.Storage.Schema = assessment.Schema()
			query := assessmentStateQuery(f.options.Owned.Storage.BusinessNamespace)
			original := ref.Canonical.Heads
			sibling := maps.Clone(original)
			head := sibling[10]
			head.Hash = ref.SiblingHash
			sibling[10] = head
			var r *RuntimeRunner
			checkRows := func(ctx context.Context, want []map[string]any) error {
				reader := r.domains.BusinessReader()
				rows, e := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), query)
				if e != nil {
					return e
				}
				return compareAssessmentRows(rows.Rows, want)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			firstRun, stop := context.WithCancel(ctx)
			defer stop()
			stage := 0
			live := &RuntimeLiveOptions{PollingInterval: 10 * time.Millisecond, RetryInterval: 10 * time.Millisecond}
			live.OnProgress = func(ctx context.Context, p RuntimeLiveProgress) error {
				if p.Type != "ready" && p.Type != "block" {
					return nil
				}
				c, e := r.Control(ctx)
				if e != nil {
					return e
				}
				if !c.Serving {
					return nil
				}
				switch {
				case stage == 0 && maps.Equal(c.Cursors, original):
					if e := checkRows(ctx, ref.Canonical.Rows); e != nil {
						return e
					}
					if e := compareAssessmentStreams(app, ref.Canonical.Streams); e != nil {
						return e
					}
					stage++
					rpc.stage.Store(1)
				case stage == 1 && maps.Equal(c.Cursors, sibling):
					if c.Reorgs != 1 || rpc.siblingReads.Load() < 2 {
						return fmt.Errorf("expected recovery after RPC failure, reorgs=%d sibling reads=%d", c.Reorgs, rpc.siblingReads.Load())
					}
					if e := checkRows(ctx, first.Rows); e != nil {
						return e
					}
					if e := compareAssessmentStreams(app, ref.Canonical.Streams); e != nil {
						return e
					}
					stage++
					stop()
				case stage == 2 && maps.Equal(c.Cursors, original):
					// A fresh owner resumes from the finalized prefix before replaying the original tip.
					if e := checkRows(ctx, ref.Canonical.Rows); e != nil {
						return e
					}
					if e := compareAssessmentStreams(app, map[string]assessment.Stream{"optimism": ref.Restored}); e != nil {
						return e
					}
					stage++
					rpc.stage.Store(2)
				}
				return nil
			}
			o := RuntimeOptions{BuildID: "assessment-live-fork", OpenID: "initial", Historical: runtimeFixtureInput(f), SourceCheckpoints: true, Live: live}
			r = runtimeOpen(t, backend, o)
			_, err = r.Run(firstRun)
			if !errors.Is(err, context.Canceled) || stage != 2 {
				t.Fatalf("before restart stage %d: %v", stage, err)
			}
			if err = r.Close(ctx); err != nil {
				t.Fatal(err)
			}
			managedInspect(t, f, func(db store.Backend) {
				if err := compareAssessmentRows(managedRows(t, db, query), first.Rows); err != nil {
					t.Fatal(err)
				}
				ns := schema.Quote(f.options.Owned.Storage.BusinessNamespace)
				rows := managedRows(t, db, "SELECT payload::text AS payload FROM "+ns+"._ponder_go_live_control WHERE key='control'")
				var control store.ManagedLiveControl
				if len(rows) != 1 {
					t.Fatalf("persisted control rows %v", rows)
				}
				if err := json.Unmarshal([]byte(fmt.Sprint(rows[0]["payload"])), &control); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(control.Cursors, sibling) || control.Reorgs != 1 {
					t.Fatalf("cold stored cursors %+v after %d reorgs", control.Cursors, control.Reorgs)
				}
			})
			app = assessment.New()
			o.Historical.Build = newBuild(app)
			o.OpenID = "reopened"
			r = runtimeOpen(t, backend, o)
			rpc.stage.Store(0)
			result, err := r.Run(ctx)
			if err != nil || stage != 3 || !result.Recovered || !result.Completed || !result.Ready {
				t.Fatalf("reopened stage %d: %+v, %v", stage, result, err)
			}
			control, err := r.Control(ctx)
			if err != nil || !maps.Equal(control.Cursors, ref.Finish.Heads) {
				t.Fatalf("final cursors %+v, %v", control.Cursors, err)
			}
			if err := checkRows(ctx, ref.Finish.Rows); err != nil {
				t.Fatal(err)
			}
			if err := compareAssessmentStreams(app, ref.AfterReopen); err != nil {
				t.Fatal(err)
			}
		})
	}
}
