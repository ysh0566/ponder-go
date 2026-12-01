package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/store"
)

func check(source string, serve bool) error {
	address, err := url.Parse(os.Getenv("PONDER_TEST_POSTGRES"))
	if err != nil || address.Hostname() != "127.0.0.1" || address.Path != "/ponder_test" {
		return errors.New("dedicated local test database required")
	}
	fields := map[string]any{}
	if source == "json" {
		fields["statement_timeout"] = 75
		fields["connectionTimeoutMillis"] = 1000
	}
	if source == "url" {
		q := address.Query()
		q.Set("statement_timeout", "75")
		address.RawQuery = q.Encode()
	}
	database := map[string]any{
		"kind": "postgres", "connectionString": address.String(), "poolConfig": fields,
	}
	raw, err := json.Marshal(map[string]any{"database": database})
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "ponder-sql-timeout-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "ponder.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		return err
	}
	project, err := config.ReadProjectDatabase(path, "")
	if err != nil {
		return err
	}
	settings, err := project.PoolConfig.ConnectionConfig("")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := store.OpenPostgresConfig(ctx, settings, store.PostgresPoolOptions{Serve: serve, Max: 30})
	if err != nil {
		return err
	}
	defer db.Close()
	r, err := db.Query(ctx, `SELECT current_setting('statement_timeout') AS statement,
            current_setting('lock_timeout') AS lock,
            current_setting('idle_in_transaction_session_timeout') AS idle`)
	if err != nil {
		return err
	}
	expectedStatement := "0"
	if source == "url" {
		expectedStatement = "75ms"
	}
	expectedAcquire := time.Duration(0)
	if source == "json" {
		expectedAcquire = time.Second
	}
	if len(r.Rows) != 1 || r.Rows[0]["statement"] != expectedStatement ||
		r.Rows[0]["lock"] != "0" || r.Rows[0]["idle"] != "0" || settings.AcquireTimeout != expectedAcquire {
		return fmt.Errorf("unexpected session settings for %s, serve=%v: %v, acquire=%v", source, serve, r.Rows, settings.AcquireTimeout)
	}
	_, err = db.Query(ctx, "SELECT pg_sleep(0.25)")
	outcome := "completed"
	if err != nil {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) {
			return err
		}
		outcome = pgErr.Code
	}
	want := "completed"
	if source == "url" {
		want = "57014"
	}
	if outcome != want {
		return fmt.Errorf("unexpected query outcome %s", outcome)
	}
	fmt.Printf("mode=%s serve=%v acquire=%v statement=%v lock=%v idle_tx=%v query=%s\n", source, serve, settings.AcquireTimeout, r.Rows[0]["statement"], r.Rows[0]["lock"], r.Rows[0]["idle"], outcome)
	return nil
}

func main() {
	for _, serve := range []bool{false, true} {
		for _, source := range []string{"default", "json", "url"} {
			if err := check(source, serve); err != nil {
				panic(err)
			}
		}
	}
}
