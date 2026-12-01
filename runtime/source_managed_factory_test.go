package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/store"
)

type managedFactoryProvider struct {
	mode     string
	large    bool
	calls    int
	maxLive  uint64
	baseline uint64
}

func managedFactoryFilter() filter.Object {
	return filter.Object{"type": "log", "id": "factory-a", "chainId": uint64(1), "address": "0x1111111111111111111111111111111111111111", "eventSelector": "0x" + strings.Repeat("a", 64), "childAddressLocation": "topic1", "fromBlock": uint64(1), "toBlock": uint64(3)}
}
func (p *managedFactoryProvider) Call(_ context.Context, m string, params, out any) error {
	p.calls++
	if p.mode == "transport" {
		return errors.New("controlled acquisition transport failure")
	}
	var result any
	switch m {
	case "eth_getBlockByHash":
		h := fmt.Sprint(params.([]any)[0])
		n, e := strconv.ParseUint(strings.TrimPrefix(h, "0x"), 16, 64)
		if e != nil {
			return e
		}
		b := realtimeControlBlock(n)
		if p.mode == "wrong-root" && n == 4 {
			b["hash"] = fmt.Sprintf("0x%064x", 99)
		}
		if p.mode == "wrong-parent" && n == 2 {
			b["number"] = "0x7"
		}
		if p.large {
			b["extraData"] = "0x" + strings.Repeat("ab", 128*1024)
			if p.calls%100 == 0 {
				goruntime.GC()
				var s goruntime.MemStats
				goruntime.ReadMemStats(&s)
				if s.HeapAlloc > p.maxLive {
					p.maxLive = s.HeapAlloc
				}
			}
		}
		result = b
	case "eth_getLogs":
		f := params.([]any)[0].(map[string]any)
		n, _ := strconv.ParseUint(strings.TrimPrefix(fmt.Sprint(f["blockHash"]), "0x"), 16, 64)
		logs := []filter.Object{}
		if n == 1 || n == 3 {
			child := "2"
			if n == 3 {
				child = "3"
			}
			b := realtimeControlBlock(n)
			logs = append(logs, filter.Object{"address": managedFactoryFilter()["address"], "blockHash": b["hash"], "blockNumber": b["number"], "transactionHash": "0x" + strings.Repeat("0", 64), "transactionIndex": "0x0", "logIndex": "0x0", "removed": false, "topics": []any{managedFactoryFilter()["eventSelector"], "0x" + strings.Repeat("0", 24) + strings.Repeat(child, 40)}, "data": "0x"})
		}
		result = logs
	default:
		return fmt.Errorf("unexpected factory reconstruction RPC %s", m)
	}
	b, e := json.Marshal(result)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, out)
}
func TestManagedFactoryBranchRestore(t *testing.T) {
	for _, mode := range []string{"valid", "transport", "wrong-root", "wrong-parent"} {
		t.Run(mode, func(t *testing.T) {
			f := managedFactoryFilter()
			children := NewSourceHistoricalChildren([]SourceFactoryChildren{{ID: "factory-a"}})
			p := &managedFactoryProvider{mode: mode}
			s, e := RestoreManagedFactoryBranch(context.Background(), p, children, realtimeControlBlock(2), []filter.Object{realtimeControlBlock(3), realtimeControlBlock(4)}, []filter.Object{{"type": "log", "address": f, "fromBlock": uint64(1), "toBlock": uint64(5)}}, SourceRealtimeChain{ID: 1})
			if mode != "valid" {
				if e == nil {
					t.Fatal("bad branch/transport accepted")
				}
				if (mode == "transport") != errors.Is(e, ErrManagedFactoryAcquisition) {
					t.Fatalf("error classification %v", e)
				}
				return
			}
			got, _ := children.Entries("factory-a")
			if len(got) != 2 || got[0].Block != 1 || got[1].Block != 3 {
				t.Fatalf("birth projection %v", got)
			}
			if len(s.childrenPerBlock) != 2 {
				t.Fatalf("retained birth provenance %v", s.childrenPerBlock)
			}
			replacement := realtimeControlBlock(3)
			replacement["hash"] = fmt.Sprintf("0x%064x", 99)
			ev, e := s.reconcileReorg(context.Background(), replacement)
			if e != nil || ev.Type != "reorg" {
				t.Fatal(ev, e)
			}
			got, _ = children.Entries("factory-a")
			if len(got) != 1 || got[0].Block != 1 {
				t.Fatalf("orphan birth survived or safe birth lost: %v", got)
			}
		})
	}
}
func TestManagedFactoryLargePrefix(t *testing.T) {
	goruntime.GC()
	var start goruntime.MemStats
	goruntime.ReadMemStats(&start)
	p := &managedFactoryProvider{large: true, baseline: start.HeapAlloc}
	children := NewSourceHistoricalChildren([]SourceFactoryChildren{{ID: "factory-a"}})
	s, e := RestoreManagedFactoryBranch(context.Background(), p, children, realtimeControlBlock(512), nil, []filter.Object{{"type": "log", "address": managedFactoryFilter(), "fromBlock": uint64(1), "toBlock": uint64(600)}}, SourceRealtimeChain{ID: 1})
	if e != nil {
		t.Fatal(e)
	}
	if len(s.childrenPerBlock) != 0 || len(s.unfinalized) != 0 {
		t.Fatal("finalized historical provenance retained")
	}
	// 512*256KiB (>128MiB) full RPC payloads may not remain reachable. The
	// generous 32MiB headroom covers ordinary decoder/Go test allocations.
	if p.maxLive > start.HeapAlloc+32*1024*1024 {
		t.Fatalf("full historical blocks retained: baseline%d max%d", start.HeapAlloc, p.maxLive)
	}
	t.Logf("prefix512 payload256KiB calls%d baseline_heap%d sampled_peak_live%d", p.calls, start.HeapAlloc, p.maxLive)
}

func TestManagedFactoryPinnedGoldens(t *testing.T) {
	raw, e := os.ReadFile("../testdata/runtime/managed-factory-17c6d5ba.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []struct {
		Name  string
		Input map[string]any
		Value any
		Error *struct{ Name, Message string }
	}
	if e = json.Unmarshal(raw, &cases); e != nil {
		t.Fatal(e)
	}
	for _, tc := range cases {
		if !strings.HasPrefix(tc.Name, "extract_") && !strings.HasPrefix(tc.Name, "factory_birth_bounds_") && !strings.HasPrefix(tc.Name, "child_membership_") && tc.Name != "effective_filter_bounds" {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			switch {
			case strings.HasPrefix(tc.Name, "extract_"):
				location, _ := tc.Input["location"].(string)
				log, _ := tc.Input["log"].(map[string]any)
				if location == "" {
					switch tc.Name {
					case "extract_data_parameter":
						location = "offset32"
					case "extract_short_data", "extract_missing_data":
						location = "offset0"
					default:
						location = "topic1"
					}
				}
				if tc.Name == "extract_topic_case_preserved" {
					log = map[string]any{"topics": []any{"0x", tc.Input["topic"]}}
				}
				got, err := filter.GetSourceChildAddress(log, filter.Object{"childAddressLocation": location})
				if tc.Error != nil {
					if err == nil || err.Error() != tc.Error.Message {
						t.Fatalf("actual pinned error got=%v want=%+v", err, tc.Error)
					}
					return
				}
				if err != nil || got != tc.Value {
					t.Fatalf("actual pinned extraction got=%v err=%v want=%v", got, err, tc.Value)
				}
			case strings.HasPrefix(tc.Name, "factory_birth_bounds_"):
				f := managedFactoryFilter()
				f["fromBlock"] = tc.Input["from"]
				f["toBlock"] = tc.Input["to"]
				log := filter.Object{"address": f["address"], "topics": []any{f["eventSelector"]}, "blockNumber": Hex(uint64(tc.Input["number"].(float64)))}
				if got := filter.IsLogFactoryMatched(f, log); got != tc.Value {
					t.Fatalf("actual pinned factory bounds got%v want%v", got, tc.Value)
				}
			case strings.HasPrefix(tc.Name, "child_membership_"):
				addr := tc.Input["address"].(string)
				got := filter.IsAddressMatched(addr, tc.Input["eventBlock"].(float64), []filter.ChildAddress{{Address: addr, Block: uint64(tc.Input["birthBlock"].(float64))}})
				if got != tc.Value {
					t.Fatalf("actual pinned child birth got%v want%v", got, tc.Value)
				}
			default:
				f := filter.Object{"type": "log", "fromBlock": tc.Input["childFrom"], "toBlock": tc.Input["childTo"], "address": filter.Object{"type": "log", "fromBlock": tc.Input["factoryFrom"], "toBlock": tc.Input["factoryTo"]}}
				want := tc.Value.(map[string]any)
				if filter.FilterFromBlock(f) != want["from"] || filter.FilterToBlock(f) != want["to"] {
					t.Fatalf("actual pinned effective bounds differ %v", f)
				}
			}
		})
	}
}

func TestManagedFactoryCachedBirths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first []store.SourceInterval
		end   uint64
		last  uint64
	}{
		{"missing height on one parent", []store.SourceInterval{{2, 3}, {5, 7}}, 7, 3},
		{"discovery end", []store.SourceInterval{{2, 7}}, 3, 3},
		{"missing first height", []store.SourceInterval{{3, 7}}, 7, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			syncer := &SourceHistoricalSync{
				finalizedFactoryPrefixes: make(map[string]store.SourceInterval),
				finalizedFactoryBirths:   make(map[uint64][]managedFactoryBirth),
			}
			factory := managedFactoryFilter()
			factory["fromBlock"], factory["toBlock"] = uint64(2), tc.end
			id := factory["id"].(string)
			reader := &sourceCountingCacheReader{children: []*store.SourceAddressMap{{Entries: []store.SourceChildAddress{
				{Address: "before", BlockNumber: 1}, {Address: "first", BlockNumber: 2},
				{Address: "last", BlockNumber: 3}, {Address: "gap", BlockNumber: 4}, {Address: "island", BlockNumber: 5},
			}}}}
			entry := store.SourceIntervalEntry{Key: factory, Values: []store.SourceFragmentIntervals{
				{Intervals: []store.SourceInterval{{2, 7}}}, {Intervals: tc.first},
			}}
			for range 2 {
				if err := syncer.loadFinalizedFactory(t.Context(), entry, reader); err != nil {
					t.Fatal(err)
				}
			}
			if tc.last == 0 {
				if reader.reads != 0 || len(syncer.finalizedFactoryPrefixes) != 0 || len(syncer.finalizedFactoryBirths) != 0 {
					t.Fatalf("accepted incomplete start: %v, %v, %d reads", syncer.finalizedFactoryPrefixes, syncer.finalizedFactoryBirths, reader.reads)
				}
				return
			}
			if reader.reads != 1 || syncer.finalizedFactoryPrefixes[id] != (store.SourceInterval{2, float64(tc.last)}) {
				t.Fatalf("factory prefixes %v, address reads %d", syncer.finalizedFactoryPrefixes, reader.reads)
			}
			want := map[uint64][]managedFactoryBirth{2: {{id, "first"}}, 3: {{id, "last"}}}
			if !reflect.DeepEqual(syncer.finalizedFactoryBirths, want) {
				t.Fatalf("cached births %v, want %v", syncer.finalizedFactoryBirths, want)
			}
		})
	}
}

func TestManagedFactoryHistoricalLogIdentity(t *testing.T) {
	block := realtimeControlBlock(2)
	factory := managedFactoryFilter()
	id := factory["id"].(string)
	for _, tc := range []struct {
		name, field string
		value       any
	}{
		{"other block", "blockHash", realtimeControlBlock(3)["hash"]},
		{"other height", "blockNumber", "0x3"},
		{"removed", "removed", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logAt := func(n, index string) filter.Object {
				return filter.Object{"logIndex": index, "blockNumber": block["number"], "blockHash": block["hash"], "address": factory["address"], "topics": []any{factory["eventSelector"], "0x" + strings.Repeat("0", 24) + strings.Repeat(n, 40)}, "data": "0x", "removed": false}
			}
			bad := logAt("b", "0x1")
			bad[tc.field] = tc.value
			requester := sourceHistoricalTestRequester(func(_ context.Context, method string, params, out any) error {
				if method != "eth_getLogs" {
					return fmt.Errorf("unexpected method %s", method)
				}
				return sourceHistoricalTestResult([]filter.Object{logAt("a", "0x0"), bad}, out)
			})
			children := NewSourceHistoricalChildren([]SourceFactoryChildren{{ID: id}})
			s, err := NewSourceHistoricalSync(1, requester, nil, children, SourceHistoricalOptions{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.syncAddressFactory(t.Context(), factory, store.SourceInterval{2, 2}, block)
			if err == nil || !strings.Contains(err.Error(), "factory discovery log differs") {
				t.Fatalf("unexpected error %v", err)
			}
			if got, _ := children.Entries(id); len(got) != 0 {
				t.Fatalf("registrations after rejected response: %v", got)
			}
		})
	}
}

type factoryBranchTestCache struct {
	rows map[string]store.SourceRPCRawResult
}

func (c *factoryBranchTestCache) GetRPCRawRequestResults(_ context.Context, chain uint64, requests []any) ([]*string, error) {
	key, err := store.SourceRPCRequestHash(requests[0])
	if err != nil {
		return nil, err
	}
	row, ok := c.rows[fmt.Sprintf("%d/%s", chain, key)]
	if !ok {
		return []*string{nil}, nil
	}
	return []*string{&row.Result}, nil
}

func (c *factoryBranchTestCache) InsertRPCRawRequestResults(_ context.Context, chain uint64, rows []store.SourceRPCRawResult) error {
	for _, row := range rows {
		key, err := store.SourceRPCRequestHash(row.Request)
		if err != nil {
			return err
		}
		c.rows[fmt.Sprintf("%d/%s", chain, key)] = row
	}
	return nil
}

func TestManagedFactoryRecoveryLogCache(t *testing.T) {
	factory := managedFactoryFilter()
	filters := []filter.Object{{"type": "log", "address": factory, "fromBlock": uint64(1), "toBlock": uint64(5)}}
	cache := &factoryBranchTestCache{rows: map[string]store.SourceRPCRawResult{}}
	original := realtimeControlBlock(3)
	replacement := realtimeControlBlock(3)
	replacement["hash"] = "0x" + strings.Repeat("b", 64)
	base := &managedFactoryProvider{}
	logReads, headerReads := 0, 0
	badReply := ""
	requester := sourceHistoricalTestRequester(func(ctx context.Context, m string, p, out any) error {
		params := p.([]any)
		if m == "eth_getBlockByHash" {
			headerReads++
			if params[0] == replacement["hash"] {
				return sourceHistoricalTestResult(replacement, out)
			}
		}
		if m == "eth_getLogs" {
			logReads++
			query := params[0].(filter.Object)
			if query["blockHash"] == replacement["hash"] {
				var logs []filter.Object
				if err := base.Call(ctx, m, []any{filter.Object{"blockHash": original["hash"]}}, &logs); err != nil {
					return err
				}
				logs[0]["blockHash"] = replacement["hash"]
				logs[0]["removed"] = badReply == "removed"
				logs[0]["topics"] = []any{factory["eventSelector"], "0x" + strings.Repeat("0", 24) + strings.Repeat("4", 40)}
				if badReply == "missing child" {
					logs[0]["topics"] = []any{factory["eventSelector"]}
				}
				return sourceHistoricalTestResult(logs, out)
			}
		}
		return base.Call(ctx, m, p, out)
	})
	restore := func(tip filter.Object) ([]filter.ChildAddress, error) {
		child := NewSourceHistoricalChildren([]SourceFactoryChildren{{ID: "factory-a"}})
		_, err := RestoreManagedFactoryBranchWithCache(t.Context(), requester, child, realtimeControlBlock(2), []filter.Object{tip}, filters, SourceRealtimeChain{ID: 1}, cache)
		rows, _ := child.Entries("factory-a")
		return rows, err
	}
	initial, err := restore(original)
	if err != nil || len(initial) != 2 || logReads != 3 || len(cache.rows) != 3 {
		t.Fatalf("cold reads %d, cache %d, births %v: %v", logReads, len(cache.rows), initial, err)
	}
	for _, row := range cache.rows {
		if row.BlockNumber == nil || *row.BlockNumber < 1 || *row.BlockNumber > 3 {
			t.Fatalf("missing import height: %+v", row)
		}
	}
	headers := headerReads
	warm, err := restore(original)
	if err != nil || !reflect.DeepEqual(warm, initial) || logReads != 3 || headerReads <= headers {
		t.Fatalf("warm reads %d, headers %d, births %v: %v", logReads, headerReads, warm, err)
	}
	for _, failure := range []string{"removed", "missing child"} {
		badReply = failure
		if _, err := restore(replacement); err == nil || len(cache.rows) != 3 {
			t.Fatalf("cached invalid replacement log (%s): %v", failure, err)
		}
	}
	badReply = ""
	fork, err := restore(replacement)
	if err != nil || len(fork) != 2 || fork[0] != initial[0] || fork[1].Address != "0x"+strings.Repeat("4", 40) || logReads != 6 || len(cache.rows) != 4 {
		t.Fatalf("replacement reads %d, births %v: %v", logReads, fork, err)
	}
	for key, row := range cache.rows {
		if *row.BlockNumber == 2 {
			row.Result = "null"
			cache.rows[key] = row
		}
		if *row.BlockNumber == 3 {
			var logs []filter.Object
			if err := json.Unmarshal([]byte(row.Result), &logs); err != nil {
				t.Fatal(err)
			}
			logs[0]["topics"] = []any{factory["eventSelector"]}
			broken, err := json.Marshal(logs)
			if err != nil {
				t.Fatal(err)
			}
			row.Result = string(broken)
			cache.rows[key] = row
		}
	}
	again, err := restore(original)
	if err != nil || !reflect.DeepEqual(again, initial) || logReads != 8 {
		t.Fatalf("unusable entry: reads %d, births %v: %v", logReads, again, err)
	}
}
