//go:build simulation && assessmentarchive

package historical

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/parity/simulation/assessment"
)

const assessmentTransferTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"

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
		requests := map[string]map[string]*recordedRPCFile{}
		required := []*recordedRPCFile{}
		for chain, spec := range cfg.Contracts.Weth9.Chain {
			entries := map[string]*recordedRPCFile{}
			requests[chain] = entries
			parent := spec.StartBlock - 1
			header := &recordedRPCFile{path: filepath.Join(dir, chain, fmt.Sprintf("%d-header.json.gz", parent))}
			entries[assessmentRPCKey("eth_getBlockByNumber", []any{fmt.Sprintf("0x%x", parent), false})] = header
			required = append(required, header)
			for height := spec.StartBlock; height <= spec.EndBlock; height++ {
				tag := "0x" + strconv.FormatUint(height, 16)
				base := filepath.Join(dir, chain, strconv.FormatUint(height, 10))
				full := &recordedRPCFile{path: base + "-block.json.gz"}
				light := &recordedRPCFile{path: full.path, hashesOnly: true}
				logs := &recordedRPCFile{path: base + "-logs.json.gz"}
				trees := &recordedRPCFile{path: base + "-traces.json.gz"}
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
func assessmentRangeLogs(entries map[string]*recordedRPCFile, raw string) (json.RawMessage, error) {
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
	return runFinalizedRPC(t, backend, build, assessment.Schema(), heads, "assessment-finalized")
}
