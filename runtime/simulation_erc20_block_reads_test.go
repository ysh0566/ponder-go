//go:build simulation && erc20blockarchive

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"sync"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
)

func erc20BlockWindowRPC(t *testing.T, f simulationERC20Fixture, start, end uint64) rpc.TransportFunc {
	t.Helper()
	directory := os.Getenv("PONDER_ERC20_BLOCK_READ_ARCHIVE")
	if directory == "" {
		t.Fatal("set PONDER_ERC20_BLOCK_READ_ARCHIVE to the captured full-block directory")
	}
	fullBlock := erc20FullBlocks(directory)
	headers := make(map[string]Block)
	for _, b := range f.archive.Blocks {
		n, err := Number(b.Number)
		if err != nil {
			t.Fatal(err)
		}
		if n >= start-1 && n <= end {
			headers[b.Number] = b
		}
	}
	if uint64(len(headers)) != end-start+2 {
		t.Fatal("incomplete ERC-20 block range or predecessor")
	}
	headers["latest"] = headers[Hex(end)]
	return func(ctx context.Context, method string, params any) (json.RawMessage, error) {
		if method != "eth_getBlockByNumber" {
			return f.transport(ctx, method, params)
		}
		args, ok := params.([]any)
		if ok && len(args) == 2 {
			height, _ := args[0].(string)
			full, valid := args[1].(bool)
			if header, found := headers[height]; found && valid {
				return fullBlock(header, "", full)
			}
		}
		return nil, fmt.Errorf("unexpected ERC-20 window block request %v", params)
	}
}

func TestSimulationERC20SeededBlockRereads(t *testing.T) {
	var reference struct {
		Start, End uint64
		Seeds      []struct {
			Seed             string
			Ordering         schema.Ordering
			CacheRPCRequests bool
			Failures         []map[string]int
		}
	}
	readERC20ForkData(t, "block-reads.json", &reference)
	var expected struct {
		Start, End uint64
		Finished   erc20Snapshot
	}
	readERC20ForkData(t, "repeated-rpc.json", &expected)
	if len(reference.Seeds) != 8 || reference.Start != 13_145_877 || reference.End != 13_145_975 ||
		reference.Start != expected.Start || reference.End != expected.End {
		t.Fatal("incomplete seed list or differing ERC-20 reference windows")
	}
	fixture := readSimulationERC20(t)
	archiveRPC := erc20BlockWindowRPC(t, fixture, reference.Start, reference.End)
	seen := make(map[string]bool)
	for _, seed := range reference.Seeds {
		if seen[seed.Seed] || len(seed.Failures) != 2 {
			t.Fatalf("duplicate seed or missing read pass for %s", seed.Seed)
		}
		seen[seed.Seed] = true
		t.Run(seed.Seed, func(t *testing.T) {
			f := fixture
			settings := f.input.Value()
			settings["ordering"] = string(seed.Ordering)
			settings["chains"].(map[string]any)["mainnet"].(map[string]any)["cacheRpcRequests"] = seed.CacheRPCRequests
			contract := settings["contracts"].(map[string]any)["ERC20"].(map[string]any)
			contract["startBlock"], contract["endBlock"] = reference.Start, reference.End
			raw, err := json.Marshal(settings)
			if err != nil {
				t.Fatal(err)
			}
			f.input, err = config.ParseSourceConfiguration(raw)
			if err != nil {
				t.Fatal(err)
			}

			for _, backend := range []string{"postgres", "pglite"} {
				t.Run(backend, func(t *testing.T) {
					// Keep the simulator's per-request nonce across independent writers.
					// Other RPC requests continue to use the same canonical archive.
					pending := []map[string]int{maps.Clone(seed.Failures[0]), maps.Clone(seed.Failures[1])}
					reads := make(map[string]int)
					for n := reference.Start; n <= reference.End; n++ {
						reads[Hex(n)] = 0
					}
					var mu sync.Mutex
					node := rpc.TransportFunc(func(ctx context.Context, method string, params any) (json.RawMessage, error) {
						args, ok := params.([]any)
						if method == "eth_getBlockByNumber" && ok && len(args) == 2 && args[1] == true {
							height, _ := args[0].(string)
							mu.Lock()
							defer mu.Unlock()
							pass, tracked := reads[height]
							if tracked && pass < len(pending) {
								if pending[pass][height] > 0 {
									pending[pass][height]--
									if pending[pass][height] == 0 {
										delete(pending[pass], height)
									}
									return nil, fmt.Errorf("simulated block read failure at %s", height)
								}
								result, err := archiveRPC(ctx, method, params)
								if err == nil {
									reads[height]++
								}
								return result, err
							}
						}
						return archiveRPC(ctx, method, params)
					})
					for deployment := 1; deployment <= 2; deployment++ {
						ok := t.Run(fmt.Sprintf("deployment-%d", deployment), func(t *testing.T) {
							db := simulationStore(t, backend, f.model, seed.Ordering)
							writer := f.indexer(t, db, node, simulationERC20Event)
							ready := false
							if err := writer.RunIndexing(t.Context(), func(v bool) { ready = v }); err != nil || !ready {
								t.Fatalf("ready %v: %v", ready, err)
							}
							at, err := db.ChainProgress(t.Context(), 1)
							cp, decodeErr := checkpoint.Decode(at)
							if err != nil || decodeErr != nil || cp.ChainID != 1 || cp.BlockNumber != reference.End {
								t.Fatalf("end checkpoint %q: %v, %v", at, err, decodeErr)
							}
							checkERC20Snapshot(t, db, expected.Finished)
						})
						if !ok {
							return
						}
					}
					mu.Lock()
					defer mu.Unlock()
					for height, successes := range reads {
						if successes != 2 {
							t.Fatalf("did not observe both successful full-block reads at %s", height)
						}
					}
					if len(pending[0])+len(pending[1]) != 0 {
						t.Fatalf("missing simulator failures on the two reads: %v", pending)
					}
				})
			}
		})
	}
}
