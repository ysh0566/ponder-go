package store

import (
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/schema"
)

const postgresNameQuery = "SELECT current_setting('application_name') AS name, pg_backend_pid() AS pid"

func checkApplicationName(t *testing.T, db Backend, read bool, want string) any {
	t.Helper()
	var rows Result
	var err error
	if read {
		rows, err = queryReadOnlyInNamespace(t.Context(), db, "public", postgresNameQuery)
	} else {
		rows, err = db.Query(t.Context(), postgresNameQuery)
	}
	if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["name"] != want {
		t.Fatalf("read=%t got %+v, %v; want application_name %q", read, rows.Rows, err, want)
	}
	return rows.Rows[0]["pid"]
}

func TestPostgresApplicationNames(t *testing.T) {
	address, err := url.Parse(os.Getenv("PONDER_TEST_POSTGRES"))
	if err != nil || address.Host == "" {
		t.Fatal("explicit test PostgreSQL required")
	}
	ns := fmt.Sprintf("ponder_go_names_%x", time.Now().UnixNano())
	for _, tc := range []struct {
		name, writer, reader, internal string
		serve                          bool
	}{
		{"writer", ns + "_user", ns + "_readonly", ns + "_internal", false},
		{"serve", ns + "_readonly", ns + "_readonly", ns + "_internal", true},
		{"url", "operator's choice", "operator's choice", "operator's choice", false},
		{"env", "operator-env", "operator-env", "operator-env", false},
		{"empty_url", "", "", "", false},
		{"driver", "", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PGAPPNAME", "")
			u := *address
			q := u.Query()
			q.Del("application_name")
			if tc.name == "env" || tc.name == "url" || tc.name == "empty_url" {
				t.Setenv("PGAPPNAME", "operator-env")
			}
			if tc.name == "empty_url" {
				q.Set("application_name", "")
			}
			if tc.name == "url" {
				q.Set("application_name", tc.writer)
			}
			u.RawQuery = q.Encode()
			pool := config.PostgresPoolConfig{"application_name": "pool option"}
			if tc.name == "driver" {
				pool = nil
			}
			settings, err := pool.ConnectionConfig(u.String())
			if err != nil {
				t.Fatal(err)
			}
			db, err := OpenPostgresConfig(t.Context(), settings, PostgresPoolOptions{Max: 5, Serve: tc.serve, Namespace: ns})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			pid := checkApplicationName(t, db, false, tc.writer)
			if got := checkApplicationName(t, db, true, tc.reader); got != pid {
				t.Fatalf("read used PID %v, expected %v", got, pid)
			}
			if _, err := queryReadOnlyInNamespace(t.Context(), db, "public", "SELECT 1/0"); err == nil {
				t.Fatal("expected read error")
			}
			if got := checkApplicationName(t, db, false, tc.writer); got != pid {
				t.Fatalf("read replaced writer PID %v with %v", pid, got)
			}
			pin, err := db.(*pgBackend).pinDeployment(t.Context(), ns)
			if err != nil {
				t.Fatal(err)
			}
			channel := ns + "_events"
			listener, err := Listen(t.Context(), db, channel)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			rows, err := db.Query(t.Context(), "SELECT application_name AS name FROM pg_stat_activity WHERE pid=$1", pin.pid)
			if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["name"] != tc.internal {
				t.Fatalf("dedicated pin: %+v, %v; want %q", rows.Rows, err, tc.internal)
			}
			rows, err = db.Query(t.Context(), "SELECT application_name AS name FROM pg_stat_activity WHERE query=$1", "LISTEN "+schema.Quote(channel))
			if err != nil || len(rows.Rows) != 1 || rows.Rows[0]["name"] != tc.reader {
				t.Fatalf("notification listener: %+v, %v; want %q", rows.Rows, err, tc.reader)
			}
		})
	}
}

func TestManagedPostgresApplicationNames(t *testing.T) {
	o, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) {
		var err error
		o.PostgresConfig, err = (config.PostgresPoolConfig{}).ConnectionConfig(o.PostgresURL)
		if err != nil {
			t.Fatal(err)
		}
	})
	db, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer managedTestClose(t, db)
	for _, tc := range []struct {
		backend Backend
		want    string
	}{
		{db.businessBackend, o.BusinessNamespace + "_user"},
		{db.syncBackend, "ponder_sync"},
		{db.control, o.BusinessNamespace + "_internal"},
	} {
		checkApplicationName(t, tc.backend, false, tc.want)
		pool := readBackend(tc.backend)
		checkApplicationName(t, pool, true, o.BusinessNamespace+"_readonly")
		checkApplicationName(t, pool, false, tc.want)
	}
	if _, ok := o.PostgresConfig.RuntimeParams["application_name"]; ok {
		t.Fatal("opening a pool changed the shared pgx configuration")
	}
}
