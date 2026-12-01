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

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/store"
)

func probe(useURL bool) error {
	address, err := url.Parse(os.Getenv("PONDER_TEST_POSTGRES"))
	if err != nil || address.Hostname() != "127.0.0.1" || address.Path != "/ponder_test" {
		return errors.New("use a disposable loopback ponder_test database")
	}
	if useURL {
		q := address.Query()
		q.Set("application_name", "ponder_uri")
		q.Set("lock_timeout", "500")
		q.Set("idle_in_transaction_session_timeout", "3600000")
		address.RawQuery = q.Encode()
	}
	dir, err := os.MkdirTemp("", "ponder-role-settings-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	raw, err := json.Marshal(map[string]any{"database": map[string]any{
		"kind": "postgres", "connectionString": address.String(),
		"poolConfig": map[string]any{"maxUses": 1, "application_name": "ponder_audit"},
	}})
	if err != nil {
		return err
	}
	projectFile := filepath.Join(dir, "ponder.json")
	if err := os.WriteFile(projectFile, raw, 0600); err != nil {
		return err
	}
	project, err := config.ReadProjectDatabase(projectFile, "")
	if err != nil {
		return err
	}
	settings, err := project.PoolConfig.ConnectionConfig("")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, serve := range []bool{false, true} {
		if err := session(ctx, settings, serve); err != nil {
			return err
		}
	}
	return nil
}

func session(ctx context.Context, settings *config.PostgresConnectionSettings, serve bool) error {
	db, err := store.OpenPostgresConfig(ctx, settings, store.PostgresPoolOptions{Max: 30, Serve: serve, Namespace: "pool_audit"})
	if err != nil {
		return err
	}
	defer db.Close()
	const query = `SELECT pg_backend_pid() AS pid, current_setting('application_name') AS app,
		current_setting('idle_in_transaction_session_timeout') AS idle, current_setting('lock_timeout') AS lock,
		current_setting('synchronous_commit') AS sync, current_setting('work_mem') AS work_mem`
	for i := 0; i < 2; i++ {
		result, err := db.Query(ctx, query)
		if err != nil {
			return err
		}
		fmt.Printf("serve=%t query=%d %v\n", serve, i+1, result.Rows)
	}
	return nil
}

func main() {
	for _, useURL := range []bool{false, true} {
		fmt.Printf("session parameters in URL: %v\n", useURL)
		if err := probe(useURL); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}
