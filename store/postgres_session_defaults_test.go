package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ysh0566/ponder-go/config"
)

type sessionLimits struct{ lock, idle, memory string }

const sessionLimitsQuery = "SELECT current_setting('lock_timeout') AS lock, current_setting('idle_in_transaction_session_timeout') AS idle, current_setting('work_mem') AS memory, pg_backend_pid() AS pid"

func checkSessionLimits(t *testing.T, db Backend, read bool, want sessionLimits) any {
	t.Helper()
	var r Result
	var err error
	if read {
		r, err = queryReadOnlyInNamespace(t.Context(), db, "public", sessionLimitsQuery)
	} else {
		r, err = db.Query(t.Context(), sessionLimitsQuery)
	}
	if err != nil || len(r.Rows) != 1 {
		t.Fatalf("session parameters: %v, %v", r, err)
	}
	row := r.Rows[0]
	if row["lock"] != want.lock || row["idle"] != want.idle || row["memory"] != want.memory {
		t.Fatalf("read=%t got %v, want %+v", read, row, want)
	}
	return row["pid"]
}

func TestPostgresProjectSessionDefaults(t *testing.T) {
	address, err := url.Parse(os.Getenv("PONDER_TEST_POSTGRES"))
	if err != nil || address.Host == "" {
		t.Fatal("explicit test PostgreSQL URL required")
	}
	t.Setenv("PGOPTIONS", "-c lock_timeout=3s -c idle_in_transaction_session_timeout=20s -c work_mem=8MB")
	writer := sessionLimits{"3s", "1h", "8MB"}
	reader := sessionLimits{"500ms", "20s", "512MB"}
	server := sessionLimits{"3s", "20s", "8MB"}
	override := sessionLimits{"2s", "15s", "6MB"}
	zero := sessionLimits{"0", "0", "8MB"}
	for _, tc := range []struct {
		name, params   string
		pool           config.PostgresPoolConfig
		writer, reader sessionLimits
	}{
		{"defaults", "", config.PostgresPoolConfig{}, writer, reader},
		{"statement_timeout_disabled", "", config.PostgresPoolConfig{"statement_timeout": false}, writer, reader},
		{"url", "lock_timeout=2000&idle_in_transaction_session_timeout=15s&work_mem=6MB", config.PostgresPoolConfig{}, override, override},
		{"url_zero", "lock_timeout=0&idle_in_transaction_session_timeout=0", config.PostgresPoolConfig{}, zero, sessionLimits{"0", "0", "512MB"}},
		{"direct", "", nil, server, server},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := *address
			q := u.Query()
			values, err := url.ParseQuery(tc.params)
			if err != nil {
				t.Fatal(err)
			}
			for key := range values {
				q.Set(key, values.Get(key))
			}
			u.RawQuery = q.Encode()
			settings, err := tc.pool.ConnectionConfig(u.String())
			if err != nil {
				t.Fatal(err)
			}
			for _, serve := range []bool{false, true} {
				db, err := OpenPostgresConfig(t.Context(), settings, PostgresPoolOptions{Max: 5, Serve: serve})
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				want := tc.writer
				if serve {
					want = tc.reader
				}
				pid := checkSessionLimits(t, db, false, want)
				if checkSessionLimits(t, db, true, tc.reader) != pid || checkSessionLimits(t, db, false, want) != pid {
					t.Fatal("expected the same pooled session before, during and after the read")
				}
			}
		})
	}
}

func TestPostgresProjectReadLockTimeout(t *testing.T) {
	address := os.Getenv("PONDER_TEST_POSTGRES")
	if address == "" {
		t.Fatal("explicit test PostgreSQL required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	settings, err := (config.PostgresPoolConfig{}).ConnectionConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := OpenPostgres(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	table := fmt.Sprintf("public.ponder_read_lock_%x", time.Now().UnixNano())
	if err := holder.Exec(ctx, "CREATE TABLE "+table+" (id integer)"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := holder.Exec(t.Context(), "DROP TABLE "+table); err != nil {
			t.Error(err)
		}
	}()
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if err := tx.Exec(ctx, "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	var readers []Backend
	for _, serve := range []bool{false, true} {
		db, err := OpenPostgresConfig(ctx, settings, PostgresPoolOptions{Max: 5, Serve: serve})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		readers = append(readers, db)
		_, err = queryReadOnlyInNamespace(ctx, db, "public", "SELECT * FROM "+table)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" || ctx.Err() != nil {
			t.Fatalf("serve=%t, expected server lock timeout, got %v", serve, err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, db := range readers {
		if _, err := queryReadOnlyInNamespace(ctx, db, "public", "SELECT * FROM "+table); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManagedPostgresProjectSessionDefaults(t *testing.T) {
	t.Setenv("PGOPTIONS", "-c lock_timeout=3s -c idle_in_transaction_session_timeout=20s -c work_mem=8MB")
	_, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) {
		cfg, err := (config.PostgresPoolConfig{}).ConnectionConfig(o.PostgresURL)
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
	for _, backend := range []Backend{db.businessBackend, db.syncBackend, db.control} {
		checkSessionLimits(t, backend, false, sessionLimits{"3s", "1h", "8MB"})
		pool := readBackend(backend)
		checkSessionLimits(t, pool, true, sessionLimits{"500ms", "20s", "512MB"})
		checkSessionLimits(t, pool, false, sessionLimits{"3s", "1h", "8MB"})
	}
}
