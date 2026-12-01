//go:build simulation && superassessmentarchive

package historical

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/filter"
	superassessment "github.com/ysh0566/ponder-go/parity/simulation/super-assessment"
	"github.com/ysh0566/ponder-go/store"
)

type superRPCChain struct {
	ID uint64
}

type superRPCPlan struct {
	Chains    map[string]superRPCChain
	Callbacks map[string][]superassessment.Source
}

type superRPCBlock struct {
	Header struct{ Number, Hash, Timestamp string }
}

func superRPCData(t *testing.T, path string, target any) {
	t.Helper()
	raw, err := (&recordedRPCFile{path: path}).read()
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		t.Fatal(err)
	}
}

type superRPCLogs struct {
	address, topics any
	from, to        uint64
	rows            map[uint64][]json.RawMessage
	covered         []atomic.Bool
}

func newSuperRPCLogs(t *testing.T, dir string, f filter.Object) *superRPCLogs {
	t.Helper()
	start, end := uint64(f["fromBlock"].(float64)), uint64(f["toBlock"].(float64))
	span := &superRPCLogs{from: start, to: end, rows: map[uint64][]json.RawMessage{}, covered: make([]atomic.Bool, end-start+1)}
	var record struct {
		Query struct {
			FromBlock, ToBlock string
			Address, Topics    any
		}
		Logs []json.RawMessage
	}
	superRPCData(t, filepath.Join(dir, fmt.Sprintf("%d-%d-log-response.json.gz", start, end)), &record)
	if record.Query.FromBlock != fmt.Sprintf("0x%x", start) || record.Query.ToBlock != fmt.Sprintf("0x%x", end) || record.Query.Address == nil || record.Query.Topics == nil {
		t.Fatal("incorrect captured log query")
	}
	span.address, span.topics = record.Query.Address, record.Query.Topics
	for _, raw := range record.Logs {
		var log struct{ BlockNumber string }
		if err := json.Unmarshal(raw, &log); err != nil {
			t.Fatal(err)
		}
		n, err := strconv.ParseUint(log.BlockNumber, 0, 64)
		if err != nil || n < start || n > end {
			t.Fatalf("out-of-range recorded log %s", log.BlockNumber)
		}
		span.rows[n] = append(span.rows[n], raw)
	}
	return span
}

func (s *superRPCLogs) lookup(key string) (json.RawMessage, error) {
	var query []struct{ FromBlock, ToBlock string }
	if err := json.Unmarshal([]byte(strings.TrimPrefix(key, "eth_getLogs")), &query); err != nil || len(query) != 1 {
		return nil, fmt.Errorf("invalid RPC %s", key)
	}
	from, e1 := strconv.ParseUint(query[0].FromBlock, 0, 64)
	to, e2 := strconv.ParseUint(query[0].ToBlock, 0, 64)
	if e1 != nil || e2 != nil || from > to || from < s.from || to > s.to {
		return nil, fmt.Errorf("unrecorded log range %s", key)
	}
	want := map[string]any{"fromBlock": fmt.Sprintf("0x%x", from), "toBlock": fmt.Sprintf("0x%x", to), "address": s.address, "topics": s.topics}
	if key != assessmentRPCKey("eth_getLogs", []any{want}) {
		return nil, fmt.Errorf("unrecorded log filter %s", key)
	}
	rows := []json.RawMessage{}
	for n := from; n <= to; n++ {
		rows = append(rows, s.rows[n]...)
		s.covered[n-s.from].Store(true)
	}
	return json.Marshal(rows)
}

func superRPCServer(t *testing.T, archive string, plan superRPCPlan, blocks map[string]struct{ Blocks []superRPCBlock }) *httptest.Server {
	t.Helper()
	requests := map[string]map[string]*recordedRPCFile{}
	logs := map[string]*superRPCLogs{}
	var required []*recordedRPCFile
	for name, chain := range blocks {
		dir := filepath.Join(archive, name)
		entries := map[string]*recordedRPCFile{}
		requests[name] = entries
		callbacks := plan.Callbacks[name]
		for _, cb := range callbacks {
			if cb.Filter["type"] == "log" {
				logs[name] = newSuperRPCLogs(t, dir, cb.Filter)
			}
		}
		for i, row := range chain.Blocks {
			tag := row.Header.Number
			n, err := strconv.ParseUint(tag, 0, 64)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, strconv.FormatUint(n, 10))
			full := &recordedRPCFile{path: path + "-block.json.gz"}
			light := &recordedRPCFile{path: full.path, hashesOnly: true}
			entries[assessmentRPCKey("eth_getBlockByNumber", []any{tag, true})] = full
			entries[assessmentRPCKey("eth_getBlockByNumber", []any{tag, false})] = light
			if i == 0 {
				prior := &recordedRPCFile{path: filepath.Join(dir, fmt.Sprintf("%d-header.json.gz", n-1))}
				entries[assessmentRPCKey("eth_getBlockByNumber", []any{fmt.Sprintf("0x%x", n-1), false})] = prior
				required = append(required, prior)
			}
			if i == len(chain.Blocks)-1 {
				entries[assessmentRPCKey("eth_getBlockByNumber", []any{"latest", false})] = light
			}
			expectBlock, expectTraces := false, false
			for _, cb := range callbacks {
				f := cb.Filter
				if !filter.IsBlockInFilter(f, float64(n)) {
					continue
				}
				switch f["type"] {
				case "log":
					expectBlock = expectBlock || len(logs[name].rows[n]) > 0
				case "block":
					expectBlock = expectBlock || filter.IsBlockFilterMatched(f, filter.Object{"number": n})
				case "transaction":
					expectBlock = true
				case "trace", "transfer":
					expectBlock, expectTraces = true, true
				}
			}
			if expectBlock {
				required = append(required, full)
			}
			if expectTraces {
				trace := &recordedRPCFile{path: path + "-traces.json.gz"}
				entries[assessmentRPCKey("debug_traceBlockByNumber", []any{tag, map[string]string{"tracer": "callTracer"}})] = trace
				required = append(required, trace)
			}
			receiptPath := path + "-receipts.json.gz"
			if _, err := os.Stat(receiptPath); err == nil {
				receipts := &recordedRPCFile{path: receiptPath}
				entries[assessmentRPCKey("eth_getBlockReceipts", []any{row.Header.Hash})] = receipts
				required = append(required, receipts)
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		for _, r := range required {
			if !r.served.Load() {
				t.Fatalf("missing RPC read for %s", r.path)
			}
		}
		for chain, span := range logs {
			for i := range span.covered {
				if !span.covered[i].Load() {
					t.Fatalf("%s logs not scanned at %d", chain, span.from+uint64(i))
				}
			}
		}
	})
	return serveAssessmentRPC(t, func(name, key string) (json.RawMessage, error) {
		if rec := requests[name][key]; rec != nil {
			return rec.read()
		}
		if span := logs[name]; span != nil && strings.HasPrefix(key, "eth_getLogs[") {
			return span.lookup(key)
		}
		return nil, fmt.Errorf("unrecorded RPC %s", key)
	})
}

func TestSimulationSuperAssessmentRPC(t *testing.T) {
	archive := os.Getenv("PONDER_SUPER_ASSESSMENT_RPC_ARCHIVE")
	if !filepath.IsAbs(archive) {
		t.Fatal("set PONDER_SUPER_ASSESSMENT_RPC_ARCHIVE to the absolute capture directory")
	}
	root := filepath.Join("..", "parity", "simulation", "super-assessment")
	raw, err := os.ReadFile(filepath.Join(root, "plan.json"))
	if err != nil {
		t.Fatal(err)
	}
	var plan superRPCPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}
	var blocks map[string]struct{ Blocks []superRPCBlock }
	superRPCData(t, filepath.Join(root, "archive.json.gz"), &blocks)
	var tables map[string][]map[string]any
	superRPCData(t, filepath.Join(root, "tables.json.gz"), &tables)
	heads := map[uint64]assessmentHead{}
	for name, chain := range plan.Chains {
		span := blocks[name].Blocks
		if len(span) == 0 {
			t.Fatalf("no reference blocks for %s", name)
		}
		end := span[len(span)-1].Header
		n, err := strconv.ParseUint(end.Number, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		timestamp, err := strconv.ParseUint(end.Timestamp, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		heads[chain.ID] = assessmentHead{Number: n, Hash: end.Hash, Timestamp: &timestamp}
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			server := superRPCServer(t, archive, plan, blocks)
			cfg, err := config.ParseSourceConfiguration(bytes.ReplaceAll(raw, []byte("http://super-assessment.invalid"), []byte(server.URL)))
			if err != nil {
				t.Fatal(err)
			}
			base, err := config.BuildSourceConfig(cfg, config.SourceBuildOptions{RPCMaxConcurrency: 4})
			if err != nil {
				t.Fatal(err)
			}
			build, err := config.BuildSourceIndexing(t.Context(), cfg, base, superassessment.Functions())
			if err != nil {
				t.Fatal(err)
			}
			graph := build.Executable()
			for i, chain := range graph.Chains {
				// The original simulation applies its published seed after compilation.
				graph.EventCallbacks[i], err = superassessment.SelectCallbacks(graph.EventCallbacks[i], plan.Callbacks[chain["name"].(string)])
				if err != nil {
					t.Fatal(err)
				}
			}
			fixture := runFinalizedRPC(t, backend, build, superassessment.Schema(), heads, "super-assessment-finalized")
			managedInspect(t, fixture, func(db store.Backend) {
				if err := superassessment.CompareTables(t.Context(), db.Query, fixture.options.Owned.Storage.BusinessNamespace, tables); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
