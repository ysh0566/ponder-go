package historical

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type setupCrashSpec struct {
	Backend, Phase, RPC, Marker string
	Storage                     store.IndependentStorageOptions
}

type setupCrashMarker struct {
	TransactionRows            map[string]string `json:"transaction_rows,omitempty"`
	Phase                      string            `json:"phase"`
	Backend                    string            `json:"backend"`
	PID                        int               `json:"pid"`
	Exit                       int               `json:"exit"`
	Setups                     []uint64          `json:"setups"`
	Batches                    *uint64           `json:"batches,omitempty"`
	Bootstraps                 *uint64           `json:"bootstraps,omitempty"`
	PostgresEngineStaysRunning bool              `json:"postgres_engine_stays_running"`
}

func setupCrashHandler(calls *int) indexing.Handler {
	return func(ctx context.Context, a *indexing.HandlerArgs) error {
		*calls++
		_, err := a.Context.DB.InsertOne(ctx, "account", store.Row{"id": fmt.Sprintf("init-%d", finiteChain(a)), "balance": big.NewInt(99)}, store.Conflict{})
		return err
	}
}
func setupCrashChild(t *testing.T, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec setupCrashSpec
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	p := &finiteRPC{server: &httptest.Server{URL: spec.RPC}}
	calls := 0
	var completed []uint64
	exit := func(control *store.ManagedLiveControl, rows map[string]string) {
		mark := setupCrashMarker{
			Phase: spec.Phase, Backend: spec.Backend, PID: os.Getpid(), Exit: 83,
			Setups: completed, TransactionRows: rows, PostgresEngineStaysRunning: spec.Backend == "postgres",
		}
		if control != nil {
			mark.Batches = &control.Batches
			mark.Bootstraps = &control.Bootstraps
		}
		proof, err := json.Marshal(mark)
		if err != nil || os.WriteFile(spec.Marker, proof, 0600) != nil {
			os.Exit(88)
		}
		os.Exit(83)
	}
	write := setupCrashHandler(&calls)
	setup := func(ctx context.Context, a *indexing.HandlerArgs) error {
		if err := write(ctx, a); err != nil {
			return err
		}
		id := finiteChain(a)
		completed = append(completed, id)
		if spec.Phase == "during_second_setup" && id == 2 {
			// A raw query flushes the indexing cache and reads both inserts
			// from the still-open setup transaction.
			observed, err := a.Context.DB.SQL(ctx, "SELECT id,balance::text AS balance FROM account")
			if err != nil {
				return err
			}
			exit(nil, setupCrashBalances(observed.Rows))
		}
		return nil
	}
	block := func(context.Context, *indexing.HandlerArgs) error {
		return errors.New("child reached a block callback before the requested exit")
	}
	b := finiteBuild(t, p, 2, true, block, setup)
	epochs := []uint64{}
	var r *RuntimeRunner
	o := RuntimeOptions{Historical: Options{Build: b, Owned: indexing.OwnedOptions{Storage: spec.Storage, Service: indexing.Options{Errors: &indexing.ErrorState{}}}}, BuildID: "setup-process-crash-v8", OpenID: "setup-crash-child", Requesters: runtimeFactory(p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}, OnSetupCommitted: func(ctx context.Context) error {
		c, err := r.Control(ctx)
		if err != nil || c.Batches != 1 || c.Bootstraps != 1 || c.Serving || calls != 2 {
			os.Exit(86)
		}
		if ready, e := r.Ready(ctx); e != nil || ready {
			os.Exit(87)
		}
		if spec.Phase != "setup_committed_before_events" {
			return fmt.Errorf("setup committed before the requested exit")
		}
		exit(&c, nil)
		return nil
	}}
	r = runtimeOpen(t, spec.Backend, o)
	_, err = r.Run(context.Background())
	t.Fatalf("child failed to exit without defers: %v", err)
}

// Exit the real writer on either side of the shared setup transaction.
func TestRuntimeSetupCrash(t *testing.T) {
	if path := os.Getenv("PONDER_M45_SETUP_CRASH_SPEC"); path != "" {
		setupCrashChild(t, path)
		return
	}
	for _, backend := range []string{"postgres", "pglite"} {
		for _, phase := range []string{"during_second_setup", "committed_before_events"} {
			t.Run(backend+"/"+phase, func(t *testing.T) { runSetupCrash(t, backend, phase) })
		}
	}
}

func runSetupCrash(t *testing.T, backend, phase string) {
	t.Helper()
	committed := phase == "committed_before_events"
	markerPhase := phase
	if committed {
		markerPhase = "setup_committed_before_events"
	}
	continuousRoot(t)
	p := newFiniteRPC(t, 2)
	calls := 0
	blocks := 0
	b := finiteBuild(t, p, 2, true, func(ctx context.Context, a *indexing.HandlerArgs) error {
		blocks++
		return finiteIncrement(ctx, a)
	}, setupCrashHandler(&calls))
	f := newManagedFiniteFixture(t, backend, b)
	dir := newRuntimeExitDirectory(t, "setup-app-crash-")
	marker := filepath.Join(dir, "exit-marker.json")
	raw, err := json.Marshal(setupCrashSpec{Backend: backend, Phase: markerPhase, RPC: p.server.URL, Marker: marker, Storage: f.options.Owned.Storage})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "child-spec.json")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRuntimeSetupCrash$", "-test.v")
	cmd.Env = append(os.Environ(), "PONDER_M45_SETUP_CRASH_SPEC="+path)
	output, err := cmd.CombinedOutput()
	if e := os.WriteFile(filepath.Join(dir, "child.log"), output, 0600); e != nil {
		t.Fatal(e)
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 83 || ctx.Err() != nil {
		t.Fatalf("application exit=%v ctx=%v output=%s", err, ctx.Err(), output)
	}
	proof, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	var marked setupCrashMarker
	wantMarker := setupCrashMarker{
		Phase: markerPhase, Backend: backend, PID: cmd.Process.Pid, Exit: 83,
		Setups: []uint64{1, 2}, PostgresEngineStaysRunning: backend == "postgres",
	}
	wantSetups, wantCommits := 2, 1
	initial := map[string]string{}
	if committed {
		one := uint64(1)
		wantMarker.Batches, wantMarker.Bootstraps = &one, &one
		wantSetups, wantCommits = 0, 0
		initial = map[string]string{"init-1": "99", "init-2": "99"}
	} else {
		wantMarker.TransactionRows = map[string]string{"init-1": "99", "init-2": "99"}
	}
	if err = json.Unmarshal(proof, &marked); err != nil || !reflect.DeepEqual(marked, wantMarker) {
		t.Fatalf("crash boundary marker=%s err=%v", proof, err)
	}
	assertSetupCrashState(t, f, initial, 0)
	epochs := []uint64{}
	commits := 0
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "setup-process-crash-v8", Requesters: runtimeFactory(p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}, OnSetupCommitted: func(context.Context) error { commits++; return nil }}
	for attempt := 0; attempt < 2; attempt++ {
		o.OpenID = fmt.Sprintf("setup-crash-parent-%d", attempt)
		r := runtimeOpen(t, backend, o)
		if ready, e := r.Ready(ctx); e != nil || ready {
			t.Fatalf("ready before actual replay %v %v", ready, e)
		}
		out, err := r.Run(ctx)
		// A pre-commit exit leaves no business batch to recover on the first open.
		wantRecovered := committed || attempt > 0
		if err != nil || !out.Completed || !out.Ready || out.Recovered != wantRecovered || calls != wantSetups || commits != wantCommits || blocks != 4 {
			t.Fatalf("reopen %d: result %+v, setup calls %d, setup commits %d, block calls %d, error %v", attempt, out, calls, commits, blocks, err)
		}
		if err := r.Close(ctx); err != nil {
			t.Fatal(err)
		}
		assertSetupCrashState(t, f, map[string]string{"chain1": "2", "chain2": "2", "init-1": "99", "init-2": "99"}, 2)
	}
}

func setupCrashBalances(rows []map[string]any) map[string]string {
	balances := make(map[string]string, len(rows))
	for _, row := range rows {
		balances[fmt.Sprint(row["id"])] = fmt.Sprint(row["balance"])
	}
	return balances
}

func assertSetupCrashState(t *testing.T, f finiteFixture, want map[string]string, height uint64) {
	t.Helper()
	managedInspect(t, f, func(db store.Backend) {
		ns := schema.Quote(f.options.Owned.Storage.BusinessNamespace)
		result := managedRows(t, db, "SELECT id,balance::text AS balance FROM "+ns+".account")
		got := setupCrashBalances(result)
		if !maps.Equal(got, want) {
			t.Fatalf("persisted rows %v, want %v", got, want)
		}
		positions := managedRows(t, db, "SELECT chain_id::text AS id,p.checkpoint AS latest,f.safe_checkpoint AS safe,f.checkpoint AS finalized FROM "+ns+"._ponder_go_progress p FULL JOIN "+ns+"._ponder_go_finalized f USING(chain_id) ORDER BY chain_id")
		count := 2
		if len(want) == 0 {
			count = 0
		}
		if len(positions) != count {
			t.Fatalf("persisted chain positions %v, want %d", positions, count)
		}
		for i, row := range positions {
			id := uint64(i + 1)
			cp := checkpoint.MustEncode(checkpoint.Block(1000+height, id, height, true))
			if row["id"] != fmt.Sprint(id) || row["latest"] != cp || row["safe"] != cp || row["finalized"] != cp {
				t.Fatalf("persisted positions %v, want chain %d at %s", row, id, cp)
			}
		}
		if height == 0 {
			if undo := managedRows(t, db, "SELECT operation_id FROM "+ns+"._ponder_go_journal"); len(undo) != 0 {
				t.Fatalf("unexpected setup undo rows: %v", undo)
			}
		}
	})
}
