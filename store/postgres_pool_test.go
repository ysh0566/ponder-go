package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
)

// Exercise admission, exhaustion and reuse on real checked-out connections.
func checkPoolCapacity(t *testing.T, ctx context.Context, pool *sql.DB, available, reserved int, onFull func()) {
	t.Helper()
	if stats := pool.Stats(); stats.MaxOpenConnections != available+reserved || stats.InUse != reserved {
		t.Fatalf("pool max=%d in use=%d, want %d and %d", stats.MaxOpenConnections, stats.InUse, available+reserved, reserved)
	}
	var held []*sql.Conn
	defer func() {
		for _, conn := range held {
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}
	}()
	for i := 0; i < available; i++ {
		conn, err := pool.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	wait, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	extra, err := pool.Conn(wait)
	if err == nil {
		extra.Close()
		t.Fatal("admitted an extra connection")
	}
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("waiting for a full pool: %v (test context %v)", err, ctx.Err())
	}
	if onFull != nil {
		onFull()
	}
	last := held[len(held)-1]
	held = held[:len(held)-1]
	if err := last.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pool.PingContext(ctx); err != nil {
		t.Fatal("released connection did not admit another query", err)
	}
}

func TestPostgresPoolBudget(t *testing.T) {
	address := os.Getenv("PONDER_TEST_POSTGRES")
	if address == "" {
		t.Fatal("explicit task PostgreSQL required")
	}
	for _, tc := range []struct {
		max, want int
		serve     bool
	}{{0, 9, false}, {5, 1, false}, {14, 4, false}, {32, 10, false},
		{0, 28, true}, {3, 1, true}, {14, 12, true}, {32, 30, true}} {
		t.Run(fmt.Sprintf("max_%d_serve_%t", tc.max, tc.serve), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			b, err := OpenPostgresWithPool(ctx, address, PostgresPoolOptions{Max: tc.max, Serve: tc.serve})
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			checkPoolCapacity(t, ctx, b.(*pgBackend).db, tc.want, 0, nil)
		})
	}
	for _, options := range []PostgresPoolOptions{{Max: -1}, {Max: 4}, {Max: 2, Serve: true}} {
		b, err := OpenPostgresWithPool(t.Context(), address, options)
		if err == nil {
			b.Close()
			t.Fatalf("accepted pool options %+v", options)
		}
	}
}

func TestIndependentPostgresPoolBudget(t *testing.T) {
	o := IndependentStorageOptions{PostgresURL: os.Getenv("PONDER_TEST_POSTGRES"), Schema: model(false), Ordering: schema.Multichain}
	suffix := time.Now().UnixNano()
	o.BusinessNamespace = fmt.Sprintf("ponder_go_pool_b_%x", suffix)
	o.SyncNamespace = fmt.Sprintf("ponder_go_pool_s_%x", suffix)
	for _, tc := range []struct{ max, want int }{{5, 1}, {14, 4}} {
		t.Run(fmt.Sprintf("max_%d", tc.max), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			o.PostgresPoolMax = tc.max
			domains, err := OpenIndependentPostgres(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := domains.Close(ctx); err != nil {
					t.Error(err)
				}
			}()
			for _, owner := range []Backend{domains.businessBackend, domains.syncBackend} {
				checkPoolCapacity(t, ctx, readBackend(owner).(*pgBackend).db, tc.want, 1, func() {
					if _, err := owner.Query(ctx, "SELECT 1"); err != nil {
						t.Fatal("owner connection at full query capacity", err)
					}
				})
			}
		})
	}
}

func TestManagedPostgresPoolBudget(t *testing.T) {
	_, _, open := managedFixture(t, "postgres", func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) {
		o.PostgresPoolMax = 5
	})
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer managedTestClose(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Fill both ordinary pools while the two dedicated owner sessions stay
	// checked out. The fifth slot must still be available for a lease renewal.
	for _, owner := range []Backend{s.businessBackend, s.syncBackend} {
		pool := readBackend(owner).(*pgBackend).db
		if n := pool.Stats().MaxOpenConnections; n != 2 {
			t.Fatalf("domain pool limit %d, want 2", n)
		}
		conn, err := pool.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
	}
	if err := s.managed.heartbeat(ctx); err != nil {
		t.Fatal(err)
	}
	checkPoolCapacity(t, ctx, s.control.(*pgBackend).db, 1, 0, nil)
}
