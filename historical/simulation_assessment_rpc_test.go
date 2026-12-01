//go:build simulation

package historical

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/parity/simulation/assessment"
	"github.com/ysh0566/ponder-go/store"
)

type assessmentRPCRecord struct {
	Method string
	Params any
	Result json.RawMessage
}

// Match the whole request, including height, full-transaction flag, log filter and tracer.
func assessmentRPCKey(method string, params any) string {
	data, err := json.Marshal(params)
	if err != nil {
		panic(err)
	}
	return method + string(data)
}

func readAssessmentGzip(t *testing.T, path string, target any) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	if err := json.NewDecoder(compressed).Decode(target); err != nil {
		t.Fatal(err)
	}
}

func assessmentRPCServer(t *testing.T, path string) *httptest.Server {
	t.Helper()
	var archive map[string][]assessmentRPCRecord
	readAssessmentGzip(t, path, &archive)
	chains := make(map[string]map[string]json.RawMessage)
	for name, records := range archive {
		chain := make(map[string]json.RawMessage)
		for _, rec := range records {
			key := assessmentRPCKey(rec.Method, rec.Params)
			if _, ok := chain[key]; ok || len(rec.Result) == 0 || string(rec.Result) == "null" {
				t.Fatalf("%s: invalid recording for %s", name, key)
			}
			chain[key] = rec.Result
		}
		chains[name] = chain
	}
	return serveAssessmentRPC(t, func(name, key string) (json.RawMessage, error) {
		if result, ok := chains[name][key]; ok {
			return result, nil
		}
		return nil, fmt.Errorf("unrecorded RPC %s", key)
	})
}

var errAssessmentHeadUnavailable = errors.New("assessment head temporarily unavailable")

func serveAssessmentRPC(t *testing.T, lookup func(name, key string) (json.RawMessage, error)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage
			Method string
			Params any
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		key := assessmentRPCKey(req.Method, req.Params)
		result, err := lookup(name, key)
		if errors.Is(err, errAssessmentHeadUnavailable) {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			reply["error"] = map[string]any{"code": -32602, "message": "unrecorded RPC"}
		} else {
			reply["result"] = result
		}
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			t.Log(err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func TestSimulationAssessmentRPC(t *testing.T) {
	root := filepath.Join("..", "parity", "simulation", "assessment")
	runAssessmentRPC(t, root, "reference-first-block.json", runAssessmentRuntime, func(t *testing.T) *httptest.Server {
		return assessmentRPCServer(t, filepath.Join(root, "rpc-first-block.json.gz"))
	})
}

type assessmentHead struct {
	Number    uint64
	Hash      string
	Timestamp *uint64
}

type assessmentRun func(*testing.T, string, *config.SourceConfiguration, *assessment.Application, map[uint64]assessmentHead) finiteFixture

func runAssessmentRPC(t *testing.T, root, file string, run assessmentRun, newServer func(*testing.T) *httptest.Server) {
	t.Helper()
	var reference struct {
		Project json.RawMessage
		Heads   map[uint64]assessmentHead
		Streams map[string]assessment.Stream
		Rows    []map[string]any
	}
	readAssessmentReference(t, filepath.Join(root, file), &reference)
	if len(reference.Rows) != 3 || len(reference.Streams) != 3 || len(reference.Heads) != 3 {
		t.Fatal("incomplete three-chain reference")
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			server := newServer(t)
			// The pinned project supplies ordered declarations and a reserved hostname.
			raw := bytes.ReplaceAll(reference.Project, []byte("http://assessment.invalid/"), []byte(server.URL+"/"))
			cfg, err := config.ParseSourceConfiguration(raw)
			if err != nil {
				t.Fatal(err)
			}
			app := assessment.New()
			fixture := run(t, backend, cfg, app, reference.Heads)
			if err := compareAssessmentStreams(app, reference.Streams); err != nil {
				t.Fatal(err)
			}
			managedInspect(t, fixture, func(db store.Backend) {
				query := assessmentStateQuery(fixture.options.Owned.Storage.BusinessNamespace)
				if err := compareAssessmentRows(managedRows(t, db, query), reference.Rows); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func runAssessmentRuntime(t *testing.T, backend string, cfg *config.SourceConfiguration, app *assessment.Application, heads map[uint64]assessmentHead) finiteFixture {
	t.Helper()
	build, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{}, app.Functions)
	if err != nil {
		t.Fatal(err)
	}
	fixture := newManagedFiniteFixture(t, backend, build)
	fixture.options.Owned.Storage.Schema = assessment.Schema()
	runner := runtimeOpen(t, backend, RuntimeOptions{
		BuildID: "assessment-rpc", OpenID: "initial", SourceCheckpoints: true, Historical: runtimeFixtureInput(fixture),
	})
	result, err := runner.Run(t.Context())
	if err != nil || !result.Completed || !result.Ready {
		t.Fatalf("run: %+v, %v", result, err)
	}
	control, err := runner.Control(t.Context())
	if err != nil || len(control.Cursors) != len(heads) {
		t.Fatalf("chain cursors: %+v, %v", control.Cursors, err)
	}
	for id, head := range heads {
		cursor := control.Cursors[id]
		cp, err := checkpoint.Decode(cursor.Checkpoint)
		if err != nil || cp.ChainID != id || cp.BlockNumber != head.Number || cursor.Hash != head.Hash {
			t.Fatalf("chain %d cursor: %+v, want %+v, %v", id, cursor, head, err)
		}
	}
	if err := runner.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	return fixture
}
