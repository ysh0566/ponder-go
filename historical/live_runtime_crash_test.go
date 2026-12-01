package historical

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type continuousCrashSpec struct {
	Backend, RPC, Phase, Marker string
	Ordering                    schema.Ordering
	Storage                     store.IndependentStorageOptions
}

type continuousCrashMarker struct {
	Phase                      string                `json:"phase"`
	Operation                  string                `json:"operation"`
	PID                        int                   `json:"pid"`
	Exit                       int                   `json:"exit"`
	PostgresEngineStaysRunning bool                  `json:"postgres_engine_stays_running"`
	PeerSafe                   store.ManagedLiveHead `json:"peerSafe"`
}

func continuousCrashBuild(t *testing.T, p *finiteRPC, order schema.Ordering, calls map[uint64][]uint64, setups *[]uint64) *config.SourceIndexingBuild {
	t.Helper()
	if order == schema.Isolated {
		return isolatedReorgBuild(t, p, "", calls, setups)
	}
	b := runtimeBuild(t, p, 4, 1, indexing.Handler(finiteIncrement))
	for _, c := range b.Executable().Chains {
		c["reorgWindow"] = uint64(600)
	}
	return b
}

func continuousCrashChild(t *testing.T, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec continuousCrashSpec
	if err = json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	p := &finiteRPC{server: &httptest.Server{URL: spec.RPC}}
	var setups []uint64
	b := continuousCrashBuild(t, p, spec.Ordering, map[uint64][]uint64{}, &setups)
	epochs := []uint64{}
	var r *RuntimeRunner
	forked := false
	var peerSafe store.ManagedLiveHead
	o := RuntimeOptions{Historical: Options{Build: b, Owned: indexing.OwnedOptions{Storage: spec.Storage, Service: indexing.Options{Errors: &indexing.ErrorState{}}}}, BuildID: "continuous-crash-v1", OpenID: "crash-child-1", Requesters: runtimeFactory(p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond, OnDurableReorg: func(ctx context.Context, e store.ManagedLiveDomainStage) error {
		if e.Phase != spec.Phase {
			return nil
		}
		if ready, err := r.Ready(ctx); err != nil || ready {
			os.Exit(86)
		}
		proof := continuousCrashMarker{Phase: e.Phase, Operation: e.OperationID, PID: os.Getpid(), Exit: 83, PostgresEngineStaysRunning: spec.Backend == "postgres"}
		proof.PeerSafe = peerSafe
		marker, err := json.Marshal(proof)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(spec.Marker, marker, 0600); err != nil {
			os.Exit(87)
		}
		os.Exit(83)
		return nil
	}, OnProgress: func(ctx context.Context, e RuntimeLiveProgress) error {
		err := forkDuringCrashTest(ctx, r, e, &forked, spec.RPC)
		if err == nil && spec.Ordering == schema.Isolated && forked && peerSafe.Checkpoint == "" {
			control, err := r.Control(ctx)
			if err != nil {
				return err
			}
			peerSafe = control.SafeHeads[2]
		}
		return err
	}}}
	r = runtimeOpen(t, spec.Backend, o)
	_, err = r.Run(context.Background())
	t.Fatalf("child did not abruptly exit at durable %s: %v", spec.Phase, err)
}

// Replace the first chain from block three once both chains have committed that height.
func forkDuringCrashTest(ctx context.Context, r *RuntimeRunner, e RuntimeLiveProgress, forked *bool, endpoint string) error {
	if e.Type != "block" || *forked {
		return nil
	}
	c, err := r.Control(ctx)
	if err != nil {
		return err
	}
	both := len(c.Cursors) == 2
	for _, h := range c.Cursors {
		cp, err := checkpoint.Decode(h.Checkpoint)
		if err != nil {
			return err
		}
		both = both && cp.BlockNumber >= 3
	}
	if both {
		*forked = true
		var yes bool
		client := rpc.New(endpoint + "/1")
		client.Retries = 0
		client.RequestsPerSecond = 0
		return client.Call(ctx, "ponder_test_fork", []any{}, &yes)
	}
	return nil
}

// OS.Exit bypasses the Go application’s runtime and storage cleanup.
func TestRuntimeContinuousCrash(t *testing.T) {
	if path := os.Getenv("PONDER_M45_CONTINUOUS_CRASH_SPEC"); path != "" {
		continuousCrashChild(t, path)
		return
	}
	for _, backend := range []string{"postgres", "pglite"} {
		testRuntimeContinuousAppExit(t, backend)
	}
}

func runContinuousCrashChild(t *testing.T, spec continuousCrashSpec) continuousCrashMarker {
	t.Helper()
	dir := newRuntimeExitDirectory(t, "runtime-app-crash-"+spec.Phase+"-")
	spec.Marker = filepath.Join(dir, "exit-marker.json")
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "child-spec.json")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestRuntimeContinuousCrash$", "-test.v")
	command.Env = append(os.Environ(), "PONDER_M45_CONTINUOUS_CRASH_SPEC="+path)
	output, err := command.CombinedOutput()
	if e := os.WriteFile(filepath.Join(dir, "child.log"), output, 0600); e != nil {
		t.Fatal(e)
	}
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != 83 || ctx.Err() != nil {
		t.Fatalf("abrupt app exit=%v ctx=%v output=%s", err, ctx.Err(), output)
	}
	proof, err := os.ReadFile(spec.Marker)
	if err != nil {
		t.Fatal(err)
	}
	var marked continuousCrashMarker
	if err = json.Unmarshal(proof, &marked); err != nil || marked.Phase != spec.Phase || marked.Exit != 83 || marked.PID != command.Process.Pid || marked.Operation == "" {
		t.Fatalf("invalid crash marker %s: %v", proof, err)
	}
	return marked
}

func testRuntimeContinuousAppExit(t *testing.T, backend string) {
	for _, phase := range []string{"prepare", "business", "ack"} {
		t.Run(backend+"/"+phase, func(t *testing.T) {
			continuousRoot(t)
			s := newContinuousRPC(t, 3)
			b := continuousCrashBuild(t, s.p, schema.Multichain, nil, nil)
			f := newManagedFiniteFixture(t, backend, b)
			marked := runContinuousCrashChild(t, continuousCrashSpec{Backend: backend, RPC: s.p.server.URL, Phase: phase, Storage: f.options.Owned.Storage})
			epochs := []uint64{}
			o := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "continuous-crash-v1", OpenID: "crash-parent-2", Requesters: runtimeFactory(s.p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
			r := runtimeOpen(t, backend, o)
			c, err := r.Control(context.Background())
			if err != nil || c.Recoveries != 1 || c.Serving || len(c.ReplayTargets) == 0 {
				t.Fatalf("actual abrupt-exit recovery=%+v err=%v", c, err)
			}
			out, err := r.Run(context.Background())
			if err != nil || !out.Completed || !out.Recovered || !out.Ready {
				t.Fatalf("actual crash replay=%+v err=%v", out, err)
			}
			evidence, err := r.domains.DomainEvidence(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(evidence), marked.Operation) {
				t.Fatalf("crashed durable intent not retained: %s", evidence)
			}
			if err = r.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			managedInspect(t, f, func(db store.Backend) {
				rows := managedRows(t, db, "SELECT balance::text AS balance FROM "+schema.Quote(f.options.Owned.Storage.BusinessNamespace)+".account ORDER BY id")
				if len(rows) != 2 || fmt.Sprint(rows[0]["balance"]) != "4" || fmt.Sprint(rows[1]["balance"]) != "4" {
					t.Fatalf("crash duplicated/lost committed rows: %v", rows)
				}
			})
		})
	}
}

// The writer exits in the application process. Its two databases are opened
// again by the parent, using the same deployment and a new ownership token.
func TestRuntimeIsolatedAppExit(t *testing.T) {
	for _, backend := range []string{"postgres", "pglite"} {
		for _, phase := range []string{"prepare", "business", "ack"} {
			t.Run(backend+"/"+phase, func(t *testing.T) {
				testIsolatedAppExit(t, backend, phase)
			})
		}
	}
}

func testIsolatedAppExit(t *testing.T, backend, phase string) {
	continuousRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	node := newContinuousRPC(t, 3)
	calls := map[uint64][]uint64{}
	var setups, epochs []uint64
	build := isolatedReorgBuild(t, node.p, "", calls, &setups)
	f := newManagedFiniteFixture(t, backend, build)
	f.options.Owned.Storage.Schema = isolatedReorgSchema()
	marked := runContinuousCrashChild(t, continuousCrashSpec{Backend: backend, Ordering: schema.Isolated, RPC: node.p.server.URL, Phase: phase, Storage: f.options.Owned.Storage})
	safe, err := checkpoint.Decode(marked.PeerSafe.Checkpoint)
	if err != nil || safe.ChainID != 2 || safe.BlockNumber < 2 || marked.PeerSafe.Hash == "" {
		t.Fatalf("peer safe head at exit: %+v, %v", marked.PeerSafe, err)
	}
	opts := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "continuous-crash-v1", Requesters: runtimeFactory(node.p, &epochs), Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
	stop := errors.New("both chains reached their canonical tips")
	for attempt := range 2 {
		clear(calls)
		opts.OpenID = fmt.Sprintf("isolated-recovery-%d", attempt)
		var r *RuntimeRunner
		opts.Live.OnProgress = func(ctx context.Context, e RuntimeLiveProgress) error {
			if e.Type != "ready" {
				return nil
			}
			control, err := r.Control(ctx)
			if err != nil {
				return err
			}
			for _, id := range []uint64{1, 2} {
				h := control.Cursors[id]
				at, err := checkpoint.Decode(h.Checkpoint)
				node.mu.Lock()
				canonical := fmt.Sprint(node.canonical[id][4]["hash"])
				node.mu.Unlock()
				if err != nil || at.ChainID != id || at.BlockNumber != 4 || h.Hash != canonical {
					return fmt.Errorf("chain %d cursor: %+v, want block 4 hash %s", id, h, canonical)
				}
			}
			return stop
		}
		r = runtimeOpen(t, backend, opts)
		control, err := r.Control(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if attempt == 0 && (control.Recoveries != 1 || control.Serving || control.SafeHeads[2] != marked.PeerSafe) {
			t.Fatalf("before replay: %+v, peer safe at exit: %+v", control, marked.PeerSafe)
		}
		result, err := r.Run(ctx)
		if !errors.Is(err, stop) || !result.Recovered {
			t.Fatalf("open %d: %+v: %v", attempt, result, err)
		}
		for _, height := range calls[2] {
			if height <= safe.BlockNumber {
				t.Fatalf("replayed finalized peer block %d, safe %d", height, safe.BlockNumber)
			}
		}
		if len(setups) != 0 {
			t.Fatalf("repeated committed setup: %v", setups)
		}
		evidence, err := r.domains.DomainEvidence(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ledger struct {
			Pending string
			Acks    map[string]struct{ Result store.ManagedLiveDomainResult }
		}
		if err := json.Unmarshal(evidence, &ledger); err != nil {
			t.Fatal(err)
		}
		if ledger.Pending != "" || ledger.Acks[marked.Operation].Result.OperationID != marked.Operation {
			t.Fatalf("reorg %q missing its acknowledgement after reopen, pending %q", marked.Operation, ledger.Pending)
		}
		if err = r.Close(ctx); err != nil {
			t.Fatal(err)
		}
		checkIsolatedLiveRows(t, f, 4, 4, 3)
	}
}
