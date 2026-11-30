package historical

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/internal/testpglite"
	"github.com/ysh0566/ponder-go/internal/testpostgres"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type mixedEngineCall struct {
	name, checkpoint, tx string
}

func mixedEngineSource(t *testing.T, node *finiteRPC, g factoryTraceGolden, ordering schema.Ordering, accounts bool, handler func(string) indexing.Handler) *config.SourceIndexingBuild {
	t.Helper()
	const parent = "0x1111111111111111111111111111111111111111"
	const created = `{"type":"event","name":"Created","inputs":[{"name":"child","type":"address","indexed":true}]}`
	// The isolated peer has both finalized and tentative callbacks when chain 1 forks.
	peerWindow := 600
	if ordering == schema.Isolated {
		peerWindow = 1
	}
	factory := fmt.Sprintf(`{"address":%q,"event":%s,"parameter":"child","startBlock":1,"endBlock":2}`, parent, created)
	names := append(slices.Clone(g.CallbackNames), "Factory:Created")
	var accountSource string
	var walletCallbacks []string
	if accounts {
		walletCallbacks = []string{mixedAccountCallback}
	} else if len(g.ExpectedTransfers) != 0 {
		walletCallbacks = []string{mixedTransferTo, mixedTransferFrom}
	}
	if len(walletCallbacks) > 0 {
		accountSource = fmt.Sprintf(`"accounts":{"Wallet":{"chain":{"one":{},"two":{}},"startBlock":1,"endBlock":4,"includeTransactionReceipts":%t,"address":%s}},`, len(g.ExpectedTransfers) > 0, factory)
		names = append(names, walletCallbacks...)
	}
	var worker string
	if len(g.CallbackNames) != 0 {
		worker = fmt.Sprintf(`,"Worker":{"chain":{"one":{},"two":{}},"startBlock":1,"endBlock":4,"includeCallTraces":true,
			"includeTransactionReceipts":true,"abi":%s,"address":%s}`, g.ABI, factory)
	}
	raw := fmt.Sprintf(`{
        "ordering":%q,
        "chains":{"one":{"id":1,"rpc":%q,"reorgWindow":600},"two":{"id":2,"rpc":%q,"reorgWindow":%d}},
        %s"contracts":{
            "Factory":{"chain":{"one":{},"two":{}},"startBlock":1,"endBlock":4,"address":%q,"abi":[%s]}%s
        }}`, ordering, node.server.URL+"/1", node.server.URL+"/2", peerWindow, accountSource, parent, created, worker)
	var callbacks []config.SourceIndexingFunction
	for _, name := range names {
		callbacks = append(callbacks, config.SourceIndexingFunction{Name: name, Fn: handler(name)})
	}
	return runtimeSourceBuild(t, raw, callbacks...)
}

func mixedEngineExpected(t *testing.T, g factoryTraceGolden, accounts []mixedAccountEvent, branches map[uint64]string) (map[uint64][]mixedEngineCall, map[string]string) {
	t.Helper()
	calls := map[uint64][]mixedEngineCall{}
	rows := factoryTraceExpected(g, branches, 1)
	for _, a := range accounts {
		if branches[a.ChainID] == a.Branch {
			calls[a.ChainID] = append(calls[a.ChainID], mixedEngineCall{mixedAccountCallback, a.Checkpoint, a.Tx})
			rows[fmt.Sprintf("%d:%s:%s", a.ChainID, mixedAccountCallback, a.Tx)] = fmt.Sprint(a.Height)
		}
	}
	for _, b := range g.ExpectedTransfers {
		if branches[b.ChainID] != b.Branch {
			continue
		}
		for _, e := range b.Events {
			call := mixedEngineCall{"Wallet:" + e.Name, e.Checkpoint, e.TransactionHash}
			calls[b.ChainID] = append(calls[b.ChainID], call)
			rows[fmt.Sprintf("%d:%s:%s", b.ChainID, call.name, call.checkpoint)] = fmt.Sprint(b.Block)
		}
	}
	for _, b := range g.ExpectedTraces {
		if branches[b.ChainID] != b.Branch {
			continue
		}
		for _, e := range b.Events {
			calls[b.ChainID] = append(calls[b.ChainID], mixedEngineCall{e.Name, e.Checkpoint, e.TransactionHash})
		}
	}
	number := func(v any) uint64 {
		t.Helper()
		n, err := strconv.ParseUint(fmt.Sprint(v), 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for chain, branch := range branches {
		blocks, logs := g.Old, g.FactoryLogsOld
		if branch == "fresh" {
			blocks, logs = g.Fresh, g.FactoryLogsFresh
		}
		for height, entries := range logs {
			for _, l := range entries {
				cp := checkpoint.MustEncode(checkpoint.Checkpoint{BlockTimestamp: number(blocks[height]["timestamp"]), ChainID: chain,
					BlockNumber: uint64(height), TransactionIndex: number(l["transactionIndex"]), EventType: checkpoint.Logs, EventIndex: number(l["logIndex"])})
				tx := l["transactionHash"].(string)
				calls[chain] = append(calls[chain], mixedEngineCall{"Factory:Created", cp, tx})
				topic := l["topics"].([]any)[1].(string)
				rows[fmt.Sprintf("%d:Factory:Created:0x%s", chain, topic[len(topic)-40:])] = fmt.Sprint(height)
			}
		}
		slices.SortStableFunc(calls[chain], func(a, b mixedEngineCall) int { return cmp.Compare(a.checkpoint, b.checkpoint) })
	}
	return calls, rows
}

// Inspect committed rows through the business reader while the indexing owner
// is open. Both engines must expose exactly the canonical rows for this chain.
func checkMixedChainRows(ctx context.Context, reader store.QueryReader, head store.ManagedLiveHead, expected map[string]string) error {
	cp, err := checkpoint.Decode(head.Checkpoint)
	if err != nil {
		return err
	}
	prefix := fmt.Sprintf("%d:", cp.ChainID)
	want := make(map[string]string)
	for key, value := range expected {
		if strings.HasPrefix(key, prefix) {
			height, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				return err
			}
			if height <= cp.BlockNumber {
				want[key] = value
			}
		}
	}
	result, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT id, balance::text AS height FROM account WHERE chain_id = $1", cp.ChainID)
	if err != nil {
		return err
	}
	if len(result.Rows) != len(want) {
		return fmt.Errorf("chain %d at block %d has %d rows, want %d", cp.ChainID, cp.BlockNumber, len(result.Rows), len(want))
	}
	for _, row := range result.Rows {
		if want[fmt.Sprint(row["id"])] != fmt.Sprint(row["height"]) {
			return fmt.Errorf("chain %d at block %d unexpected row %v", cp.ChainID, cp.BlockNumber, row)
		}
	}
	return nil
}

func TestDualStoreMixedSourceEngineRecovery(t *testing.T) {
	runMixedEngineTargets(t, schema.Multichain, 1, "Worker.mix()")
}

func TestDualStoreIsolatedMixedSourceEngineRecovery(t *testing.T) {
	runMixedEngineTargets(t, schema.Isolated, 1, "Worker.mix()")
}

func runMixedEngineTargets(t *testing.T, ordering schema.Ordering, faultChain uint64, faultCallback string) {
	t.Helper()
	for _, engine := range []string{"pglite/business", "pglite/sync", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			testDualStoreMixedSourceEngineRecovery(t, engine, ordering, faultChain, faultCallback)
		})
	}
}

func testDualStoreMixedSourceEngineRecovery(t *testing.T, engine string, ordering schema.Ordering, faultChain uint64, faultCallback string) {
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	backend, role, _ := strings.Cut(engine, "/")
	var pg *testpostgres.Server
	if backend == "postgres" {
		pg = testpostgres.Start(t)
		t.Setenv("PONDER_TEST_POSTGRES", pg.URL())
	}
	var g factoryTraceGolden
	transfers := faultCallback == mixedTransferTo || faultCallback == mixedTransferFrom
	if transfers {
		g.factoryTransferGolden = factoryTransferGoldens(t)
	} else {
		g = factoryTraceGoldens(t)
	}
	node, fork := factoryTraceRPC(t, 3, g)
	if ordering == schema.Omnichain {
		// The time of chain 1's fourth block lets both third blocks commit.
		node.mu.Lock()
		node.latest[1] = 4
		node.mu.Unlock()
	}
	var accounts []mixedAccountEvent
	if faultCallback == mixedAccountCallback {
		accounts = readMixedAccountEvents(t)
	}
	original, _ := mixedEngineExpected(t, g, accounts, map[uint64]string{1: "old", 2: "old"})
	expected, rows := mixedEngineExpected(t, g, accounts, map[uint64]string{1: "fresh", 2: "old"})
	var kill func() error
	forked, reorgs := false, 0
	var killed bool
	var interrupted error
	var failedAt mixedEngineCall
	calls := map[uint64][]mixedEngineCall{}
	onTrace := factoryTraceHandlerForOrdering(g, true, ordering)
	onTransfer := factoryTransferOracleWithWriter(g.factoryTransferGolden, mixedTransferWriter(ordering))
	source := mixedEngineSource(t, node.p, g, ordering, len(accounts) != 0, func(name string) indexing.Handler {
		return func(ctx context.Context, a *indexing.HandlerArgs) error {
			chain := finiteChain(a)
			tx, err := factoryTransferProperty(a, "transaction", "hash")
			if err != nil {
				return err
			}
			id, err := a.Event.EventID()
			if err != nil {
				return err
			}
			call := mixedEngineCall{name, id, fmt.Sprint(tx)}
			calls[chain] = append(calls[chain], call)
			cp, err := checkpoint.Decode(id)
			if err != nil {
				return err
			}
			if ordering == schema.Omnichain {
				if err := recordMixedOrder(ctx, a, call); err != nil {
					return err
				}
			}
			if name == "Factory:Created" {
				child := a.Event.Get("args").(map[string]any)["child"]
				_, err = a.Context.DB.InsertOne(ctx, "account", factoryTraceAccount(ordering, chain, fmt.Sprintf("%d:Factory:Created:%v", chain, child), cp.BlockNumber), store.Conflict{})
				return err
			}
			key := fmt.Sprintf("%d:%s:%s", chain, name, id)
			switch name {
			case mixedAccountCallback:
				key = fmt.Sprintf("%d:%s:%s", chain, name, call.tx)
				err = writeMixedAccount(ctx, a, ordering, accounts, call, key)
			case mixedTransferTo, mixedTransferFrom:
				err = onTransfer(strings.TrimPrefix(name, "Wallet:"))(ctx, a)
			default:
				err = onTrace(name)(ctx, a)
			}
			if err != nil {
				return err
			}
			if reorgs == 0 || chain != faultChain || cp.BlockNumber != 3 || name != faultCallback || !slices.Contains(expected[chain], call) {
				return nil
			}
			// Interrupt the peer on the nested two-wei debit after earlier transfers in the block.
			if name == mixedTransferFrom {
				amount, err := factoryTransferProperty(a, "transfer", "value")
				if err != nil || fmt.Sprint(amount) != "2" {
					return err
				}
			}
			// The transaction must have reached the SQL engine before the process exits.
			result, err := a.Context.DB.SQL(ctx, "SELECT balance::text AS balance FROM account WHERE id = $1", key)
			if err != nil || len(result.Rows) != 1 || result.Rows[0]["balance"] != "3" {
				return fmt.Errorf("pending replayed %s write %v: %v", name, result.Rows, err)
			}
			injecting := !killed
			if injecting {
				if transfers {
					if err := checkPendingTransferBalance(ctx, a, name); err != nil {
						return err
					}
				}
				if err = kill(); err != nil {
					return fmt.Errorf("kill %s: %w", engine, err)
				}
				killed = true
				failedAt = call
			}
			if role == "sync" {
				_, err = a.Context.Client.GetBalance(ctx, "0x1111111111111111111111111111111111111111")
			} else {
				_, err = a.Context.DB.SQL(ctx, "SELECT 1")
			}
			if injecting {
				interrupted = err
			}
			return err
		}
	})
	f := newManagedFiniteFixture(t, backend, source)
	storage := &f.options.Owned.Storage
	if ordering == schema.Isolated {
		storage.Ordering = ordering
		storage.Schema.Tables[0] = schema.Table{Name: "account", PrimaryKey: []string{"chain_id", "id"}, Columns: []schema.Column{
			{Name: "chain_id", Property: "chainId", Type: "integer", NotNull: true},
			{Name: "id", Type: "text", NotNull: true},
			{Name: "balance", Type: "bigint", NotNull: true},
		}}
	}
	if transfers {
		balanceTable := storage.Schema.Tables[0]
		balanceTable.Name = "native_balance"
		storage.Schema.Tables = append(storage.Schema.Tables, balanceTable)
	}
	if ordering == schema.Omnichain {
		storage.Schema.Tables = append(storage.Schema.Tables, schema.Table{Name: "transcript", Columns: []schema.Column{
			{Name: "id", Type: "text", Primary: true}, {Name: "value", Type: "text", NotNull: true},
		}})
	}
	if pg != nil {
		kill = func() error { pg.Kill(t); return nil }
	} else {
		dir := storage.BusinessDirectory
		if role == "sync" {
			dir = storage.SyncDirectory
		}
		kill = testpglite.Track(t, dir)
	}
	var epochs []uint64
	opts := RuntimeOptions{FactorySources: true, SourceCheckpoints: true, Historical: runtimeFixtureInput(f), BuildID: "dual-mixed-engine", OpenID: "original", Requesters: runtimeFactory(node.p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
	open := OpenRuntimePGlite
	if pg != nil {
		open = OpenRuntimePostgres
	}
	var r *RuntimeRunner
	var peerAtPause, peerSafe store.ManagedLiveHead
	var peerCalls []mixedEngineCall
	opts.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
		if ordering == schema.Isolated && (e.Type == "paused" || e.Type == "reorg") {
			c, err := r.Control(ctx)
			if err != nil {
				return err
			}
			if err := checkMixedChainRows(ctx, r.domains.BusinessReader(), c.Cursors[2], rows); err != nil {
				return fmt.Errorf("healthy chain at %s: %w", e.Type, err)
			}
			if e.Type == "paused" {
				peerAtPause, peerSafe = c.Cursors[2], c.SafeHeads[2]
				peerCalls = slices.Clone(calls[2])
				safe, err := checkpoint.Decode(peerSafe.Checkpoint)
				if err != nil || safe.BlockNumber < 2 {
					return fmt.Errorf("healthy chain factory and CALLs were not safe before the fork: %v", peerSafe)
				}
			} else if c.Cursors[2] != peerAtPause || c.SafeHeads[2] != peerSafe || !slices.Equal(calls[2], peerCalls) {
				return fmt.Errorf("chain 1 rollback changed chain 2 cursor, safe head or callbacks")
			}
		}
		if ordering == schema.Omnichain && (e.Type == "paused" || e.Type == "reorg") {
			c, err := r.Control(ctx)
			if err != nil {
				return err
			}
			if e.Type == "paused" {
				peerAtPause = c.Cursors[2]
				return checkMixedOrder(ctx, r, c.OrderedCheckpoint, original)
			}
			if c.Cursors[2].Checkpoint >= peerAtPause.Checkpoint || c.ReplayTargets[2] != peerAtPause.Checkpoint || c.Serving {
				return fmt.Errorf("peer was not rewound to replay its committed suffix: %v", c)
			}
			if err := checkMixedOrder(ctx, r, c.OrderedCheckpoint, expected); err != nil {
				return err
			}
		}
		if e.Type == "reorg" {
			reorgs++
		}
		if e.Type != "block" || forked {
			return nil
		}
		c, err := r.Control(ctx)
		if err != nil {
			return err
		}
		for _, chain := range []uint64{1, 2} {
			h, ok := c.Cursors[chain]
			if !ok {
				return nil
			}
			cp, err := checkpoint.Decode(h.Checkpoint)
			if err != nil {
				return err
			}
			if cp.BlockNumber < 3 {
				return nil
			}
		}
		for chain, all := range original {
			var want []mixedEngineCall
			for _, call := range all {
				if call.checkpoint <= c.Cursors[chain].Checkpoint {
					want = append(want, call)
				}
			}
			if !slices.Equal(calls[chain], want) {
				return fmt.Errorf("chain %d original callbacks got %v, want %v", chain, calls[chain], want)
			}
		}
		if transfers {
			if err := checkMixedBalances(ctx, r, g.factoryTransferGolden, c.Cursors, "old"); err != nil {
				return err
			}
		}
		forked = true
		fork(1)
		node.setLatest(4)
		return nil
	}
	r, err := open(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(context.Background()) })
	out, err := r.Run(ctx)
	if !forked || reorgs != 1 || !killed || interrupted == nil || err == nil || ctx.Err() != nil || out.Ready || out.Completed {
		t.Fatalf("engine %s forked=%t reorgs=%d killed=%t probe=%v result=%+v err=%v ctx=%v", engine, forked, reorgs, killed, interrupted, out, err, ctx.Err())
	}
	if ready, err := r.Ready(ctx); err != nil || ready {
		t.Fatalf("interrupted owner ready=%t err=%v", ready, err)
	}
	_ = r.Close(ctx)
	if pg != nil {
		pg.Restart(t)
		storage.PostgresURL = pg.URL()
		opts.Historical = runtimeFixtureInput(f)
	}
	opts.Live.OnProgress = nil
	for attempt := 1; attempt <= 2; attempt++ {
		opts.OpenID = fmt.Sprintf("reopen-%d", attempt)
		resumed, err := open(ctx, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resumed.Close(context.Background()) })
		c, err := resumed.Control(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if attempt == 1 && (c.Serving || len(c.ReplayTargets) == 0) {
			t.Fatalf("reopened before fork replay: serving=%t targets=%v", c.Serving, c.ReplayTargets)
		}
		if transfers {
			if err := checkMixedBalances(ctx, resumed, g.factoryTransferGolden, c.Cursors, "fresh"); err != nil {
				t.Fatalf("reopen %d before replay: %v", attempt, err)
			}
		}
		if attempt == 1 && (faultCallback == mixedAccountCallback || transfers) {
			key := fmt.Sprintf("%d:%s:%s", faultChain, faultCallback, failedAt.tx)
			if transfers {
				key = fmt.Sprintf("%d:%s:%s", faultChain, faultCallback, failedAt.checkpoint)
			}
			reader := resumed.domains.BusinessReader()
			pending, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT id FROM account WHERE id = $1", key)
			if err != nil || len(pending.Rows) != 0 || c.Cursors[faultChain].Checkpoint >= failedAt.checkpoint {
				t.Fatalf("interrupted callback %s at reopen: rows=%v cursor=%s err=%v", key, pending.Rows, c.Cursors[faultChain].Checkpoint, err)
			}
		}
		if ordering == schema.Isolated {
			if c.Cursors[2].Checkpoint < peerSafe.Checkpoint {
				t.Fatalf("reopen %d lost the healthy chain's safe cursor %v: %v", attempt, peerSafe, c.Cursors[2])
			}
			if err := checkMixedChainRows(ctx, resumed.domains.BusinessReader(), c.Cursors[2], rows); err != nil {
				t.Fatalf("healthy chain before resumed callbacks: %v", err)
			}
		}
		if ordering == schema.Omnichain {
			if err := checkMixedOrder(ctx, resumed, c.OrderedCheckpoint, expected); err != nil {
				t.Fatalf("reopen %d before replay: %v", attempt, err)
			}
			if attempt == 1 {
				finalizeMixedEnds(node)
			}
		}
		calls = map[uint64][]mixedEngineCall{}
		out, err := resumed.Run(ctx)
		if err != nil || !out.Completed || !out.Recovered || !out.Ready {
			t.Fatalf("reopen %d result=%+v err=%v", attempt, out, err)
		}
		for chain, all := range expected {
			var want []mixedEngineCall
			for _, call := range all {
				if call.checkpoint > c.Cursors[chain].Checkpoint {
					want = append(want, call)
				}
			}
			if !slices.Equal(calls[chain], want) {
				t.Fatalf("reopen %d chain %d callback transcript got %v, want %v", attempt, chain, calls[chain], want)
			}
		}
		if attempt == 1 && !slices.Contains(calls[faultChain], failedAt) {
			t.Fatalf("interrupted %s was never replayed", faultCallback)
		}
		final, err := resumed.Control(ctx)
		if err != nil || !final.Serving || len(final.ReplayTargets) != 0 || len(final.Cursors) != 2 {
			t.Fatalf("reopen %d control %+v err=%v", attempt, final, err)
		}
		if ordering == schema.Omnichain {
			if final.OrderedCheckpoint == "" || final.OrderedCheckpoint != final.OrderedSafeCheckpoint {
				t.Fatalf("incomplete global finality: %v", final)
			}
			if err := checkMixedOrder(ctx, resumed, final.OrderedCheckpoint, expected); err != nil {
				t.Fatal(err)
			}
		}
		if transfers {
			if err := checkMixedBalances(ctx, resumed, g.factoryTransferGolden, final.Cursors, "fresh"); err != nil {
				t.Fatal(err)
			}
		}
		for chain, head := range final.Cursors {
			if ordering == schema.Isolated {
				if err := checkMixedChainRows(ctx, resumed.domains.BusinessReader(), head, rows); err != nil {
					t.Fatal(err)
				}
			}
			blocks := g.Old
			if chain == 1 {
				blocks = g.Fresh
			}
			cp, err := checkpoint.Decode(head.Checkpoint)
			if err != nil || cp.BlockNumber != 4 || cp.ChainID != chain || head.Hash != blocks[4]["hash"] {
				t.Fatalf("chain %d wrong canonical head %+v: %v", chain, head, err)
			}
		}
		if err = resumed.Close(ctx); err != nil {
			t.Fatal(err)
		}
		factoryBusinessRows(t, f, rows)
		if ordering == schema.Omnichain {
			checkMixedFactoryCache(t, f, g, expected)
		}
	}
}
