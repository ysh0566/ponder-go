//go:build simulation

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/internal/testanvil"
	"github.com/ysh0566/ponder-go/query"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type flashForkTotal struct{ Address, Amount string }

type flashForkTables map[string][]flashForkTotal

type flashForkPlan struct {
	Seed                                           string
	FaultHeight                                    uint64
	First, Orphan, Replacement, BeforeBirth, Final int
	Snapshots                                      map[string]flashForkTables
}

type flashForkArchive struct {
	Candidates []runtime.Log
	Pools      map[string]runtime.Log
	Tokens     map[string][]string
}

// Control traffic goes directly to Anvil. Pause the indexer's RPC while
// installing the replacement branch, then fail one seeded header read.
type flashForkRPC struct {
	view     sync.RWMutex
	armed    atomic.Bool
	attempts atomic.Int32
}

func (f *flashForkRPC) serve(t *testing.T, node string, height uint64) string {
	t.Helper()
	target, err := url.Parse(node)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	block := fmt.Sprintf(`"0x%x"`, height)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.view.RLock()
		defer f.view.RUnlock()
		if f.armed.Load() {
			body, err := io.ReadAll(r.Body)
			r.Body.Close()
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			var call struct {
				Method string
				Params []json.RawMessage
			}
			if json.Unmarshal(body, &call) == nil && call.Method == "eth_getBlockByNumber" && len(call.Params) > 0 && string(call.Params[0]) == block && f.attempts.Add(1) == 1 {
				http.Error(w, "temporary header outage", http.StatusServiceUnavailable)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// These two events use only static ABI words. Their indexed arguments precede
// their data arguments in the emitter's input. Verify the resulting receipt.
func emitArchivedFlashLog(t *testing.T, c *contractTemplateChain, signature string, log runtime.Log) string {
	t.Helper()
	input := crypto.Keccak256([]byte(signature))[:4]
	for _, word := range append(slices.Clone(log.Topics[1:]), log.Data) {
		raw, err := hexutil.Decode(word)
		if err != nil {
			t.Fatal(err)
		}
		input = append(input, raw...)
	}
	tx := c.send(log.Address, input, true)
	var receipt struct {
		BlockHash string
		Logs      []runtime.Log
	}
	c.call("eth_getTransactionReceipt", []any{tx}, &receipt)
	if len(receipt.Logs) != 1 || !strings.EqualFold(receipt.Logs[0].Address, log.Address) || !slices.Equal(receipt.Logs[0].Topics, log.Topics) || receipt.Logs[0].Data != log.Data || receipt.BlockHash == "" {
		t.Fatalf("receipt for %s differs from captured event %s/%s", tx, log.TransactionHash, log.LogIndex)
	}
	return receipt.BlockHash
}

const flashTableSQL = `SELECT kind,address,amount FROM (
		SELECT 'token_borrowed' AS kind,address,amount::text AS amount FROM token_borrowed
		UNION ALL SELECT 'token_paid',address,amount::text FROM token_paid
	) totals ORDER BY kind,address COLLATE "C"`

func flashTableRows(result store.Result) flashForkTables {
	got := flashForkTables{}
	for _, row := range result.Rows {
		name := fmt.Sprint(row["kind"])
		got[name] = append(got[name], flashForkTotal{fmt.Sprint(row["address"]), fmt.Sprint(row["amount"])})
	}
	return got
}

func waitFlashForkState(t *testing.T, ctx context.Context, q query.Client, height uint64, want flashForkTables) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	statusURL := strings.TrimSuffix(q.BaseURL, "/sql") + "/status"
	var observed flashForkTables
	var observedHeight uint64
	for {
		result, err := q.Query(ctx, flashTableSQL)
		got := flashTableRows(result)
		if err == nil {
			observed = got
			var status map[string]query.ChainStatus
			req, e := http.NewRequestWithContext(ctx, http.MethodGet, statusURL, nil)
			if e != nil {
				t.Fatal(e)
			}
			res, e := http.DefaultClient.Do(req)
			if e == nil {
				e = json.NewDecoder(res.Body).Decode(&status)
				res.Body.Close()
				if e == nil && res.StatusCode == http.StatusOK && status["mainnet"].ID == 1 {
					observedHeight = status["mainnet"].Block.Number
					if observedHeight == height && reflect.DeepEqual(got, want) {
						return
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("waiting for height %d: last indexed height %d, tables %+v, want %+v, query error %v", height, observedHeight, observed, want, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestSimulationUniswapV3FlashLiveFork(t *testing.T) {
	runFlashFork(t, false)
}

func TestSimulationUniswapV3FlashReplayWriteFailure(t *testing.T) {
	runFlashFork(t, true)
}

func runFlashFork(t *testing.T, interruptPayment bool) {
	t.Helper()
	if os.Getenv("PONDER_TEST_POSTGRES") == "" {
		t.Fatal("set PONDER_TEST_POSTGRES to a disposable database")
	}
	setProjectBuildFlags(t)
	for _, k := range []string{"PONDER_LOCAL_RPC_URL", "PONDER_LOCAL_CONTRACT", "PONDER_WS_URL_1", "DATABASE_URL", "DATABASE_PRIVATE_URL", "DATABASE_VIEWS_SCHEMA", "PONDER_DATABASE_MODE"} {
		t.Setenv(k, "")
	}
	dir := filepath.Join("..", "..", "parity", "simulation", "project-uniswap-v3-flash")
	var plan flashForkPlan
	data, err := os.ReadFile(filepath.Join(dir, "live-fork.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &plan); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(filepath.Join(dir, "archive.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	var archive flashForkArchive
	if err := json.NewDecoder(gz).Decode(&archive); err != nil {
		t.Fatal(err)
	}
	if len(archive.Candidates) != 322 || plan.Seed == "" || (plan.FaultHeight != 3 && plan.FaultHeight != 4) {
		t.Fatal("invalid live fork archive or schedule")
	}
	t.Logf("seed %s: inject one failed header read at replacement height %d", plan.Seed, plan.FaultHeight)
	first, orphan := archive.Candidates[plan.First], archive.Candidates[plan.Orphan]
	replacement, beforeBirth, final := archive.Candidates[plan.Replacement], archive.Candidates[plan.BeforeBirth], archive.Candidates[plan.Final]
	if len(archive.Tokens[first.Address]) != 2 || len(archive.Tokens[orphan.Address]) != 2 || first.Address == orphan.Address || first.Address != replacement.Address || orphan.Address != beforeBirth.Address || orphan.Address != final.Address || len(plan.Snapshots) != 4 {
		t.Fatal("invalid Flash branch fixture")
	}
	const discover = "discover(address,address,uint24,int24,address)"
	const record = "record(address,address,uint256,uint256,uint256,uint256)"
	root := generatedGoTemplate(t, t.Context(), "uniswap-v3-flash")
	networkFile := filepath.Join(root, "network.json")
	body, err := os.ReadFile(networkFile)
	if err != nil {
		t.Fatal(err)
	}
	var network map[string]any
	if err := json.Unmarshal(body, &network); err != nil {
		t.Fatal(err)
	}
	factory := archive.Pools[first.Address].Address
	if !strings.EqualFold(fmt.Sprint(network["address"]), factory) || network["id"] != float64(1) {
		t.Fatal(network)
	}
	network["startBlock"] = 1
	body, err = json.Marshal(network)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(networkFile, body, 0600); err != nil {
		t.Fatal(err)
	}
	code, err := os.ReadFile(filepath.Join(dir, "testdata", "flash-replay.hex"))
	if err != nil {
		t.Fatal(err)
	}
	for _, backend := range []string{"postgres", "pglite"} {
		t.Run(backend, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			t.Cleanup(cancel)
			ns := templateDatabase(t, ctx, backend)
			node := testanvil.StartChain(t, 1, "--no-mining", "--timestamp", "1700000000")
			var gateway flashForkRPC
			t.Setenv("PONDER_RPC_URL_1", gateway.serve(t, node, plan.FaultHeight))
			c := &contractTemplateChain{t: t, rpc: rpc.New(node)}
			c.call("eth_accounts", []any{}, &c.accounts)
			var unused any
			for _, addr := range []string{factory, first.Address, orphan.Address} {
				c.call("anvil_setCode", []any{addr, "0x" + strings.TrimSpace(string(code))}, &unused)
				for i, token := range archive.Tokens[addr] {
					c.call("anvil_setStorageAt", []any{addr, fmt.Sprintf("0x%064x", i), token}, &unused)
				}
			}
			emitArchivedFlashLog(t, c, discover, archive.Pools[first.Address])
			prefixHash := emitArchivedFlashLog(t, c, record, first)
			var snapshot string
			c.call("evm_snapshot", []any{}, &snapshot)
			var displaced string
			publishReplacement := func(t *testing.T) {
				t.Helper()
				c.t = t
				gateway.view.Lock()
				defer gateway.view.Unlock()
				var ok bool
				c.call("evm_revert", []any{snapshot}, &ok)
				if !ok {
					t.Fatal("failed to restore Anvil snapshot")
				}
				c.height = 2
				emitArchivedFlashLog(t, c, record, replacement)
				if emitArchivedFlashLog(t, c, record, beforeBirth) == displaced {
					t.Fatal("same hash for competing tips")
				}
				gateway.armed.Store(true)
			}
			if !t.Run("live_fork", func(t *testing.T) {
				c.t = t
				q, _ := startTemplate(t, ctx, root, ns)
				waitFlashForkState(t, ctx, q, 2, plan.Snapshots["prefix"])
				emitArchivedFlashLog(t, c, discover, archive.Pools[orphan.Address])
				displaced = emitArchivedFlashLog(t, c, record, orphan)
				waitFlashForkState(t, ctx, q, 4, plan.Snapshots["displaced"])
				if interruptPayment {
					return
				}
				publishReplacement(t)
				waitFlashForkState(t, ctx, q, 4, plan.Snapshots["replacement"])
				if gateway.attempts.Load() < 2 {
					t.Fatalf("expected failed and retried header at %d, got %d attempts", plan.FaultHeight, gateway.attempts.Load())
				}
			}) {
				return
			}
			if interruptPayment {
				// A disk PGlite deployment must be closed before an independent process opens it.
				if !t.Run("payment_failure", func(t *testing.T) {
					rejectFlashPayment(t, ctx, root, backend, ns, plan.Snapshots["replacement"])
					publishReplacement(t)
					var log bytes.Buffer
					err := runCLI(ctx, []string{"start", "--root", root, "--schema", ns, "--hostname", "127.0.0.1", "--port", "0"}, &log, &log)
					if ctx.Err() != nil || err == nil || !strings.Contains(log.String(), "reject_flash_payment") {
						t.Fatalf("expected replacement payment constraint: %v\n%s", err, &log)
					}
					if gateway.attempts.Load() < 2 {
						t.Fatalf("replacement header %d read %d times", plan.FaultHeight, gateway.attempts.Load())
					}
					verifyFlashRollback(t, ctx, root, backend, ns, prefixHash, plan.Snapshots["prefix"])
				}) {
					return
				}
			}
			t.Run("reopen", func(t *testing.T) {
				c.t = t
				q, _ := startTemplate(t, ctx, root, ns)
				waitFlashForkState(t, ctx, q, 4, plan.Snapshots["replacement"])
				emitArchivedFlashLog(t, c, discover, archive.Pools[orphan.Address])
				emitArchivedFlashLog(t, c, record, final)
				waitFlashForkState(t, ctx, q, 6, plan.Snapshots["final"])
			})
		})
	}
}

func openFlashStore(t *testing.T, ctx context.Context, root, backend, ns string) (*store.Store, func()) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var model schema.Schema
	if err := json.Unmarshal(data, &model); err != nil {
		t.Fatal(err)
	}
	var db store.Backend
	if backend == "postgres" {
		db, err = store.OpenPostgres(ctx, os.Getenv("PONDER_TEST_POSTGRES"))
	} else {
		db, err = store.OpenExistingPGliteDirectory(ctx, os.Getenv("PONDER_PGLITE_DIR"))
	}
	if err != nil {
		t.Fatal(err)
	}
	closeDB := func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}
	st, err := store.OpenExisting(ctx, db, model, ns, schema.Multichain)
	if err != nil {
		closeDB()
		t.Fatal(err)
	}
	return st, closeDB
}

func rejectFlashPayment(t *testing.T, ctx context.Context, root, backend, ns string, want flashForkTables) {
	t.Helper()
	// Only the replacement branch visits this nonzero cumulative payment.
	var amount *big.Int
	for _, row := range want["token_paid"] {
		n, ok := new(big.Int).SetString(row.Amount, 10)
		if !ok {
			t.Fatal(row)
		}
		if n.Sign() != 0 {
			if amount != nil {
				t.Fatal("expected one nonzero replacement payment")
			}
			amount = n
		}
	}
	if amount == nil {
		t.Fatal("missing cumulative repayment in reference table")
	}
	db, closeDB := openFlashStore(t, ctx, root, backend, ns)
	defer closeDB()
	if err := db.Backend.Exec(ctx, "ALTER TABLE "+schema.Quote(ns)+".token_paid ADD CONSTRAINT reject_flash_payment CHECK (amount <> "+amount.String()+")"); err != nil {
		t.Fatal(err)
	}
}

func verifyFlashRollback(t *testing.T, ctx context.Context, root, backend, ns, prefixHash string, want flashForkTables) {
	t.Helper()
	db, closeDB := openFlashStore(t, ctx, root, backend, ns)
	defer closeDB()
	res, err := db.QueryReadOnly(ctx, flashTableSQL)
	if err != nil {
		t.Fatal(err)
	}
	if got := flashTableRows(res); !reflect.DeepEqual(got, want) {
		t.Fatalf("cold Flash balances: got %+v, want %+v", got, want)
	}
	block, err := db.SyncedBlock(ctx, 1, 2)
	if err != nil || block == nil || block.Hash != prefixHash {
		t.Fatalf("cold prefix header: %+v, want %s: %v", block, prefixHash, err)
	}
	cursor, err := db.ChainProgress(ctx, 1)
	expected := checkpoint.MustEncode(checkpoint.Block(block.Timestamp, 1, 2, true))
	if err != nil || cursor != expected {
		t.Fatalf("cold cursor %s, want %s: %v", cursor, expected, err)
	}
	if err := db.Backend.Exec(ctx, "ALTER TABLE "+schema.Quote(ns)+".token_paid DROP CONSTRAINT reject_flash_payment"); err != nil {
		t.Fatal(err)
	}
}
