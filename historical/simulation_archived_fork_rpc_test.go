//go:build simulation

package historical

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/crypto"
)

type archiveForkBlock struct {
	Block                  map[string]any
	Logs, Traces, Receipts json.RawMessage
}

type archiveForkNode struct {
	start         uint64
	addresses     map[string]bool
	capturedTopic string // Empty when all logs at the contract address were captured.
	byHeight      map[uint64]*archiveForkBlock
	byHash        map[string]*archiveForkBlock
}

type archiveForkRPC struct {
	forkChain  string
	forkHeight uint64
	nodes      map[string]*archiveForkNode
	sibling    *archiveForkBlock
	// 0 serves the original tip, 1 its empty sibling, and 2 the last canonical block.
	stage        atomic.Uint32
	siblingReads atomic.Int32
}

func newArchiveForkRPC(chain string, height uint64) *archiveForkRPC {
	return &archiveForkRPC{forkChain: chain, forkHeight: height, nodes: map[string]*archiveForkNode{}}
}

func newArchiveForkNode() *archiveForkNode {
	return &archiveForkNode{addresses: map[string]bool{}, byHeight: map[uint64]*archiveForkBlock{}, byHash: map[string]*archiveForkBlock{}}
}

func (n *archiveForkNode) add(t *testing.T, b *archiveForkBlock) uint64 {
	t.Helper()
	height, err := strconv.ParseUint(b.Block["number"].(string), 0, 64)
	if err != nil {
		t.Fatal(err)
	}
	n.byHeight[height], n.byHash[b.Block["hash"].(string)] = b, b
	return height
}

func (s *archiveForkRPC) makeSibling(node *archiveForkNode, seed string) {
	original := node.byHeight[s.forkHeight]
	header := maps.Clone(original.Block)
	header["hash"] = fmt.Sprintf("0x%x", sha256.Sum256([]byte(seed+":"+original.Block["hash"].(string))))
	emptyRoot := crypto.Keccak256Hash([]byte{0x80}).Hex()
	header["transactionsRoot"], header["receiptsRoot"] = emptyRoot, emptyRoot
	header["transactions"], header["logsBloom"], header["gasUsed"] = []any{}, "0x"+strings.Repeat("0", 512), "0x0"
	s.sibling = &archiveForkBlock{Block: header, Logs: json.RawMessage("[]"), Traces: json.RawMessage("[]"), Receipts: json.RawMessage("[]")}
	node.byHash[header["hash"].(string)] = s.sibling
}

// Ethereum combines topic positions with AND and the alternatives in one position with OR.
func parseArchivedTopics(raw []json.RawMessage) ([][]string, error) {
	if len(raw) > 4 {
		return nil, fmt.Errorf("too many topic positions: %d", len(raw))
	}
	topics := make([][]string, len(raw))
	for i, v := range raw {
		if string(v) == "null" {
			continue
		}
		var one string
		if json.Unmarshal(v, &one) == nil {
			topics[i] = []string{one}
			continue
		}
		if err := json.Unmarshal(v, &topics[i]); err != nil {
			return nil, err
		}
	}
	return topics, nil
}

func archivedTopicsMatch(constraints [][]string, topics []string) bool {
	if len(constraints) > len(topics) {
		return false
	}
	for i, choices := range constraints {
		if len(choices) > 0 && !slices.Contains(choices, topics[i]) {
			return false
		}
	}
	return true
}

func (s *archiveForkRPC) lookup(name, key string) (json.RawMessage, error) {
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
	if name == s.forkChain {
		height = s.forkHeight
		if phase == 2 {
			height++
		}
	}
	byNumber := func(tag any) *archiveForkBlock {
		h := height
		if tag != "latest" {
			v, err := strconv.ParseUint(fmt.Sprint(tag), 0, 64)
			if err != nil || v > height {
				return nil
			}
			h = v
		}
		if name == s.forkChain && h == s.forkHeight && phase == 1 {
			return s.sibling
		}
		return n.byHeight[h]
	}
	byHash := func(hash any) *archiveForkBlock {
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
		var b *archiveForkBlock
		if method == "eth_getBlockByNumber" {
			if name == s.forkChain && phase == 1 && args[0] == "latest" && s.siblingReads.Add(1) == 1 {
				return nil, errArchivedHeadUnavailable
			}
			b = byNumber(args[0])
		} else {
			b = byHash(args[0])
		}
		if b == nil {
			break
		}
		// Parent fixtures contain headers and transaction hashes only.
		if args[1] == true && b.Logs == nil {
			break
		}
		block := b.Block
		if args[1] == false && b.Logs != nil {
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
	case "eth_getBlockReceipts":
		if len(args) != 1 {
			break
		}
		b := byHash(args[0])
		if b == nil {
			b = byNumber(args[0])
		}
		if b != nil && b.Receipts != nil {
			return b.Receipts, nil
		}
	case "eth_getTransactionReceipt":
		if len(args) != 1 {
			break
		}
		for number := n.start; number <= height; number++ {
			b := byNumber(fmt.Sprintf("0x%x", number))
			if b == nil || b.Receipts == nil {
				continue
			}
			var receipts []json.RawMessage
			if err := json.Unmarshal(b.Receipts, &receipts); err != nil {
				return nil, err
			}
			for _, raw := range receipts {
				var r struct{ TransactionHash string }
				if err := json.Unmarshal(raw, &r); err != nil {
					return nil, err
				}
				if args[0] == r.TransactionHash {
					return raw, nil
				}
			}
		}
	case "eth_getLogs":
		if len(args) != 1 {
			break
		}
		q, ok := args[0].(map[string]any)
		if !ok {
			break
		}
		var filter struct {
			Address                       json.RawMessage
			Topics                        []json.RawMessage
			FromBlock, ToBlock, BlockHash string
		}
		raw, err := json.Marshal(q)
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&filter); err != nil {
			return nil, err
		}
		var addresses []string
		if err := json.Unmarshal(filter.Address, &addresses); err != nil {
			var addr string
			if err := json.Unmarshal(filter.Address, &addr); err != nil {
				break
			}
			addresses = []string{addr}
		}
		if len(addresses) == 0 {
			break
		}
		for i, addr := range addresses {
			addresses[i] = strings.ToLower(addr)
			if !n.addresses[addresses[i]] {
				return nil, fmt.Errorf("address outside capture: %s", addr)
			}
		}
		topics, err := parseArchivedTopics(filter.Topics)
		if err != nil {
			return nil, err
		}
		if n.capturedTopic != "" && (len(topics) == 0 || !slices.Equal(topics[0], []string{n.capturedTopic})) {
			break
		}
		var blocks []*archiveForkBlock
		if filter.BlockHash != "" && filter.FromBlock == "" && filter.ToBlock == "" {
			blocks = []*archiveForkBlock{byHash(filter.BlockHash)}
		} else if filter.BlockHash == "" {
			lo, e1 := strconv.ParseUint(filter.FromBlock, 0, 64)
			hi, e2 := strconv.ParseUint(filter.ToBlock, 0, 64)
			if e1 != nil || e2 != nil || hi < lo || hi > height || lo < n.start {
				break
			}
			for i := lo; i <= hi; i++ {
				blocks = append(blocks, byNumber(i))
			}
		} else {
			break
		}
		result := []json.RawMessage{}
		for _, b := range blocks {
			if b == nil || b.Logs == nil {
				return nil, fmt.Errorf("logs outside capture: %s", key)
			}
			var logs []json.RawMessage
			if err := json.Unmarshal(b.Logs, &logs); err != nil {
				return nil, err
			}
			for _, log := range logs {
				var row struct {
					Address string
					Topics  []string
				}
				if err := json.Unmarshal(log, &row); err != nil {
					return nil, err
				}
				if slices.Contains(addresses, strings.ToLower(row.Address)) && archivedTopicsMatch(topics, row.Topics) {
					result = append(result, log)
				}
			}
		}
		return json.Marshal(result)
	}
	return nil, fmt.Errorf("unrecorded %s %s", name, key)
}

func TestArchivedForkRPCLogCoverage(t *testing.T) {
	node := newArchiveForkNode()
	node.addresses["0xcontract"], node.addresses["0xpeer"] = true, true
	node.start = node.add(t, &archiveForkBlock{
		Block: map[string]any{"hash": "0xblock", "number": "0x1"},
		Logs:  json.RawMessage(`[{"address":"0xcontract","topics":["0xfirst","0xsender","0xdest"]},{"address":"0xcontract","topics":["0xsecond"]},{"address":"0xpeer","topics":["0xfirst"]}]`),
	})
	rpc := newArchiveForkRPC("test", 1)
	rpc.nodes["test"] = node
	for _, tc := range []struct {
		name, filter, captured string
		want                   int // A negative count means the archive cannot answer the filter.
	}{
		{"all contract logs", `{"address":"0xcontract","blockHash":"0xblock","topics":[[]]}`, "", 2},
		{"one selector", `{"address":["0xcontract"],"fromBlock":"0x1","toBlock":"0x1","topics":[["0xsecond"]]}`, "", 1},
		{"multiple selectors", `{"address":"0xcontract","blockHash":"0xblock","topics":[["0xfirst","0xsecond"]]}`, "", 2},
		{"indexed alternatives", `{"address":"0xcontract","blockHash":"0xblock","topics":["0xfirst",null,["0xother","0xdest"]]}`, "", 1},
		{"wildcard position absent from log", `{"address":"0xcontract","blockHash":"0xblock","topics":["0xsecond",null]}`, "", 0},
		{"other sender", `{"address":"0xcontract","blockHash":"0xblock","topics":["0xfirst","0xother"]}`, "0xfirst", 0},
		{"too many topic positions", `{"address":"0xcontract","blockHash":"0xblock","topics":[null,null,null,null,null]}`, "", -1},
		{"two addresses", `{"address":["0xCONTRACT","0xpeer"],"blockHash":"0xblock","topics":["0xfirst"]}`, "", 2},
		{"partially unrecorded addresses", `{"address":["0xcontract","0xother"],"blockHash":"0xblock"}`, "", -1},
		{"different contract", `{"address":"0xother","blockHash":"0xblock"}`, "", -1},
		{"unrecorded selector", `{"address":"0xcontract","blockHash":"0xblock","topics":["0xsecond"]}`, "0xfirst", -1},
		{"wildcard on partial archive", `{"address":"0xcontract","blockHash":"0xblock"}`, "0xfirst", -1},
		{"unrecognized constraint", `{"address":"0xcontract","blockHash":"0xblock","extra":1}`, "", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node.capturedTopic = tc.captured
			raw, err := rpc.lookup("test", "eth_getLogs["+tc.filter+"]")
			if tc.want < 0 {
				if err == nil {
					t.Fatalf("expected unrecorded filter, got %s", raw)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var logs []json.RawMessage
			if err := json.Unmarshal(raw, &logs); err != nil || len(logs) != tc.want {
				t.Fatalf("got %s, %v; want %d logs", raw, err, tc.want)
			}
		})
	}
}
