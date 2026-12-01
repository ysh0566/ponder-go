package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/ysh0566/ponder-go/config"
)

func TestPostgresIdleConnectionExpiry(t *testing.T) {
	address := os.Getenv("PONDER_TEST_POSTGRES")
	if address == "" {
		t.Fatal("explicit task PostgreSQL required")
	}
	cfg, err := pgx.ParseConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	observer, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	for _, tc := range []struct {
		name     string
		serve    bool
		poolJSON string
		disabled bool
	}{
		{"writer", false, `{"idleTimeoutMillis":100}`, false},
		{"reader", true, `{"idleTimeoutMillis":100}`, false},
		{"disabled", true, `{"idleTimeoutMillis":0}`, true},
		{"default", false, `{}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
			defer cancel()
			path := filepath.Join(t.TempDir(), "ponder.json")
			if err := os.WriteFile(path, []byte(`{"database":{"kind":"postgres","poolConfig":`+tc.poolJSON+`}}`), 0600); err != nil {
				t.Fatal(err)
			}
			project, err := config.ReadProjectDatabase(path, address)
			if err != nil {
				t.Fatal(err)
			}
			settings, err := project.PoolConfig.ConnectionConfig("")
			if err != nil {
				t.Fatal(err)
			}
			backend, err := OpenPostgresConfig(ctx, settings, PostgresPoolOptions{Max: 14, Serve: tc.serve})
			if err != nil {
				t.Fatal(err)
			}
			defer backend.Close()
			pool := backend.(*pgBackend).db
			// Keep one transaction and return three connections to the pool.
			held, err := pool.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback()
			var conns []*sql.Conn
			var pids []int32
			for range 3 {
				conn, err := pool.Conn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				conns = append(conns, conn)
				var pid int32
				if err := conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
					t.Fatal(err)
				}
				pids = append(pids, pid)
			}
			for _, conn := range conns {
				if err := conn.Close(); err != nil {
					t.Fatal(err)
				}
			}
			wantSessions := 0
			if tc.disabled {
				wantSessions = 3
				time.Sleep(1500 * time.Millisecond)
				if s := pool.Stats(); s.Idle != 3 || s.MaxIdleClosed != 0 || s.MaxIdleTimeClosed != 0 {
					t.Fatalf("disabled idle expiry: %+v", s)
				}
			} else {
				for {
					s := pool.Stats()
					if s.MaxIdleTimeClosed == 3 && s.OpenConnections == 1 {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatalf("waiting for three idle connections to expire: %+v", pool.Stats())
					case <-time.After(25 * time.Millisecond):
					}
				}
				if s := pool.Stats(); s.InUse != 1 || s.MaxIdleClosed != 0 {
					t.Fatalf("after idle expiry: %+v", s)
				}
			}
			for {
				var sessions int
				if err := observer.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE pid = ANY($1::integer[])", pids).Scan(&sessions); err != nil {
					t.Fatal(err)
				}
				if sessions == wantSessions {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("observed %d of the returned sessions, want %d", sessions, wantSessions)
				case <-time.After(25 * time.Millisecond):
				}
			}
			if _, err := held.ExecContext(ctx, "SELECT 1"); err != nil {
				t.Fatal("held transaction", err)
			}
			if err := backend.Exec(ctx, "SELECT 1"); err != nil {
				t.Fatal("query after idle window", err)
			}
		})
	}
	negative := -time.Second
	if b, err := OpenPostgresConfig(t.Context(), &PostgresConnectionSettings{ConnConfig: cfg, IdleTimeout: &negative}, PostgresPoolOptions{}); err == nil {
		b.Close()
		t.Fatal("accepted negative idle timeout")
	}
}

func TestManagedPostgresIdleConnectionExpiry(t *testing.T) {
	_, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, m *ManagedFiniteOptions) {
		cfg, err := pgx.ParseConfig(o.PostgresURL)
		if err != nil {
			t.Fatal(err)
		}
		idle := 100 * time.Millisecond
		o.PostgresConfig = &PostgresConnectionSettings{ConnConfig: cfg, IdleTimeout: &idle}
		// Trigger the next lease renewal ourselves, after observing an empty control pool.
		m.HeartbeatInterval, m.HeartbeatTimeout = time.Minute, 2*time.Minute
	})
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer managedTestClose(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	for _, domain := range []Backend{s.businessBackend, s.syncBackend, s.control} {
		if err := readBackend(domain).Exec(ctx, "SELECT 1"); err != nil {
			t.Fatal(err)
		}
	}
	for _, domain := range []Backend{s.businessBackend, s.syncBackend, s.control} {
		db := readBackend(domain).(*pgBackend).db
		held := 1
		if domain == s.control {
			held = 0
		}
		for {
			stats := db.Stats()
			if stats.MaxIdleTimeClosed > 0 && stats.OpenConnections == held && stats.InUse == held {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for idle domain connection to expire: %+v", db.Stats())
			case <-time.After(25 * time.Millisecond):
			}
		}
		if domain != s.control {
			if err := domain.Exec(ctx, "SELECT 1"); err != nil {
				t.Fatal("ownership session", err)
			}
		}
	}
	if err := s.managed.heartbeat(ctx); err != nil {
		t.Fatal("lease renewal after idle eviction", err)
	}
}
