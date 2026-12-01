package store

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPostgresConnectionWaitTimeout(t *testing.T) {
	address := os.Getenv("PONDER_TEST_POSTGRES")
	if address == "" {
		t.Fatal("explicit task PostgreSQL required")
	}
	cfg, err := pgx.ParseConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	backend, err := OpenPostgresConfig(ctx, &PostgresConnectionSettings{ConnConfig: cfg, AcquireTimeout: 100 * time.Millisecond}, PostgresPoolOptions{Max: 5})
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	owner, release := context.WithCancel(ctx)
	defer release()
	tx, err := backend.Begin(owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		run  func() error
	}{
		{"query", func() error { _, e := backend.Query(ctx, "SELECT 1"); return e }},
		{"exec", func() error { return backend.Exec(ctx, "SELECT 1") }},
		{"transaction", func() error { _, e := backend.Begin(ctx); return e }},
	} {
		if err := tc.run(); !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("%s wait: %v, parent: %v", tc.name, err, ctx.Err())
		}
	}
	if err := tx.Exec(owner, "SELECT pg_sleep(0.2)"); err != nil {
		t.Fatal("pool wait timeout interrupted admitted SQL", err)
	}
	// Leave the transaction handle alone. Cancellation must return its only slot.
	release()
	if err := backend.Exec(ctx, "SELECT pg_sleep(0.2)"); err != nil {
		t.Fatal("reuse after canceled transaction", err)
	}
	for _, commit := range []bool{true, false} {
		next, err := backend.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if commit {
			err = next.Commit(ctx)
		} else {
			err = next.Rollback(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := backend.Query(ctx, "SELECT 1"); err != nil {
		t.Fatal("reuse after normal transaction", err)
	}
}
