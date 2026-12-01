//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/ysh0566/ponder-go/rpc"
)

func TestSimulationERC20LogPages(t *testing.T) {
	type attempt struct {
		From, To uint64
		Error    string
	}
	var reference struct {
		Filters  []map[string]any
		LogCount int
		Seeds    []struct {
			Seed    string
			Queries [][]attempt
		}
	}
	readERC20ForkData(t, "log-pages.json", &reference)
	var archive struct {
		Mainnet struct{ Logs []map[string]any }
	}
	readSimulationGzip(t, filepath.Join("..", "parity", "simulation", "reference-erc20", "archive.json.gz"), &archive)
	logs := archive.Mainnet.Logs
	if len(reference.Seeds) != 8 || len(reference.Filters) != 3 || len(logs) != 4970 || len(logs) != reference.LogCount {
		t.Fatal("incomplete published seed list or ERC-20 archive")
	}

	// Keep the canonical archive independent of the recorded page responses.
	type selection struct {
		logs     []map[string]any
		byHeight map[uint64][]map[string]any
	}
	var selections []selection
	for _, query := range reference.Filters {
		which := query["topics"].([]any)[0]
		selected := selection{byHeight: make(map[uint64][]map[string]any)}
		for _, log := range logs {
			if topic, single := which.(string); single && topic != log["topics"].([]any)[0] {
				continue
			}
			height, err := Number(log["blockNumber"].(string))
			if err != nil {
				t.Fatal(err)
			}
			selected.logs = append(selected.logs, log)
			selected.byHeight[height] = append(selected.byHeight[height], log)
		}
		selections = append(selections, selected)
	}
	if len(selections[0].logs) != 4970 || len(selections[1].logs) != 1213 || len(selections[2].logs) != 3757 {
		t.Fatal("invalid combined, Approval or Transfer filter")
	}
	for _, seed := range reference.Seeds {
		t.Run(seed.Seed, func(t *testing.T) {
			// Replay the original simulator's replies. The production Go source
			// client chooses the next interval and decides which failures to retry.
			if len(seed.Queries) != len(reference.Filters) {
				t.Fatal("incomplete query sequence")
			}
			active, next := 0, 0
			client, err := rpc.NewSourceTransportClient(1, func(_ context.Context, method string, params any) (json.RawMessage, error) {
				args, ok := params.([]any)
				if method != "eth_getLogs" || !ok || len(args) != 1 || next == len(seed.Queries[active]) {
					return nil, &rpc.Error{Code: -32602, Message: "unexpected ERC-20 simulator request"}
				}
				want := seed.Queries[active][next]
				next++
				wantFilter := map[string]any{
					"address": reference.Filters[active]["address"], "topics": reference.Filters[active]["topics"],
					"fromBlock": Hex(want.From), "toBlock": Hex(want.To),
				}
				if !reflect.DeepEqual(args[0], wantFilter) {
					return nil, &rpc.Error{Code: -32602, Message: fmt.Sprintf("request %d: got %v, want %v", next, args[0], wantFilter)}
				}
				if want.Error != "" {
					return nil, &rpc.Error{Code: -32000, Message: want.Error}
				}
				page := make([]map[string]any, 0)
				for h := want.From; h <= want.To; h++ {
					page = append(page, selections[active].byHeight[h]...)
				}
				return json.Marshal(page)
			})
			if err != nil {
				t.Fatal(err)
			}

			for i, query := range reference.Filters {
				active, next = i, 0
				attempts := seed.Queries[i]
				var observed []map[string]any
				nextBlock := uint64(13_145_000)
				for page, err := range client.GetLogsWithPagination(t.Context(), query, nil) {
					if err != nil {
						t.Fatal(err)
					}
					if page.FromBlock != nextBlock || next == 0 || page.ToBlock != attempts[next-1].To || attempts[next-1].Error != "" {
						t.Fatalf("unexpected accepted page %d–%d after %d RPC requests", page.FromBlock, page.ToBlock, next)
					}
					nextBlock = page.ToBlock + 1
					observed = append(observed, page.Logs...)
				}
				if next != len(attempts) || nextBlock != 13_147_001 {
					t.Fatalf("query %d used %d of %d requests, next block %d", i, next, len(attempts), nextBlock)
				}
				if !reflect.DeepEqual(observed, selections[i].logs) {
					t.Fatalf("ordered response of %d logs differs from the %d archived records", len(observed), len(selections[i].logs))
				}
			}
		})
	}
}
