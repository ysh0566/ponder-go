//go:build simulation

package historical

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

const assessmentForkTopic = "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef"
const assessmentForkHeight = 136213301

type assessmentForkBlock struct {
	Block        map[string]any
	Logs, Traces json.RawMessage
}

type assessmentForkNode struct {
	start    uint64
	address  string
	byHeight map[uint64]*assessmentForkBlock
	byHash   map[string]*assessmentForkBlock
}

type assessmentForkRPC struct {
	nodes   map[string]*assessmentForkNode
	sibling *assessmentForkBlock
	// 0 serves the original tip, 1 its empty sibling, and 2 the last canonical block.
	stage        atomic.Uint32
	siblingReads atomic.Int32
}

func loadAssessmentForkRPC(t *testing.T, root string) *assessmentForkRPC {
	t.Helper()
	var first map[string][]assessmentRPCRecord
	var extra struct {
		Parents  map[string]map[string]any
		Optimism []*assessmentForkBlock
	}
	readAssessmentGzip(t, filepath.Join(root, "rpc-first-block.json.gz"), &first)
	readAssessmentGzip(t, filepath.Join(root, "rpc-live-fork.json.gz"), &extra)
	s := &assessmentForkRPC{nodes: map[string]*assessmentForkNode{}}
	for name, entries := range first {
		node := &assessmentForkNode{byHeight: map[uint64]*assessmentForkBlock{}, byHash: map[string]*assessmentForkBlock{}}
		b := &assessmentForkBlock{}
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
				node.address = rec.Params.([]any)[0].(map[string]any)["address"].(string)
			}
		}
		add := func(b *assessmentForkBlock) uint64 {
			height, err := strconv.ParseUint(b.Block["number"].(string), 0, 64)
			if err != nil {
				t.Fatal(err)
			}
			node.byHeight[height], node.byHash[b.Block["hash"].(string)] = b, b
			return height
		}
		add(&assessmentForkBlock{Block: extra.Parents[name]})
		node.start = add(b)
		if name == "optimism" {
			for _, item := range extra.Optimism {
				add(item)
			}
			original := node.byHeight[assessmentForkHeight]
			header := maps.Clone(original.Block)
			header["hash"] = fmt.Sprintf("0x%x", sha256.Sum256([]byte("assessment-empty-v1:"+original.Block["hash"].(string))))
			emptyRoot := crypto.Keccak256Hash([]byte{0x80}).Hex()
			header["transactionsRoot"], header["receiptsRoot"] = emptyRoot, emptyRoot
			header["transactions"], header["logsBloom"], header["gasUsed"] = []any{}, "0x"+strings.Repeat("0", 512), "0x0"
			s.sibling = &assessmentForkBlock{header, json.RawMessage("[]"), json.RawMessage("[]")}
			node.byHash[header["hash"].(string)] = s.sibling
		}
		s.nodes[name] = node
	}
	return s
}

func (s *assessmentForkRPC) lookup(name, key string) (json.RawMessage, error) {
	n := s.nodes[name]
	pos := strings.IndexByte(key, '[')
	if n == nil || pos < 0 {
		return nil, fmt.Errorf("unknown chain or request %s %s", name, key)
	}
	method := key[:pos]
	var args []any
	if err := json.Unmarshal([]byte(key[pos:]), &args); err != nil {
		return nil, err
	}
	phase := s.stage.Load()
	height := n.start
	if name == "optimism" {
		height = assessmentForkHeight
		if phase == 2 {
			height++
		}
	}
	byNumber := func(tag any) *assessmentForkBlock {
		h := height
		if tag != "latest" {
			v, err := strconv.ParseUint(fmt.Sprint(tag), 0, 64)
			if err != nil || v > height {
				return nil
			}
			h = v
		}
		if name == "optimism" && h == assessmentForkHeight && phase == 1 {
			return s.sibling
		}
		return n.byHeight[h]
	}
	byHash := func(hash any) *assessmentForkBlock {
		b := n.byHash[fmt.Sprint(hash)]
		if b != nil {
			number, err := strconv.ParseUint(b.Block["number"].(string), 0, 64)
			if err != nil || number > height {
				return nil
			}
		}
		return b
	}
	switch method {
	case "eth_getBlockByNumber", "eth_getBlockByHash":
		if len(args) != 2 || (args[1] != false && args[1] != true) {
			break
		}
		var b *assessmentForkBlock
		if method == "eth_getBlockByNumber" {
			if name == "optimism" && phase == 1 && args[0] == "latest" && s.siblingReads.Add(1) == 1 {
				return nil, errAssessmentHeadUnavailable
			}
			b = byNumber(args[0])
		} else {
			b = byHash(args[0])
		}
		if b == nil {
			break
		}
		// Parent fixtures contain headers and transaction hashes only.
		if args[1] == true && b.Traces == nil {
			break
		}
		block := b.Block
		if args[1] == false && b.Traces != nil {
			block = maps.Clone(block)
			hashes := []any{}
			for _, tx := range block["transactions"].([]any) {
				hashes = append(hashes, tx.(map[string]any)["hash"])
			}
			block["transactions"] = hashes
		}
		return json.Marshal(block)
	case "debug_traceBlockByHash", "debug_traceBlockByNumber":
		if len(args) != 2 || assessmentRPCKey("", args[1]) != `{"tracer":"callTracer"}` {
			break
		}
		b := byHash(args[0])
		if method == "debug_traceBlockByNumber" {
			b = byNumber(args[0])
		}
		if b != nil && b.Traces != nil {
			return b.Traces, nil
		}
	case "eth_getLogs":
		if len(args) != 1 {
			break
		}
		q, ok := args[0].(map[string]any)
		if !ok {
			break
		}
		addr := assessmentRPCKey("", q["address"])
		topics := assessmentRPCKey("", q["topics"])
		if addr != assessmentRPCKey("", n.address) && addr != assessmentRPCKey("", []string{n.address}) {
			break
		}
		if topics != assessmentRPCKey("", []string{assessmentForkTopic}) && topics != assessmentRPCKey("", [][]string{{assessmentForkTopic}}) {
			break
		}
		var b *assessmentForkBlock
		if len(q) == 3 {
			b = byHash(q["blockHash"])
		} else if len(q) == 4 && q["fromBlock"] == q["toBlock"] {
			b = byNumber(q["fromBlock"])
		}
		if b != nil && b.Logs != nil {
			return b.Logs, nil
		}
	}
	return nil, fmt.Errorf("unrecorded %s %s", name, key)
}
