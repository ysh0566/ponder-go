package historical

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/internal/testpglite"
	"github.com/ysh0566/ponder-go/internal/testpostgres"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestOmnichainFactoryLogForkEngineExit(t *testing.T) {
	for _, engine := range []string{"postgres", "pglite/business", "pglite/sync"} {
		t.Run(engine, func(t *testing.T) { testFactoryLogForkEngineExit(t, engine) })
	}
}

func testFactoryLogForkEngineExit(t *testing.T, engine string) {
	t.Helper()
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	backend, role, _ := strings.Cut(engine, "/")
	var pg *testpostgres.Server
	open := OpenRuntimePGlite
	if backend == "postgres" {
		pg = testpostgres.Start(t)
		t.Setenv("PONDER_TEST_POSTGRES", pg.URL())
		open = OpenRuntimePostgres
	}
	branches := newFactoryLogBranches(t, map[uint64]int{101: 3, 202: 2})
	original := branches.ordered()
	var replacement, calls []string
	var kill func() error
	var killed bool
	var probeErr error
	handler := func(ctx context.Context, a *indexing.HandlerArgs) error {
		if err := recordFactoryPing(ctx, a, &calls); err != nil {
			return err
		}
		if replacement == nil || killed || calls[len(calls)-1] != branches.events[101][3] {
			return nil
		}
		// Confirm both canonical logs reached the business transaction before stopping the engine.
		row, err := a.Context.DB.SQL(ctx, "SELECT value FROM account WHERE id='shared'")
		if err != nil || len(row.Rows) != 1 || row.Rows[0]["value"] != strings.Join(replacement[:2], " ") {
			return fmt.Errorf("uncommitted replacement logs %v: %v", row.Rows, err)
		}
		if err = kill(); err != nil {
			return err
		}
		killed = true
		if role == "sync" {
			_, probeErr = a.Context.Client.GetBalance(ctx, factoryOther)
		} else {
			_, probeErr = a.Context.DB.SQL(ctx, "SELECT 1")
		}
		return probeErr
	}
	build := omniFactoryBuild(t, branches.sources, func(string) indexing.Handler { return handler }, map[uint64]bool{101: true, 202: true}, 50, 3)
	f := omnichainSharedFixture(t, backend, build)
	storage := &f.options.Owned.Storage
	if pg != nil {
		kill = func() error { pg.Kill(t); return nil }
	} else {
		directory := storage.BusinessDirectory
		if role == "sync" {
			directory = storage.SyncDirectory
		}
		kill = testpglite.Track(t, directory)
	}
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), FactorySources: true, SourceCheckpoints: true, BuildID: "factory-fork-engine", OpenID: "original", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
	var writer *RuntimeRunner
	o.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
		if e.Type != "ready" || replacement != nil {
			return nil
		}
		if !slices.Equal(calls, original) {
			return fmt.Errorf("original callbacks %v, want %v", calls, original)
		}
		if err := checkOmnichainShared(ctx, writer, strings.Join(original, " ")); err != nil {
			return err
		}
		if err := branches.replace(t); err != nil {
			return err
		}
		replacement = branches.ordered()
		if len(replacement) != 5 || replacement[0] != branches.events[202][2] || replacement[1] != branches.events[101][3] {
			return fmt.Errorf("unexpected replacement receipts %v", replacement)
		}
		return nil
	}
	writer, err := open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close(context.Background()) })
	out, err := writer.Run(ctx)
	if err == nil || ctx.Err() != nil || !killed || probeErr == nil || out.Ready || out.Completed || !slices.Equal(calls, slices.Concat(original, replacement[:2])) {
		t.Fatalf("engine exit %s: killed=%t probe=%v run=%v ctx=%v out=%+v calls=%v", engine, killed, probeErr, err, ctx.Err(), out, calls)
	}
	if ready, err := writer.Ready(ctx); err != nil || ready {
		t.Fatalf("interrupted writer ready=%t err=%v", ready, err)
	}
	_ = writer.Close(ctx)
	if pg != nil {
		pg.Restart(t)
		storage.PostgresURL = pg.URL()
		o.Historical = runtimeFixtureInput(f)
	}

	verifyFactoryLogRecovery(t, ctx, f, branches, o, &calls)
}

func verifyFactoryLogRecovery(t *testing.T, ctx context.Context, f finiteFixture, branches *factoryLogBranches, o RuntimeOptions, calls *[]string) {
	t.Helper()
	replacement := branches.ordered()
	// Read the business store before opening another runtime can alter its recovery state.
	managedInspect(t, f, func(db store.Backend) {
		ns := schema.Quote(f.options.Owned.Storage.BusinessNamespace)
		rows := managedRows(t, db, "SELECT id,value FROM "+ns+".account")
		if len(rows) != 1 || rows[0]["id"] != "shared" || rows[0]["value"] != replacement[0] {
			t.Fatalf("cold business rows %v, want just %s", rows, replacement[0])
		}
		rows = managedRows(t, db, "SELECT payload::text FROM "+ns+"._ponder_go_live_control WHERE key='control'")
		var control store.ManagedLiveControl
		if len(rows) != 1 {
			t.Fatalf("missing cold control %v", rows)
		}
		if err := json.Unmarshal([]byte(fmt.Sprint(rows[0]["payload"])), &control); err != nil {
			t.Fatal(err)
		}
		for _, id := range []uint64{101, 202} {
			block := branches.nodes[id].call("eth_getBlockByNumber", "0x2", false).(map[string]any)
			head := control.Cursors[id]
			want := checkpoint.MustEncode(checkpoint.Block(1700000020, id, 2, true))
			if head.Checkpoint != want || head.Hash != block["hash"] || head.ParentHash != block["parentHash"] {
				t.Fatalf("cold chain %d head %+v, want replacement block 2 %v", id, head, block["hash"])
			}
		}
	})
	o.Live.OnProgress = nil
	for pass := 1; pass <= 2; pass++ {
		o.OpenID = fmt.Sprintf("restart-%d", pass)
		*calls = nil
		resumed := runtimeOpen(t, f.backend, o)
		var want []string
		if pass == 1 {
			// Reopening rewinds even the committed first Ping to the shared safe
			// checkpoint. Both chains must replay from there in receipt order.
			c, err := resumed.Control(ctx)
			if err != nil || c.Serving || len(c.ReplayTargets) == 0 || c.OrderedCheckpoint != c.OrderedSafeCheckpoint {
				t.Fatalf("before replay: control %+v, err=%v", c, err)
			}
			for _, id := range []uint64{101, 202} {
				head := c.Cursors[id]
				genesis := branches.nodes[id].call("eth_getBlockByNumber", "0x0", false).(map[string]any)
				want := checkpoint.MustEncode(checkpoint.Block(1700000000, id, 0, true))
				if head.Checkpoint != want || head.Hash != genesis["hash"] || head.ParentHash != genesis["parentHash"] {
					t.Fatalf("chain %d resumed at %+v, want genesis %v", id, head, genesis["hash"])
				}
			}
			reader := resumed.domains.BusinessReader()
			rows, err := reader.QueryReadOnlyInNamespace(ctx, reader.Namespace(), "SELECT id,value FROM account")
			if err != nil || len(rows.Rows) != 0 {
				t.Fatalf("rows after reopening the safe prefix %v, err=%v", rows.Rows, err)
			}
			want = replacement
		}
		out, err := resumed.Run(ctx)
		if err != nil || !out.Recovered || !out.Ready || !out.Completed || !slices.Equal(*calls, want) {
			t.Fatalf("restart %d result %+v, calls %v, want %v, err=%v", pass, out, *calls, want, err)
		}
		branches.checkFinal(t, ctx, resumed)
		if err := resumed.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	branches.checkCache(t, f)
}
