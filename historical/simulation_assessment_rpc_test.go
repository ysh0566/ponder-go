//go:build simulation

package historical

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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

func assessmentRPCServer(t *testing.T, path string) *httptest.Server {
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
	var archive map[string][]assessmentRPCRecord
	if err := json.NewDecoder(compressed).Decode(&archive); err != nil {
		t.Fatal(err)
	}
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
		result, ok := chains[name][key]
		w.Header().Set("Content-Type", "application/json")
		reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if !ok {
			t.Errorf("%s: unrecorded RPC %s", name, key)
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
	server := assessmentRPCServer(t, filepath.Join(root, "rpc-first-block.json.gz"))
	var reference struct {
		Project json.RawMessage
		Streams map[string]assessment.Stream
		Rows    []map[string]any
	}
	input, err := os.ReadFile(filepath.Join(root, "reference-first-block.json"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.UseNumber()
	if err := decoder.Decode(&reference); err != nil {
		t.Fatal(err)
	}
	if len(reference.Rows) != 3 || len(reference.Streams) != 3 {
		t.Fatal("incomplete three-chain reference")
	}
	// The pinned project supplies ordered declarations and a reserved hostname.
	raw := bytes.ReplaceAll(reference.Project, []byte("http://assessment.invalid/"), []byte(server.URL+"/"))
	cfg, err := config.ParseSourceConfiguration(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			app := assessment.New()
			build, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, config.SourceBuildOptions{}, app.Functions)
			if err != nil {
				t.Fatal(err)
			}
			fixture := newManagedFiniteFixture(t, backend, build)
			fixture.options.Owned.Storage.Schema = assessment.Schema()
			runner := runtimeOpen(t, backend, RuntimeOptions{
				BuildID: "assessment-first-block", OpenID: "initial", SourceCheckpoints: true, Historical: runtimeFixtureInput(fixture),
			})
			result, err := runner.Run(t.Context())
			if err != nil || !result.Completed || !result.Ready {
				t.Fatalf("run: %+v, %v", result, err)
			}
			for name, want := range reference.Streams {
				if got := app.Stream(name); got != want {
					t.Errorf("%s callback stream: got %+v, want %+v", name, got, want)
				}
			}
			control, err := runner.Control(t.Context())
			if err != nil || len(control.Cursors) != len(reference.Rows) {
				t.Fatalf("chain cursors: %+v, %v", control.Cursors, err)
			}
			for _, row := range reference.Rows {
				id, err := row["chain_id"].(json.Number).Int64()
				if err != nil {
					t.Fatal(err)
				}
				cursor := control.Cursors[uint64(id)]
				cp, err := checkpoint.Decode(cursor.Checkpoint)
				if err != nil || cp.ChainID != uint64(id) || strconv.FormatUint(cp.BlockNumber, 10) != row["block_number"] || cursor.Hash != row["block_hash"] {
					t.Fatalf("chain %d cursor: %+v, %v", id, cursor, err)
				}
			}
			if err := runner.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			managedInspect(t, fixture, func(db store.Backend) {
				query := fmt.Sprintf(`SELECT chain_id, block_number::text, block_hash, log_index, transaction_hash, transaction_index FROM "%s".state ORDER BY chain_id`, fixture.options.Owned.Storage.BusinessNamespace)
				got, err := json.Marshal(managedRows(t, db, query))
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(reference.Rows)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Fatalf("state rows: got %s, want %s", got, want)
				}
			})
		})
	}
}
