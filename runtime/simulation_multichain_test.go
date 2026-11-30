//go:build simulation

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

const depositTopic = "0xe1fffcc4923d04b559f4d29a8bfc6cda04eb5b0d3c460751c2402c5c5cc9109c"

var wethNetworks = []struct {
	name    string
	id      uint64
	address string
	count   int
}{
	{"mainnet", 1, "0xC02aaA39b223FE8D0A0e5C4F27eAD9083C756Cc2", 3582},
	{"optimism", 10, "0x4200000000000000000000000000000000000006", 234},
	{"base", 8453, "0x4200000000000000000000000000000000000006", 7940},
}

type wethSimulation struct {
	archives   map[string]simulationArchive
	input      *config.SourceConfiguration
	transports map[string]rpc.TransportFunc
	balances   map[string]string
	model      schema.Schema
}

func readWETHSimulation(t *testing.T) wethSimulation {
	t.Helper()
	root := filepath.Join("..", "parity", "simulation", "feature-multichain")
	configData, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	input, err := config.ParseSourceConfiguration(configData)
	if err != nil {
		t.Fatal(err)
	}
	var archives map[string]simulationArchive
	readSimulationGzip(t, filepath.Join(root, "archive.json.gz"), &archives)
	transports := map[string]rpc.TransportFunc{}
	for _, network := range wethNetworks {
		archive := archives[network.name]
		if len(archive.Blocks) != 251 || len(archive.Logs) != network.count {
			t.Fatalf("%s: got %d blocks and %d deposits", network.name, len(archive.Blocks), len(archive.Logs))
		}
		transports[network.name] = archive.transport(network.id, network.address, depositTopic)
	}
	raw, err := os.ReadFile(filepath.Join(root, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	var accounts []struct{ Address, Balance string }
	if err := json.Unmarshal(raw, &accounts); err != nil {
		t.Fatal(err)
	}
	want := make(map[string]string, len(accounts))
	for _, account := range accounts {
		want[account.Address] = account.Balance
	}
	if len(want) != 332 || len(accounts) != len(want) {
		t.Fatalf("reference accounts: %d distinct/%d rows", len(want), len(accounts))
	}
	account := schema.Table{Name: "account", Columns: []schema.Column{
		{Name: "address", Type: "hex", Primary: true},
		{Name: "balance", Type: "bigint", NotNull: true},
	}}
	return wethSimulation{archives: archives, input: input, transports: transports, balances: want, model: schema.Schema{Tables: []schema.Table{account}}}
}

func (f wethSimulation) indexer(t *testing.T, db *store.Store, transports map[string]rpc.TransportFunc, handler Handler) ApplicationIndexer {
	t.Helper()
	base, err := config.BuildSourceConfig(f.input, config.SourceBuildOptions{RPCTransports: transports})
	if err != nil {
		t.Fatal(err)
	}
	build, err := config.BuildSourceIndexing(t.Context(), f.input, base, []config.SourceIndexingFunction{{Name: "weth9:Deposit", Fn: handler}})
	if err != nil {
		t.Fatal(err)
	}
	indexer, err := NewIndexerFromSource(build, db, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return indexer
}

func simulationWETHDeposit(ctx context.Context, c *Context) error {
	args := c.Event.Args.(map[string]any)
	wad := args["wad"].(*big.Int)
	account := store.Row{"address": args["dst"], "balance": wad}
	_, err := c.DB.Indexing().InsertOne(ctx, "account", account, store.Conflict{
		Action: store.ConflictUpdate,
		Update: func(row store.Row) (store.Row, error) {
			return store.Row{"balance": new(big.Int).Add(row["balance"].(*big.Int), wad)}, nil
		},
	})
	return err
}

func readWETHBalances(t *testing.T, db *store.Store) map[string]string {
	t.Helper()
	rows, err := db.Read(t.Context(), "account")
	if err != nil {
		t.Fatal(err)
	}
	balances := make(map[string]string, len(rows.Rows))
	for _, row := range rows.Rows {
		balances[fmt.Sprint(row["address"])] = fmt.Sprint(row["balance"])
	}
	if len(balances) != len(rows.Rows) {
		t.Fatal("duplicate account in result")
	}
	return balances
}

func (f wethSimulation) compare(t *testing.T, db *store.Store, counts map[string]int) {
	t.Helper()
	for _, net := range wethNetworks {
		if counts[net.name] != net.count {
			t.Errorf("%s processed %d deposits, want %d", net.name, counts[net.name], net.count)
		}
	}
	got := readWETHBalances(t, db)
	if !maps.Equal(got, f.balances) {
		for address, want := range f.balances {
			if got[address] != want {
				t.Fatalf("account %s: got %q, want %s", address, got[address], want)
			}
		}
		t.Fatalf("got %d account rows, want %d", len(got), len(f.balances))
	}
}

func TestSimulationFeatureMultichain(t *testing.T) {
	f := readWETHSimulation(t)
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, f.model, schema.Omnichain)
			last := ""
			counts := map[string]int{}
			indexer := f.indexer(t, db, f.transports, func(ctx context.Context, c *Context) error {
				if c.Event.ID <= last {
					return fmt.Errorf("deposit checkpoint %q did not advance past %q", c.Event.ID, last)
				}
				if err := simulationWETHDeposit(ctx, c); err != nil {
					return err
				}
				last = c.Event.ID
				counts[c.Chain.Name]++
				return nil
			})
			var ready bool
			if err := indexer.RunIndexing(t.Context(), func(value bool) { ready = value }); err != nil || !ready {
				t.Fatal("completion", ready, err)
			}
			f.compare(t, db, counts)
		})
	}
}
