package store

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ysh0566/ponder-go/config"
)

func TestProjectPostgresStatementTimeout(t *testing.T) {
	address := os.Getenv("PONDER_TEST_POSTGRES")
	if address == "" {
		t.Fatal("task-owned PostgreSQL required")
	}
	// A nonzero server-side baseline distinguishes inheritance from an explicit zero.
	t.Setenv("PGOPTIONS", "-c statement_timeout=3s")
	for _, tc := range []struct {
		name, fields, urlTimeout, writer, reader string
		cancels                                  bool
	}{
		{"default", "{}", "", "2min", "30s", false},
		{"configured", `{"statement_timeout":75,"connectionTimeoutMillis":1000}`, "", "75ms", "75ms", true},
		{"zero", `{"statement_timeout":0}`, "", "3s", "3s", false},
		{"false", `{"statement_timeout":false}`, "", "3s", "3s", false},
		{"url", `{"statement_timeout":60000}`, "75", "75ms", "75ms", true},
		{"url_zero", `{"statement_timeout":75}`, "0", "0", "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(address)
			if err != nil {
				t.Fatal("invalid test endpoint")
			}
			if tc.urlTimeout != "" {
				q := u.Query()
				q.Set("statement_timeout", tc.urlTimeout)
				u.RawQuery = q.Encode()
			}
			path := filepath.Join(t.TempDir(), "ponder.json")
			if err := os.WriteFile(path, []byte(`{"database":{"kind":"postgres","poolConfig":`+tc.fields+`}}`), 0600); err != nil {
				t.Fatal(err)
			}
			project, err := config.ReadProjectDatabase(path, u.String())
			if err != nil {
				t.Fatal(err)
			}
			settings, err := project.PoolConfig.ConnectionConfig("")
			if err != nil {
				t.Fatal(err)
			}
			for _, role := range []struct {
				name, want string
				serve      bool
			}{
				{"writer", tc.writer, false}, {"serve", tc.reader, true},
			} {
				t.Run(role.name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					db, err := OpenPostgresConfig(ctx, settings, PostgresPoolOptions{Serve: role.serve})
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					assertSessionStatementTimeout(t, db, role.want)
					assertReadOnlyStatementTimeout(t, db, tc.reader)
					err = db.Exec(ctx, "SELECT pg_sleep(0.25)")
					if tc.cancels {
						var pgErr *pgconn.PgError
						if !errors.As(err, &pgErr) || pgErr.Code != "57014" || ctx.Err() != nil {
							t.Fatalf("expected PostgreSQL statement cancellation, got %v", err)
						}
					} else if err != nil {
						t.Fatal(err)
					}
					if err := db.Exec(ctx, "SELECT 1"); err != nil {
						t.Fatal("query after timeout check:", err)
					}
				})
			}
		})
	}
	t.Run("direct_connection", func(t *testing.T) {
		db, err := OpenPostgres(t.Context(), address)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		assertSessionStatementTimeout(t, db, "3s")
		assertReadOnlyStatementTimeout(t, db, "5s")
	})
}

func assertSessionStatementTimeout(t *testing.T, q Querier, want string) {
	t.Helper()
	result, err := q.Query(t.Context(), "SELECT current_setting('statement_timeout') AS timeout")
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || result.Rows[0]["timeout"] != want {
		t.Fatalf("session statement_timeout = %v, want %s", result.Rows, want)
	}
}

func assertReadOnlyStatementTimeout(t *testing.T, backend Backend, want string) {
	t.Helper()
	r, err := queryReadOnlyInNamespace(t.Context(), backend, "public", "SELECT current_setting('statement_timeout') AS timeout")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Rows) != 1 || r.Rows[0]["timeout"] != want {
		t.Fatalf("read-only statement_timeout = %v, want %s", r.Rows, want)
	}
}

func TestManagedPostgresStatementTimeout(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		pool       config.PostgresPoolConfig
	}{
		{"default", "2min", config.PostgresPoolConfig{}},
		{"configured", "7s", config.PostgresPoolConfig{"statement_timeout": 7000}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, m *ManagedFiniteOptions) {
				cfg, err := tc.pool.ConnectionConfig(o.PostgresURL)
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
				assertSessionStatementTimeout(t, backend, tc.want)
				assertSessionStatementTimeout(t, readBackend(backend), tc.want)
			}
		})
	}
}
