//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func simulationPoolManager(ctx context.Context, c *Context) error {
	args := c.Event.Args.(map[string]any)
	row := store.Row{"poolId": args["id"], "chainId": c.Chain.ID, "fee": args["fee"]}
	var table string
	switch c.Event.Name {
	case "PoolManager:Initialize":
		for _, field := range []string{"currency0", "currency1", "tickSpacing", "hooks"} {
			row[field] = args[field]
		}
		table = "pool"
	case "PoolManager:Swap":
		row["id"] = c.Event.ID
		for _, field := range []string{"sender", "amount0", "amount1", "sqrtPriceX96", "liquidity", "tick"} {
			row[field] = args[field]
		}
		table = "swap"
	default:
		return fmt.Errorf("unexpected PoolManager event %q", c.Event.Name)
	}
	_, err := c.DB.Indexing().InsertOne(ctx, table, row, store.Conflict{})
	return err
}

func TestSimulationUniswapV4(t *testing.T) {
	root := filepath.Join("..", "parity", "simulation", "uniswap-v4")
	source, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	input, err := config.ParseSourceConfiguration(source)
	if err != nil {
		t.Fatal(err)
	}
	var chains map[string]simulationArchive
	readSimulationGzip(t, filepath.Join(root, "archive.json.gz"), &chains)
	var tables map[string][]map[string]any
	readSimulationGzip(t, filepath.Join(root, "tables.json.gz"), &tables)
	if len(chains) != 3 || len(tables) != 2 || len(tables["pool"]) != 3 || len(tables["swap"]) != 1016 {
		t.Fatal("incomplete pool manager fixture")
	}
	modelJSON, err := os.ReadFile(filepath.Join(root, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var model schema.Schema
	if err := json.Unmarshal(modelJSON, &model); err != nil {
		t.Fatal(err)
	}
	transports := map[string]rpc.TransportFunc{}
	for _, chain := range []struct {
		name    string
		id      uint64
		address string
		events  int
	}{
		{"mainnet", 1, "0x000000000004444c5dc75cb358380d2e3de08a90", 621},
		{"optimism", 10, "0x9a13f98cb987694c9f086b1f5eb990eea8264ec3", 82},
		{"base", 8453, "0x498581ff718922c3f8e6a244956af099b2652b2b", 316},
	} {
		archive := chains[chain.name]
		if len(archive.Blocks) != 251 || len(archive.Logs) != chain.events {
			t.Fatalf("%s has %d headers and %d events", chain.name, len(archive.Blocks), len(archive.Logs))
		}
		transports[chain.name] = archive.transport(chain.id, chain.address,
			"0xdd466e674ea557f56295e2d0218a125ea4b4f0f6f3307b95f85e6110838d6438",
			"0x40e9cecb9f5f1f1c5b9c97dec2917b7ee92e57ba5563708daca94dd84ad7112f")
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, model, schema.Omnichain)
			base, err := config.BuildSourceConfig(input, config.SourceBuildOptions{RPCTransports: transports})
			if err != nil {
				t.Fatal(err)
			}
			callbacks := []config.SourceIndexingFunction{
				{Name: "PoolManager:Initialize", Fn: Handler(simulationPoolManager)},
				{Name: "PoolManager:Swap", Fn: Handler(simulationPoolManager)},
			}
			build, err := config.BuildSourceIndexing(t.Context(), input, base, callbacks)
			if err != nil {
				t.Fatal(err)
			}
			indexer, err := NewIndexerFromSource(build, db, Options{})
			if err != nil {
				t.Fatal(err)
			}
			ready := false
			if err := indexer.RunIndexing(t.Context(), func(value bool) { ready = value }); err != nil || !ready {
				t.Fatalf("completion %v: %v", ready, err)
			}
			for _, name := range []string{"pool", "swap"} {
				t.Run(name, func(t *testing.T) {
					got, err := db.Read(t.Context(), name)
					if err != nil {
						t.Fatal(err)
					}
					compareSimulationRows(t, name, got.Rows, tables[name])
				})
			}
		})
	}
}
