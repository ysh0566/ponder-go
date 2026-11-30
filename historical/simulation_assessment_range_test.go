//go:build simulation && assessmentarchive

package historical

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/parity/simulation/assessment"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

const assessmentTransferTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

type assessmentCapture struct {
	path       string
	hashesOnly bool
	served     atomic.Bool
}

func (c *assessmentCapture) read() (json.RawMessage, error) {
	file, err := os.Open(c.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if c.hashesOnly {
		// eth_getBlockByNumber(..., false) returns the same block with transaction hashes.
		var block map[string]json.RawMessage
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, err
		}
		var txs []struct{ Hash string }
		if err := json.Unmarshal(block["transactions"], &txs); err != nil {
			return nil, err
		}
		hashes := make([]string, len(txs))
		for i, tx := range txs {
			hashes[i] = tx.Hash
		}
		block["transactions"], err = json.Marshal(hashes)
		if err != nil {
			return nil, err
		}
		data, err = json.Marshal(block)
		if err != nil {
			return nil, err
		}
	}
	c.served.Store(true)
	return data, nil
}

func TestSimulationAssessmentRPCRange(t *testing.T) {
	dir := os.Getenv("PONDER_ASSESSMENT_RPC_ARCHIVE")
	if !filepath.IsAbs(dir) {
		t.Fatal("set PONDER_ASSESSMENT_RPC_ARCHIVE to the absolute directory populated by assessment/capture_rpc.py")
	}
	root := filepath.Join("..", "parity", "simulation", "assessment")
	var cfg struct {
		Contracts struct {
			Weth9 struct {
				Chain map[string]struct {
					Address              string
					StartBlock, EndBlock uint64
				}
			}
		}
	}
	data, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	runAssessmentRPC(t, root, "reference.json", runAssessmentFinalized, func(t *testing.T) *httptest.Server {
		requests := map[string]map[string]*assessmentCapture{}
		required := []*assessmentCapture{}
		for chain, spec := range cfg.Contracts.Weth9.Chain {
			entries := map[string]*assessmentCapture{}
			requests[chain] = entries
			parent := spec.StartBlock - 1
			header := &assessmentCapture{path: filepath.Join(dir, chain, fmt.Sprintf("%d-header.json.gz", parent))}
			entries[assessmentRPCKey("eth_getBlockByNumber", []any{fmt.Sprintf("0x%x", parent), false})] = header
			required = append(required, header)
			for height := spec.StartBlock; height <= spec.EndBlock; height++ {
				tag := "0x" + strconv.FormatUint(height, 16)
				base := filepath.Join(dir, chain, strconv.FormatUint(height, 10))
				full := &assessmentCapture{path: base + "-block.json.gz"}
				light := &assessmentCapture{path: full.path, hashesOnly: true}
				logs := &assessmentCapture{path: base + "-logs.json.gz"}
				trees := &assessmentCapture{path: base + "-traces.json.gz"}
				query := map[string]any{"fromBlock": tag, "toBlock": tag, "address": strings.ToLower(spec.Address), "topics": []string{assessmentTransferTopic}}
				entries[assessmentRPCKey("eth_getLogs", []any{query})] = logs
				entries[assessmentRPCKey("eth_getBlockByNumber", []any{tag, true})] = full
				entries[assessmentRPCKey("eth_getBlockByNumber", []any{tag, false})] = light
				entries[assessmentRPCKey("debug_traceBlockByNumber", []any{tag, map[string]string{"tracer": "callTracer"}})] = trees
				if height == spec.EndBlock {
					entries[assessmentRPCKey("eth_getBlockByNumber", []any{"latest", false})] = light
				}
				required = append(required, full, logs, trees)
			}
		}
		t.Cleanup(func() {
			if t.Failed() {
				return
			}
			for _, c := range required {
				if !c.served.Load() {
					t.Fatalf("runtime did not request %s", c.path)
				}
			}
		})
		return serveAssessmentRPC(t, func(name, key string) (json.RawMessage, error) {
			entry := requests[name][key]
			if entry == nil && strings.HasPrefix(key, "eth_getLogs[") {
				return assessmentRangeLogs(requests[name], strings.TrimPrefix(key, "eth_getLogs"))
			}
			if entry == nil {
				return nil, fmt.Errorf("unrecorded RPC %s", key)
			}
			return entry.read()
		})
	})
}

// Reassemble an inclusive eth_getLogs range from the recorded single-block partitions.
// Each lookup still matches every field of the original address and topic filter.
func assessmentRangeLogs(entries map[string]*assessmentCapture, raw string) (json.RawMessage, error) {
	var params []map[string]any
	if err := json.Unmarshal([]byte(raw), &params); err != nil || len(params) != 1 {
		return nil, fmt.Errorf("invalid log parameters %s", raw)
	}
	parseHeight := func(key string) (uint64, error) {
		tag, ok := params[0][key].(string)
		if !ok || !strings.HasPrefix(tag, "0x") {
			return 0, fmt.Errorf("invalid %s in %s", key, raw)
		}
		return strconv.ParseUint(tag[2:], 16, 64)
	}
	from, err := parseHeight("fromBlock")
	if err != nil {
		return nil, err
	}
	to, err := parseHeight("toBlock")
	if err != nil {
		return nil, err
	}
	if from > to {
		return nil, fmt.Errorf("reversed log range %s", raw)
	}
	merged := []json.RawMessage{}
	for n := from; ; n++ {
		tag := fmt.Sprintf("0x%x", n)
		params[0]["fromBlock"], params[0]["toBlock"] = tag, tag
		entry := entries[assessmentRPCKey("eth_getLogs", params)]
		if entry == nil {
			return nil, fmt.Errorf("no matching log recording for block %d in %s", n, raw)
		}
		buf, err := entry.read()
		if err != nil {
			return nil, err
		}
		var rows []json.RawMessage
		if err := json.Unmarshal(buf, &rows); err != nil {
			return nil, err
		}
		merged = append(merged, rows...)
		if n == to {
			break
		}
	}
	return json.Marshal(merged)
}

func runAssessmentFinalized(t *testing.T, backend string, cfg *config.SourceConfiguration, app *assessment.Application, heads map[uint64]assessmentHead) finiteFixture {
	t.Helper()
	base, err := config.BuildSourceConfig(cfg, config.SourceBuildOptions{RPCMaxConcurrency: 4})
	if err != nil {
		t.Fatal(err)
	}
	build, err := config.BuildSourceIndexing(t.Context(), cfg, base, app.Functions)
	if err != nil {
		t.Fatal(err)
	}
	plan := build.Executable()
	if len(plan.Chains) != len(heads) || len(plan.FinalizedBlocks) != len(heads) {
		t.Fatal("incomplete finalized RPC snapshot")
	}
	for i, chain := range plan.Chains {
		id, err := uintQuantity(chain["id"])
		head, ok := heads[id]
		block := plan.FinalizedBlocks[i]
		height, heightErr := uintQuantity(block["number"])
		if err != nil || !ok || heightErr != nil || height != head.Number || block["hash"] != head.Hash {
			t.Fatalf("chain %d finalized RPC head %v/%v, want %+v", id, block["number"], block["hash"], head)
		}
	}
	fixture := newManagedFiniteFixture(t, backend, build)
	fixture.options.Owned.Storage.Schema = assessment.Schema()
	runner, _ := managedStart(t, fixture, ManagedOptions{BuildID: "assessment-finalized", Historical: runtimeFixtureInput(fixture)})
	result, err := runner.Run(t.Context())
	if err != nil || !result.Ready || !result.Historical.Completed {
		t.Fatalf("run: ready=%t completed=%t err=%v", result.Ready, result.Historical.Completed, err)
	}
	managedClose(t, runner)
	managedInspect(t, fixture, func(db store.Backend) {
		ns := schema.Quote(fixture.options.Owned.Storage.BusinessNamespace)
		states := managedRows(t, db, fmt.Sprintf(`SELECT c.chain_id::text AS chain_id, p.checkpoint AS latest, f.checkpoint AS finalized,
            f.safe_checkpoint AS safe, r.checkpoint AS cursor FROM %[1]s._ponder_go_chains c
            JOIN %[1]s._ponder_go_progress p USING(chain_id) JOIN %[1]s._ponder_go_finalized f USING(chain_id)
            JOIN %[1]s._ponder_go_runtime_cursor r USING(chain_id)`, ns))
		if len(states) != len(heads) {
			t.Fatalf("expected %d durable chain checkpoints, got %v", len(heads), states)
		}
		for _, state := range states {
			cursor, _ := state["cursor"].(string)
			cp, err := checkpoint.Decode(cursor)
			head, ok := heads[cp.ChainID]
			if err != nil || !ok || state["chain_id"] != strconv.FormatUint(cp.ChainID, 10) || cp.BlockNumber != head.Number || state["latest"] != cursor || state["finalized"] != cursor || state["safe"] != cursor {
				t.Fatalf("durable checkpoint: %v, want chain %d at %d, %v", state, cp.ChainID, head.Number, err)
			}
		}
	})
	return fixture
}
