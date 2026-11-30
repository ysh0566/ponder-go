package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Observing Done allows the test to cancel after the request enters the wait,
// while another transaction still owns the only database connection.
type observedPGliteWait struct {
	context.Context
	waiting chan struct{}
}

func (c observedPGliteWait) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

func TestPGliteQueuedCancellation(t *testing.T) {
	ctx := t.Context()
	db, err := OpenPGlite(ctx, "memory://")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Exec(ctx, "CREATE TABLE queue_test(id int primary key)"); err != nil {
		t.Fatal(err)
	}
	owner, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(context.Background())
	if err := owner.Exec(ctx, "INSERT INTO queue_test VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		run  func(context.Context) error
	}{
		{"query", func(c context.Context) error {
			_, err := db.Query(c, "INSERT INTO queue_test VALUES (2) RETURNING id")
			return err
		}},
		{"exec", func(c context.Context) error {
			return db.Exec(c, "INSERT INTO queue_test VALUES (3)")
		}},
		{"begin", func(c context.Context) error {
			tx, err := db.Begin(c)
			if err == nil {
				tx.Rollback(context.Background())
			}
			return err
		}},
		{"listen", func(c context.Context) error {
			l, err := Listen(c, db, "queue_test")
			if err == nil {
				l.Close()
			}
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pending, cancel := context.WithCancel(ctx)
			defer cancel()
			waiting := make(chan struct{}, 1)
			result := make(chan error, 1)
			go func() {
				result <- tc.run(observedPGliteWait{pending, waiting})
			}()
			select {
			case <-waiting:
				cancel()
			case <-time.After(3 * time.Second):
				t.Fatal("queued operation did not observe its context")
			}
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("queued operation returned %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("queued operation waited for the active transaction")
			}
		})
	}

	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- db.Exec(deadline, "INSERT INTO queue_test VALUES (4)") }()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued exec returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("queued exec stayed blocked past its deadline")
	}
	if err := owner.Exec(ctx, "INSERT INTO queue_test VALUES (5)"); err != nil {
		t.Fatal(err)
	}
	if err := owner.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(ctx, "SELECT array_agg(id ORDER BY id)::text AS ids FROM queue_test")
	if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["ids"] != "{1,5}" {
		t.Fatalf("rows after cancellation %v, error %v", rows, err)
	}
	l, err := Listen(ctx, db, "queue_test")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := db.Exec(ctx, "SELECT pg_notify('queue_test', 'available')"); err != nil {
		t.Fatal(err)
	}
	waitNotification(t, l, "queue_test", "available")
}

// Encoding is part of the actual wire operation. The hook gives the test a
// deterministic point after the transaction starts a request but before send.
type pgliteTestParam func()

func (f pgliteTestParam) MarshalJSON() ([]byte, error) {
	f()
	return []byte(`"1"`), nil
}

func TestPGliteTransactionQueue(t *testing.T) {
	ctx := t.Context()
	db, err := OpenPGlite(ctx, "memory://")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Exec(ctx, "CREATE TABLE queue_test(id int)"); err != nil {
		t.Fatal(err)
	}
	assertIDs := func(t *testing.T, want string) {
		t.Helper()
		rows, err := db.Query(ctx, "SELECT coalesce(array_agg(id ORDER BY id), '{}'::int[])::text AS ids FROM queue_test")
		if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["ids"] != want {
			t.Fatalf("rows %v, want ids %s, error %v", rows, want, err)
		}
	}
	t.Run("canceled during encoding", func(t *testing.T) {
		request, cancel := context.WithCancel(ctx)
		defer cancel()
		err := db.Exec(request, "INSERT INTO queue_test VALUES ($1)", pgliteTestParam(cancel))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled argument encoding returned %v", err)
		}
		assertIDs(t, "{}")
	})

	for _, finish := range []string{"commit", "canceled commit"} {
		t.Run(finish, func(t *testing.T) {
			if err := db.Exec(ctx, "DELETE FROM queue_test"); err != nil {
				t.Fatal(err)
			}
			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			encoding, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			defer release()
			first := make(chan error, 1)
			go func() {
				param := pgliteTestParam(func() { close(encoding); <-resume })
				first <- tx.Exec(ctx, "INSERT INTO queue_test VALUES ($1)", param)
			}()
			select {
			case <-encoding:
			case <-time.After(3 * time.Second):
				t.Fatal("first statement did not enter encoding")
			}
			queued, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			second := make(chan error, 1)
			go func() {
				second <- tx.Exec(queued, "INSERT INTO queue_test VALUES (2)")
			}()
			select {
			case err := <-second:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("queued transaction statement returned %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("queued transaction statement stayed blocked past its deadline")
			}
			commit, stop := context.WithCancel(ctx)
			defer stop()
			if finish == "canceled commit" {
				stop()
			}
			result := make(chan error, 1)
			go func() { result <- tx.Commit(commit) }()
			release()
			if err := <-first; err != nil {
				t.Fatal(err)
			}
			if err := <-result; !errors.Is(err, commit.Err()) {
				t.Fatalf("commit returned %v, want %v", err, commit.Err())
			}
			if finish == "canceled commit" {
				assertIDs(t, "{}")
			} else {
				assertIDs(t, "{1}")
			}
		})
	}
}

type cancelAfterPGliteWrite struct {
	io.WriteCloser
	cancel context.CancelFunc
}

func (w cancelAfterPGliteWrite) Write(data []byte) (int, error) {
	n, err := w.WriteCloser.Write(data)
	if err == nil {
		w.cancel()
	}
	return n, err
}

func TestPGliteSubmittedCommit(t *testing.T) {
	ctx := t.Context()
	db, err := OpenPGlite(ctx, "memory://")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := tx.Exec(ctx, "CREATE TABLE committed_after_send(id integer)"); err != nil {
		t.Fatal(err)
	}
	commit, cancel := context.WithCancel(ctx)
	defer cancel()
	p := db.(*pgliteBackend)
	in := p.in
	p.in = cancelAfterPGliteWrite{in, cancel}
	err = tx.Commit(commit)
	p.in = in
	if err != nil || !errors.Is(commit.Err(), context.Canceled) {
		t.Fatalf("submitted COMMIT returned %v, context %v", err, commit.Err())
	}
	row, err := db.Query(ctx, "SELECT count(*)::text AS n FROM committed_after_send")
	if err != nil || len(row.Rows) != 1 || row.Rows[0]["n"] != "0" {
		t.Fatalf("next query returned %v, error %v", row, err)
	}
}

// Pause the bridge after the real engine computed the tagged result. The Go
// caller can cancel while the original reply is still outstanding on stdout.
func holdPGliteReply(t *testing.T) (wait, release func()) {
	t.Helper()
	dir := t.TempDir()
	ready, proceed := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
	const preload = `const fs = require("node:fs");
const write = process.stdout.write.bind(process.stdout);
process.stdout.write = function(chunk, ...args) {
  if (typeof chunk === "string" && chunk.includes('"tag":"executed"')) {
    fs.writeFileSync(process.env.PONDER_CANCEL_TEST_READY, chunk);
    const pause = new Int32Array(new SharedArrayBuffer(4));
    const deadline = Date.now() + 15000;
    while (!fs.existsSync(process.env.PONDER_CANCEL_TEST_RELEASE)) {
      if (Date.now() > deadline) throw Error("timeout holding tagged PGlite reply");
      Atomics.wait(pause, 0, 0, 5);
    }
  }
  return write(chunk, ...args);
};`
	script := filepath.Join(dir, "hold.cjs")
	if err := os.WriteFile(script, []byte(preload), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PONDER_CANCEL_TEST_READY", ready)
	t.Setenv("PONDER_CANCEL_TEST_RELEASE", proceed)
	t.Setenv("NODE_OPTIONS", strings.TrimSpace(os.Getenv("NODE_OPTIONS")+" --require="+strconv.Quote(script)))
	return func() {
			t.Helper()
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				var result Result
				data, err := os.ReadFile(ready)
				if err == nil && json.Unmarshal(data, &result) == nil && len(result.Rows) == 1 && result.Rows[0]["tag"] == "executed" {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
			t.Fatal("engine did not produce the tagged SQL result")
		}, sync.OnceFunc(func() {
			if err := os.WriteFile(proceed, nil, 0600); err != nil {
				t.Error(err)
			}
		})
}

func TestPGliteSubmittedStatementCancellation(t *testing.T) {
	for _, mode := range []string{"memory", "directory"} {
		t.Run(mode, func(t *testing.T) {
			dir := "memory://"
			if mode == "directory" {
				dir = filepath.Join(t.TempDir(), "db")
			}
			ctx := t.Context()
			wait, release := holdPGliteReply(t)
			backend, err := OpenPGlite(ctx, dir)
			if err != nil {
				t.Fatal(err)
			}
			defer backend.Close()
			db := backend.(*pgliteBackend)
			if err := db.Exec(ctx, "CREATE TABLE cancel_test(id integer)"); err != nil {
				t.Fatal(err)
			}

			tx, err := db.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if err := tx.Exec(ctx, "INSERT INTO cancel_test VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			request, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := tx.Query(request, "INSERT INTO cancel_test VALUES (2) RETURNING 'executed' AS tag")
				done <- err
			}()
			defer release()
			wait()
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("submitted query: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("submitted query waited for its response after cancellation")
			}
			if err := tx.Exec(ctx, "INSERT INTO cancel_test VALUES (3)"); err == nil {
				t.Fatal("aborted transaction accepted another write")
			}
			// A second client cannot use the connection until the old reply and
			// rollback have both passed through the same wire.
			next, stop := context.WithCancel(ctx)
			defer stop()
			waiting := make(chan struct{}, 1)
			go func() { _, err := db.Query(observedPGliteWait{next, waiting}, "SELECT 1"); done <- err }()
			select {
			case <-waiting:
				stop()
			case <-time.After(3 * time.Second):
				t.Fatal("new client did not wait for the canceled transaction")
			}
			if err := <-done; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			release()
			if err := tx.Commit(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("commit with fresh context: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := db.Query(ctx, "SELECT count(*)::text AS count FROM cancel_test")
			if err != nil || len(got.Rows) != 1 || got.Rows[0]["count"] != "0" {
				t.Fatalf("canceled transaction persisted: %v %v", got, err)
			}
			if mode == "directory" {
				if err := backend.Close(); err != nil {
					t.Fatal(err)
				}
				reopened, err := OpenPGlite(ctx, dir)
				if err != nil {
					t.Fatal(err)
				}
				defer reopened.Close()
				rows, err := reopened.Query(ctx, "SELECT count(*)::text AS count FROM cancel_test")
				if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["count"] != "0" {
					t.Fatalf("rows after reopen: %v %v", rows, err)
				}
			}
		})
	}
}

func TestPGliteSubmittedReadOnlyCancellation(t *testing.T) {
	ctx := t.Context()
	wait, release := holdPGliteReply(t)
	backend, err := OpenPGlite(ctx, "memory://")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	db := backend.(*pgliteBackend)

	reader := (&Store{Backend: db, Namespace: "public"}).QueryReader()
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := reader.QueryReadOnlyInNamespace(request, "public", "SELECT 'executed' AS tag")
		done <- err
	}()
	defer release()
	wait()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled public read: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("read-only caller waited for rollback")
	}
	release()
	got, err := reader.QueryReadOnlyInNamespace(ctx, "public", "SELECT 'next' AS tag")
	if err != nil || len(got.Rows) != 1 || got.Rows[0]["tag"] != "next" {
		t.Fatalf("next read: %v %v", got, err)
	}
}

type failPGliteRollback struct {
	io.WriteCloser
	err error
}

func (w failPGliteRollback) Write(frame []byte) (int, error) {
	if bytes.Contains(frame, []byte(`"sql":"ROLLBACK"`)) {
		return 0, w.err
	}
	return w.WriteCloser.Write(frame)
}

func TestPGliteCanceledRollbackFailure(t *testing.T) {
	ctx := t.Context()
	wait, release := holdPGliteReply(t)
	backend, err := OpenPGlite(ctx, "memory://")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	db := backend.(*pgliteBackend)
	failed := errors.New("simulated rollback write failure")
	db.in = failPGliteRollback{db.in, failed}
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := tx.Query(request, "SELECT 'executed' AS tag"); done <- err }()
	defer release()
	wait()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("submitted query did not return on cancel")
	}
	release()
	if err := tx.Commit(ctx); !errors.Is(err, failed) || !errors.Is(err, context.Canceled) {
		t.Fatalf("missing cancellation or rollback error: %v", err)
	}
	if err := tx.Rollback(ctx); !errors.Is(err, failed) {
		t.Fatalf("lost cleanup error: %v", err)
	}
	if _, err := db.Query(ctx, "SELECT 1"); err == nil {
		t.Fatal("connection reused after uncertain rollback")
	}
}
