package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/config"
)

func TestProjectPostgresMaxUses(t *testing.T) {
	for _, role := range []string{"writer", "serve"} {
		for _, tc := range []struct{ min, maxUses int }{{0, 1}, {0, 2}, {1, 2}, {99, 2}, {0, 0}} {
			t.Run(fmt.Sprintf("%s/min-%d/uses-%d", role, tc.min, tc.maxUses), func(t *testing.T) {
				p := newRetentionProbe(t, role == "serve", fmt.Sprintf(`{"min":%d,"maxUses":%d,"idleTimeoutMillis":60000}`, tc.min, tc.maxUses))
				// Hold the session used by the opening ping. The next session starts at zero.
				p.take()
				uses := tc.maxUses
				if uses == 0 {
					uses = 4
				}
				pid := 0
				for i := 0; i < uses; i++ {
					conn, got := p.take()
					if i == 0 {
						pid = got
					} else if got != pid {
						t.Fatalf("session changed on checkout %d", i+1)
					}
					tx, err := conn.BeginTx(t.Context(), nil)
					if err != nil {
						t.Fatal(err)
					}
					for range 3 {
						var held int
						if err := tx.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&held); err != nil || held != pid {
							tx.Rollback()
							t.Fatalf("transaction lost session %d: %d %v", pid, held, err)
						}
					}
					if err := tx.Commit(); err != nil {
						t.Fatal(err)
					}
					if err := conn.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if tc.maxUses != 0 {
					p.sessions(1)
				}
				_, fresh := p.take()
				if (fresh == pid) != (tc.maxUses == 0) {
					t.Fatalf("after %d returns: maxUses=%d, previous PID=%d, next PID=%d", uses, tc.maxUses, pid, fresh)
				}
			})
		}
	}
}

// A waiter may take a session directly from its previous owner without an idle interval.
func TestPostgresMaxUsesWaiter(t *testing.T) {
	p := newRetentionProbe(t, false, `{"maxUses":1,"min":1,"idleTimeoutMillis":60000}`)
	p.db.db.SetMaxOpenConns(1)
	conn, first := p.take()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type result struct {
		pid int
		err error
	}
	done := make(chan result, 1)
	go func() {
		var pid int
		err := p.db.db.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid)
		done <- result{pid, err}
	}()
	for p.db.db.Stats().WaitCount == 0 {
		select {
		case <-ctx.Done():
			t.Fatal("query did not queue", ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.pid == first {
		t.Fatalf("waiter received %d after %d: %v", got.pid, first, got.err)
	}
	p.sessions(0)
}

func TestManagedPostgresMaxUses(t *testing.T) {
	_, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) {
		cfg, err := (config.PostgresPoolConfig{"maxUses": 1}).ConnectionConfig(o.PostgresURL)
		if err != nil {
			t.Fatal(err)
		}
		o.PostgresConfig = cfg
	})
	db, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer managedTestClose(t, db)
	for _, pool := range []struct {
		name    string
		backend Backend
		pinned  bool
	}{
		{"business owner", db.businessBackend, true}, {"sync owner", db.syncBackend, true},
		{"business reader", readBackend(db.businessBackend), false}, {"sync reader", readBackend(db.syncBackend), false},
		{"control", db.control, false},
	} {
		t.Run(pool.name, func(t *testing.T) {
			var first any
			for i := range 2 {
				result, err := pool.backend.Query(t.Context(), "SELECT pg_backend_pid() AS pid")
				if err != nil || len(result.Rows) != 1 || result.Rows[0]["pid"] == nil {
					t.Fatalf("read PID: %+v, %v", result, err)
				}
				pid := result.Rows[0]["pid"]
				if i == 1 && (first == pid) != pool.pinned {
					t.Fatalf("PIDs %v and %v, pinned=%t", first, pid, pool.pinned)
				}
				first = pid
			}
		})
	}
	if err := db.managed.heartbeat(t.Context()); err != nil {
		t.Fatal(err)
	}
}
