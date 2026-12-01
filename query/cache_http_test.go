package query

import (
	"context"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type firstReadinessCheck struct {
	started atomic.Bool
	waiting chan struct{}
	resume  chan struct{}
}

func (r *firstReadinessCheck) Ready(ctx context.Context) (bool, error) {
	if r.started.CompareAndSwap(false, true) {
		close(r.waiting)
		select {
		case <-r.resume:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return true, nil
}

func TestConcurrentSQLReadsSurviveGC(t *testing.T) {
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db, err := store.New(t.Context(), sourceClientDB(t, dialect), schema.Schema{}, "ponder_go_cache_test", schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			counted := &countTransactions{Backend: db.Backend}
			db.Backend = counted
			server := New(db)
			gate := &firstReadinessCheck{waiting: make(chan struct{}), resume: make(chan struct{})}
			server.Readiness = gate
			release := sync.OnceFunc(func() { close(gate.resume) })
			// Join the handler before the database fixture's cleanup can run.
			finished := make(chan struct{})
			done := make(chan int, 1)
			go func() { defer close(finished); done <- sourceQuery(t, server, "SELECT 1").Code }()
			defer func() { release(); <-finished }()
			select {
			case <-gate.waiting:
			case <-time.After(5 * time.Second):
				t.Fatal("request did not enter readiness")
			}
			if res := sourceQuery(t, server, "SELECT 1"); res.Code != http.StatusOK {
				t.Fatal(res.Body.String())
			}
			runtime.GC()
			release()
			if code := <-done; code != http.StatusOK || counted.count.Load() != 1 {
				t.Fatalf("overlapping HTTP reads: status %d, %d transactions", code, counted.count.Load())
			}

			// Once the last handler has left, the completed entry is weak again.
			<-finished
			runtime.GC()
			if res := sourceQuery(t, server, "SELECT 1"); res.Code != http.StatusOK || counted.count.Load() != 2 {
				t.Fatalf("after both HTTP reads: status %d, %d transactions", res.Code, counted.count.Load())
			}
		})
	}
}
