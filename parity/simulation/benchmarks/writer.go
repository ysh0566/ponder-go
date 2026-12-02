//go:build ignore

// Build this standalone benchmark writer with go build ./parity/simulation/benchmarks/writer.go.
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/historical"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func rethHandler(transfer bool) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		args := a.Event.Get("args").(map[string]any)
		block, err := a.Event.BlockFields()
		if err != nil {
			return err
		}
		timestamp, err := block.Timestamp()
		if err != nil {
			return err
		}
		value := args["value"].(*big.Int)
		db := a.Context.DB
		event := store.Row{"id": a.Event.Get("id"), "amount": value, "timestamp": timestamp.Int64()}
		table := "approval_event"
		if transfer {
			table = "transfer_event"
			for _, side := range []string{"from", "to"} {
				event[side] = args[side]
				delta := new(big.Int).Set(value)
				if side == "from" {
					delta.Neg(delta)
				}
				// The pinned handler inserts a zero balance on first sight of either address.
				account := store.Row{"address": args[side], "balance": new(big.Int), "isOwner": false}
				_, err := db.InsertOne(ctx, "account", account, store.Conflict{
					Action: store.ConflictUpdate,
					Update: func(old store.Row) (store.Row, error) {
						return store.Row{"balance": new(big.Int).Add(old["balance"].(*big.Int), delta)}, nil
					},
				})
				if err != nil {
					return err
				}
			}
		} else {
			event["owner"], event["spender"] = args["owner"], args["spender"]
			allowance := store.Row{"owner": args["owner"], "spender": args["spender"], "amount": value}
			_, err := db.InsertOne(ctx, "allowance", allowance, store.Conflict{Action: store.ConflictUpdate, Set: store.Row{"amount": value}})
			if err != nil {
				return err
			}
		}
		_, err = db.InsertOne(ctx, table, event, store.Conflict{})
		return err
	}
}

func poolManagerHandler(swap bool) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		_, id, err := a.Context.ChainIdentity()
		if err != nil {
			return err
		}
		args := a.Event.Get("args").(map[string]any)
		row := store.Row{"chainId": int64(id), "poolId": args["id"], "fee": args["fee"]}
		table := "pool"
		fields := []string{"currency0", "currency1", "tickSpacing", "hooks"}
		if swap {
			table = "swap"
			row["id"] = a.Event.Get("id")
			fields = []string{"sender", "amount0", "amount1", "sqrtPriceX96", "liquidity", "tick"}
		}
		for _, k := range fields {
			row[k] = args[k]
		}
		_, err = a.Context.DB.InsertOne(ctx, table, row, store.Conflict{})
		return err
	}
}

type workload struct {
	Source json.RawMessage
	Schema schema.Schema
}

func syncNamespace(business string) string {
	return "ponder_go_c_" + strings.TrimPrefix(business, "ponder_go_")
}

func run(ctx context.Context, args []string) (err error) {
	if len(args) != 5 {
		return fmt.Errorf("usage: writer reth|uniswap prepare|start workload.json donor_schema target_schema")
	}
	name, stage, path, donorSchema, targetSchema := args[0], args[1], args[2], args[3], args[4]
	if stage != "prepare" && stage != "start" {
		return fmt.Errorf("unknown benchmark stage %q", stage)
	}
	if os.Getenv("PGDATABASE") == "" {
		return fmt.Errorf("set PGDATABASE to the disposable benchmark database name")
	}
	var funcs []config.SourceIndexingFunction
	var chains []uint64
	switch name {
	case "reth":
		chains = []uint64{1}
		funcs = []config.SourceIndexingFunction{
			{Name: "RocketTokenRETH:Transfer", Fn: rethHandler(true)},
			{Name: "RocketTokenRETH:Approval", Fn: rethHandler(false)},
		}
	case "uniswap":
		chains = []uint64{1, 130, 10, 8453}
		funcs = []config.SourceIndexingFunction{
			{Name: "PoolManager:Initialize", Fn: poolManagerHandler(false)},
			{Name: "PoolManager:Swap", Fn: poolManagerHandler(true)},
		}
	default:
		return fmt.Errorf("unknown workload %q", name)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var spec workload
	if err := json.Unmarshal(raw, &spec); err != nil {
		return err
	}
	cfg, err := config.ParseSourceConfiguration(spec.Source)
	if err != nil {
		return err
	}
	open := func(namespace string) (*historical.RuntimeRunner, *config.SourceIndexingBuild, error) {
		// Each simultaneously open writer owns its own compiled source session.
		build, err := config.BuildRuntimeSourceIndexing(ctx, cfg, config.SourceBuildOptions{RPCMaxConcurrency: 256}, funcs)
		if err != nil {
			return nil, nil, err
		}
		storage := store.IndependentStorageOptions{
			BusinessNamespace: namespace, SyncNamespace: syncNamespace(namespace), PostgresURL: "postgresql://", Schema: spec.Schema,
		}
		runner, err := historical.OpenRuntimePostgres(ctx, historical.RuntimeOptions{
			BuildID: namespace, OpenID: rand.Text(), SourceCheckpoints: true,
			Historical: historical.Options{Build: build, Owned: indexing.OwnedOptions{
				Storage: storage, Service: indexing.Options{Errors: &indexing.ErrorState{}},
			}},
		})
		return runner, build, err
	}
	if stage == "prepare" {
		return prepare(ctx, open, chains, donorSchema, targetSchema)
	}
	port, err := strconv.Atoi(os.Getenv("PORT"))
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("set PORT to a TCP port between 1 and 65535")
	}
	target, _, err := open(targetSchema)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, target.Close(context.Background())) }()
	routes, err := target.QueryServer(ctx)
	if err != nil {
		return err
	}
	defer routes.Close()
	app, err := runtime.LaunchApplication(ctx, target, routes, "127.0.0.1", port)
	if err != nil {
		return err
	}
	return app.Wait()
}

func prepare(ctx context.Context, open func(string) (*historical.RuntimeRunner, *config.SourceIndexingBuild, error), chains []uint64, donorSchema, targetSchema string) (err error) {
	donor, _, err := open(donorSchema)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, donor.Close(context.Background())) }()
	result, err := donor.Run(ctx)
	if err != nil {
		return err
	}
	if !result.Completed || !result.Ready {
		return fmt.Errorf("donor did not complete the configured range")
	}
	target, build, err := open(targetSchema)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, target.Close(context.Background())) }()
	for _, chain := range chains {
		if err := target.SeedFinalizedLogs(ctx, donor, chain); err != nil {
			return err
		}
	}
	return verifyCoverage(ctx, targetSchema, build)
}

// A completed donor may have scanned blocks above its opening finality. Only
// publish a warm-cache trial when every callback can reuse its full interval.
func verifyCoverage(ctx context.Context, target string, build *config.SourceIndexingBuild) (err error) {
	db, err := store.OpenPostgres(ctx, "postgresql://")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	migration, err := store.NewSyncMigrator(db, syncNamespace(target))
	if err != nil {
		return err
	}
	// The protocol cache stores an inclusive end plus one in each multirange.
	query := "SELECT EXISTS (SELECT 1 FROM " + schema.Quote(migration.LatestSchema()) + ".intervals " +
		"WHERE chain_id=$1 AND fragment_id=$2 AND blocks @> numrange($3::numeric, $4::numeric + 1, '[]')) AS covered"
	for _, group := range build.EventCallbacks() {
		for _, callback := range group {
			f := callback.Filter.Value()
			fragments, err := filter.GetFragments(f)
			if err != nil {
				return err
			}
			for _, part := range fragments {
				id := filter.EncodeFragment(part["fragment"].(filter.Object))
				rows, err := db.Query(ctx, query, f["chainId"], id, f["fromBlock"], f["toBlock"])
				if err != nil {
					return err
				}
				if rows.Rows[0]["covered"] != true {
					return fmt.Errorf("cache lacks full coverage for %s on chain %v at %v..%v", callback.Name, f["chainId"], f["fromBlock"], f["toBlock"])
				}
			}
		}
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
