//go:build simulation

package historical

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const assessmentForkTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
const assessmentForkHeight = 136213301

func loadAssessmentForkRPC(t *testing.T, root string) *archiveForkRPC {
	t.Helper()
	var first map[string][]assessmentRPCRecord
	var extra struct {
		Parents  map[string]map[string]any
		Optimism []*archiveForkBlock
	}
	readArchivedGzip(t, filepath.Join(root, "rpc-first-block.json.gz"), &first)
	readArchivedGzip(t, filepath.Join(root, "rpc-live-fork.json.gz"), &extra)
	s := newArchiveForkRPC("optimism", assessmentForkHeight)
	for name, entries := range first {
		node := newArchiveForkNode()
		node.capturedTopic = assessmentForkTopic
		b := &archiveForkBlock{}
		for _, rec := range entries {
			switch rec.Method {
			case "eth_getBlockByNumber":
				if rec.Params.([]any)[1] == true {
					if err := json.Unmarshal(rec.Result, &b.Block); err != nil {
						t.Fatal(err)
					}
				}
			case "debug_traceBlockByNumber":
				b.Traces = rec.Result
			case "eth_getLogs":
				b.Logs = rec.Result
				address := rec.Params.([]any)[0].(map[string]any)["address"].(string)
				node.addresses[strings.ToLower(address)] = true
			}
		}
		node.add(t, &archiveForkBlock{Block: extra.Parents[name]})
		node.start = node.add(t, b)
		if name == "optimism" {
			for _, item := range extra.Optimism {
				node.add(t, item)
			}
			s.makeSibling(node, "assessment-empty-v1")
		}
		s.nodes[name] = node
	}
	return s
}
