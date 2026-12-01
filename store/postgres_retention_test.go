package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ysh0566/ponder-go/config"
)

type retentionProbe struct {
	t        *testing.T
	db       *pgBackend
	observer *pgx.Conn
	name     string
}

func TestPostgresRetentionDuringQueries(t *testing.T) {
	p := newRetentionProbe(t, false, `{"min":1,"idleTimeoutMillis":30,"maxLifetimeSeconds":0.15}`)
	stmt, err := p.db.db.PrepareContext(t.Context(), "SELECT $1::integer FROM pg_sleep(0.005)")
	if err != nil {
		t.Fatal(err)
	}
	defer stmt.Close()
	var workers sync.WaitGroup
	for i := range 8 {
		workers.Go(func() {
			for range 30 {
				var got int
				if err := stmt.QueryRowContext(t.Context(), i).Scan(&got); err != nil || got != i {
					t.Errorf("concurrent prepared query %d returned %d, %v", i, got, err)
					return
				}
			}
		})
	}
	workers.Wait()
	conn, pid := p.take()
	if err := p.db.Close(); err != nil {
		t.Fatal(err)
	}
	p.sessions(1)
	var got int
	if err := conn.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&got); err != nil || got != pid {
		t.Fatalf("pool shutdown interrupted a checked-out session: %d, %v", got, err)
	}
	conn.Close()
	p.sessions(0)
}

func TestManagedPostgresPoolRetention(t *testing.T) {
	_, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, m *ManagedFiniteOptions) {
		cfg, err := (config.PostgresPoolConfig{"min": 1, "idleTimeoutMillis": 75, "maxLifetimeSeconds": 0.25}).ConnectionConfig(o.PostgresURL)
		if err != nil {
			t.Fatal(err)
		}
		o.PostgresConfig = cfg
		m.HeartbeatInterval, m.HeartbeatTimeout = time.Minute, 2*time.Minute
	})
	db, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer managedTestClose(t, db)
	pid := func(b Backend) string {
		t.Helper()
		r, err := b.Query(t.Context(), "SELECT pg_backend_pid() AS pid")
		if err != nil || len(r.Rows) != 1 || r.Rows[0]["pid"] == nil {
			t.Fatalf("read backend PID: %+v, %v", r, err)
		}
		return fmt.Sprint(r.Rows[0]["pid"])
	}
	owners := []Backend{db.businessBackend, db.syncBackend}
	original := []string{pid(owners[0]), pid(owners[1])}
	pools := []Backend{readBackend(owners[0]), readBackend(owners[1]), db.control}
	before := []string{pid(pools[0]), pid(pools[1]), pid(pools[2])}
	time.Sleep(400 * time.Millisecond)
	for i, pool := range pools {
		if pid(pool) == before[i] {
			t.Fatalf("pool %d reused an expired session", i)
		}
	}
	for i, owner := range owners {
		if pid(owner) != original[i] {
			t.Fatalf("deployment lock %d changed sessions", i)
		}
	}
	if err := db.managed.heartbeat(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func newRetentionProbe(t *testing.T, serve bool, fields string) *retentionProbe {
	t.Helper()
	address := os.Getenv("PONDER_TEST_POSTGRES")
	if address == "" {
		t.Fatal("explicit task PostgreSQL required")
	}
	observer, err := pgx.Connect(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { observer.Close(context.Background()) })
	path := filepath.Join(t.TempDir(), "ponder.json")
	if err := os.WriteFile(path, []byte(`{"database":{"kind":"postgres","poolConfig":`+fields+`}}`), 0600); err != nil {
		t.Fatal(err)
	}
	project, err := config.ReadProjectDatabase(path, address)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := project.PoolConfig.ConnectionConfig("")
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("ponder_retention_%x", time.Now().UnixNano())
	cfg.RuntimeParams["application_name"] = name
	b, err := OpenPostgresConfig(t.Context(), cfg, PostgresPoolOptions{Max: 14, Serve: serve})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return &retentionProbe{t, b.(*pgBackend), observer, name}
}

func (p *retentionProbe) sessions(want int) {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 4*time.Second)
	defer cancel()
	for {
		var count int
		if err := p.observer.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE application_name = $1", p.name).Scan(&count); err != nil {
			p.t.Fatal(err)
		}
		if count == want {
			return
		}
		select {
		case <-ctx.Done():
			p.t.Fatalf("observed %d PostgreSQL sessions, want %d", count, want)
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func (p *retentionProbe) take() (*sql.Conn, int) {
	p.t.Helper()
	conn, err := p.db.acquire(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { conn.Close() })
	var pid int
	if err := conn.QueryRowContext(p.t.Context(), "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		p.t.Fatal(err)
	}
	return conn, pid
}

func TestProjectPostgresConnectionRetention(t *testing.T) {
	for _, role := range []string{"writer", "serve"} {
		serve := role == "serve"
		t.Run(role+"/minimum", func(t *testing.T) {
			p := newRetentionProbe(t, serve, `{"min":2,"idleTimeoutMillis":75}`)
			// Opening verifies one connection. The pool grows only with demand.
			time.Sleep(200 * time.Millisecond)
			p.sessions(1)
			first, pid := p.take()
			second, _ := p.take()
			third, _ := p.take()
			third.Close()
			p.sessions(2)
			second.Close()
			first.Close()
			// Also cross database/sql's one-second cleaner interval.
			time.Sleep(1500 * time.Millisecond)
			p.sessions(2)
			conn, reused := p.take()
			if reused != pid {
				t.Fatalf("last returned session %d was replaced with %d", pid, reused)
			}
			second, _ = p.take()
			third, _ = p.take()
			// With three open at every release, all three receive idle timers.
			conn.Close()
			second.Close()
			third.Close()
			p.sessions(0)
		})
		t.Run(role+"/reacquire", func(t *testing.T) {
			p := newRetentionProbe(t, serve, `{"min":1,"idleTimeoutMillis":400}`)
			first, _ := p.take()
			other, pid := p.take()
			other.Close()
			reused, live := p.take()
			if live != pid {
				t.Fatalf("reclaimed %d before idle timeout, got %d", pid, live)
			}
			time.Sleep(600 * time.Millisecond)
			var held int
			if err := reused.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&held); err != nil || held != pid {
				t.Fatalf("old idle timer interrupted checkout: %d, %v", held, err)
			}
			if err := reused.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
				t.Fatal(err)
			}
			p.sessions(1)
			first.Close()
			p.db.Close()
			p.sessions(0)
		})
		for _, minimum := range []int{0, 1, 99} {
			t.Run(fmt.Sprintf("%s/lifetime-min-%d", role, minimum), func(t *testing.T) {
				p := newRetentionProbe(t, serve, fmt.Sprintf(`{"min":%d,"idleTimeoutMillis":60000,"maxLifetimeSeconds":0.25}`, minimum))
				held, pid := p.take()
				tx, err := held.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				other, _ := p.take()
				other.Close()
				p.sessions(1)
				var got int
				if err := tx.QueryRowContext(t.Context(), "SELECT pg_backend_pid()").Scan(&got); err != nil || got != pid {
					t.Fatalf("expired during transaction: %d, %v", got, err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				held.Close()
				p.sessions(0)
				next, fresh := p.take()
				if fresh == pid {
					t.Fatal("expired session reused")
				}
				next.Close()
			})
		}
	}
}
