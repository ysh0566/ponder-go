//go:build ignore

// Run from this directory with go run probe.go postgres or go run probe.go pglite.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/ysh0566/ponder-go/store"
)

//go:embed workload.sql
var workload string

func probe(engine string) error {
	ctx := context.Background()
	var db store.Backend
	var err error
	switch engine {
	case "postgres":
		url := os.Getenv("PONDER_TEST_POSTGRES")
		if url == "" {
			return errors.New("set PONDER_TEST_POSTGRES to the test database")
		}
		db, err = store.OpenPostgres(ctx, url)
	case "pglite":
		db, err = store.OpenPGlite(ctx, "memory://")
	default:
		return errors.New("choose postgres or pglite")
	}
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for _, sql := range []string{
		"CREATE TEMPORARY TABLE timeout_probe(amount bigint) ON COMMIT DROP",
		"INSERT INTO timeout_probe VALUES (7)", "SET LOCAL statement_timeout=0", "SAVEPOINT before_work",
	} {
		if err := tx.Exec(ctx, sql); err != nil {
			return err
		}
	}
	for _, timeout := range []string{"0", "25ms"} {
		if err := tx.Exec(ctx, "SET LOCAL statement_timeout='"+timeout+"'"); err != nil {
			return err
		}
		setting, err := tx.Query(ctx, "SELECT current_setting('statement_timeout') AS timeout")
		if err != nil {
			return err
		}
		if len(setting.Rows) != 1 || setting.Rows[0]["timeout"] != timeout {
			return fmt.Errorf("unexpected timeout setting %v", setting.Rows)
		}
		start := time.Now()
		rows, err := tx.Query(ctx, workload)
		elapsed := time.Since(start)
		outcome := "completed"
		if err != nil {
			var pg interface{ SQLState() string }
			if timeout == "0" || !errors.As(err, &pg) || pg.SQLState() != "57014" {
				return err
			}
			outcome = pg.SQLState()
		} else if len(rows.Rows) != 1 || rows.Rows[0]["total"] != "4500001500000" {
			return fmt.Errorf("unexpected sum %v", rows.Rows)
		}
		if err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT before_work"); err != nil {
			return err
		}
		remaining, err := tx.Query(ctx, "SELECT amount::text AS total FROM timeout_probe")
		if err != nil {
			return err
		}
		if len(remaining.Rows) != 1 || remaining.Rows[0]["total"] != "7" {
			return fmt.Errorf("rows after rollback %v", remaining.Rows)
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"engine": engine, "timeout": timeout, "outcome": outcome, "elapsed_ms": elapsed.Milliseconds(), "row_after_rollback": "7"}); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	rows, err := db.Query(ctx, "SELECT 1::text AS usable")
	if err != nil {
		return err
	}
	if len(rows.Rows) != 1 || rows.Rows[0]["usable"] != "1" {
		return errors.New("connection reuse failed")
	}
	return nil
}

func main() {
	if len(os.Args) != 2 {
		log.Fatal("choose postgres or pglite")
	}
	if err := probe(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}
