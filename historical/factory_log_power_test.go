//go:build simulation && hostrecovery

package historical

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

// TestFactoryLogHostRecovery runs once on either side of an externally observed
// interruption. The holder never commits the second replacement Ping.
func TestFactoryLogHostRecovery(t *testing.T) {
	phase := os.Getenv("PONDER_POWER_PHASE")
	if phase != "hold" && phase != "verify" && phase != "rehearse" {
		t.Fatal("set PONDER_POWER_PHASE to hold, verify or rehearse")
	}
	backend := os.Getenv("PONDER_POWER_BACKEND")
	root := os.Getenv("PONDER_POWER_ROOT")
	id, ok := strings.CutPrefix(filepath.Base(root), "ponder-power-")
	if !filepath.IsAbs(root) || !ok || !regexp.MustCompile("^[a-f0-9]{16}$").MatchString(id) {
		t.Fatal("PONDER_POWER_ROOT must be an absolute path ending in ponder-power-<16 lowercase hex digits>")
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	witness := id + "/" + backend + "/" + strings.TrimSpace(string(boot))
	if phase != "hold" {
		previous := os.Getenv("PONDER_POWER_WITNESS")
		previousBoot, ok := strings.CutPrefix(previous, id+"/"+backend+"/")
		if !ok || !regexp.MustCompile("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$").MatchString(previousBoot) {
			t.Fatal("PONDER_POWER_WITNESS must identify the held trial, backend and writer boot ID")
		}
		if phase == "verify" && previous == witness {
			t.Fatal("the host has the same boot ID as the holder; use rehearse for a process-only interruption")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	storage := powerTrialStorage(t, backend, root, id, phase == "hold")
	stamp := filepath.Join(root, "writer")
	if phase == "hold" {
		if err := os.WriteFile(stamp, []byte(witness), 0600); err != nil {
			t.Fatal(err)
		}
		// Persist the trial identity before any index data is written.
		for _, path := range []string{stamp, root, filepath.Dir(root)} {
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			err = f.Sync()
			closeErr := f.Close()
			if err != nil || closeErr != nil {
				t.Fatalf("persisting %s: sync %v, close %v", path, err, closeErr)
			}
		}
	} else if saved, err := os.ReadFile(stamp); err != nil || string(saved) != os.Getenv("PONDER_POWER_WITNESS") {
		t.Fatal("the observer witness does not match the writer on this volume")
	}
	branches := newFactoryLogBranches(t, map[uint64]int{101: 3, 202: 2})
	original := branches.ordered()
	var calls, replacement []string
	handler := func(ctx context.Context, a *indexing.HandlerArgs) error {
		if err := recordFactoryPing(ctx, a, &calls); err != nil {
			return err
		}
		if phase != "hold" || replacement == nil || calls[len(calls)-1] != branches.events[101][3] {
			return nil
		}
		rows, err := a.Context.DB.SQL(ctx, "SELECT id,value FROM account")
		if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["id"] != "shared" || rows.Rows[0]["value"] != strings.Join(replacement[:2], " ") || !slices.Equal(calls, slices.Concat(original, replacement[:2])) {
			return fmt.Errorf("replacement transaction has rows %v, calls %v: %v", rows.Rows, calls, err)
		}
		if backend == "postgres" {
			settings, err := a.Context.DB.SQL(ctx, "SELECT current_setting('fsync') AS fsync, current_setting('synchronous_commit') AS commit_mode")
			if err != nil || len(settings.Rows) != 1 || settings.Rows[0]["fsync"] != "on" || settings.Rows[0]["commit_mode"] != "on" {
				return fmt.Errorf("writer requires fsync=on and synchronous_commit=on, got %v: %v", settings.Rows, err)
			}
		}
		if _, err := fmt.Fprintln(os.Stdout, "PONDER_POWER_HELD", witness); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	}
	build := omniFactoryBuild(t, branches.sources, func(string) indexing.Handler { return handler }, map[uint64]bool{101: true, 202: true}, 50, 3)
	f := finiteFixture{backend: backend, options: Options{Build: build, Owned: indexing.OwnedOptions{Storage: storage, Service: indexing.Options{Errors: &indexing.ErrorState{}}}}}
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), FactorySources: true, SourceCheckpoints: true, BuildID: "factory-host-" + id, OpenID: "holder", Live: &RuntimeLiveOptions{PollingInterval: time.Millisecond}}
	if phase != "hold" {
		if err := branches.replace(t); err != nil {
			t.Fatal(err)
		}
		verifyFactoryLogRecovery(t, ctx, f, branches, o, &calls)
		t.Logf("%s complete, writer witness %s, reader %s", phase, os.Getenv("PONDER_POWER_WITNESS"), witness)
		return
	}
	var writer *RuntimeRunner
	o.Live.OnProgress = func(ctx context.Context, p RuntimeLiveProgress) error {
		if p.Type != "ready" || replacement != nil {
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
		return nil
	}
	writer = runtimeOpen(t, backend, o)
	out, err := writer.Run(ctx)
	t.Fatalf("holder returned before external interruption: result %+v, error %v", out, err)
}

func powerTrialStorage(t *testing.T, backend, root, id string, hold bool) store.IndependentStorageOptions {
	t.Helper()
	storage := store.IndependentStorageOptions{
		BusinessNamespace: "ponder_go_power_b_" + id, SyncNamespace: "ponder_go_power_s_" + id,
		Schema: schema.Schema{Tables: []schema.Table{{Name: "account", PrimaryKey: []string{"id"}, Columns: []schema.Column{
			{Name: "id", Type: "text", NotNull: true}, {Name: "value", Type: "text", NotNull: true},
		}}}},
	}
	switch backend {
	case "postgres":
		storage.PostgresURL = os.Getenv("PONDER_TEST_POSTGRES")
		cfg, err := pgx.ParseConfig(storage.PostgresURL)
		if storage.PostgresURL == "" || err != nil || cfg.Database != "ponder_power_"+id {
			t.Fatal("PONDER_TEST_POSTGRES must name this trial's dedicated ponder_power_<id> database")
		}
		if hold {
			db, err := store.OpenPostgres(t.Context(), storage.PostgresURL)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			rows := managedRows(t, db, "SELECT nspname FROM pg_namespace WHERE left(nspname,length($1))=$1 OR left(nspname,length($2))=$2", storage.BusinessNamespace, storage.SyncNamespace)
			if len(rows) != 0 {
				t.Fatalf("trial namespaces already exist %v", rows)
			}
		}
	case "pglite":
		storage.BusinessDirectory = filepath.Join(root, "business")
		storage.SyncDirectory = filepath.Join(root, "sync")
		if !hold {
			for _, dir := range []string{storage.BusinessDirectory, storage.SyncDirectory} {
				info, err := os.Lstat(filepath.Join(dir, "PG_VERSION"))
				if err != nil || !info.Mode().IsRegular() {
					t.Fatalf("missing original PGlite cluster in %s", dir)
				}
			}
		}
	default:
		t.Fatal("set PONDER_POWER_BACKEND to postgres or pglite")
	}
	if hold {
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
	} else if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		t.Fatal("the original trial directory is missing")
	}
	return storage
}
