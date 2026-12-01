package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/internal/testpglite"
	"github.com/ysh0566/ponder-go/internal/testpostgres"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

func TestMixedSourceEngineRecovery(t *testing.T) {
	for _, order := range []schema.Ordering{schema.Isolated, schema.Multichain, schema.Omnichain} {
		for _, backend := range []string{"postgres", "pglite"} {
			for _, fault := range []struct{ phase, event string }{
				{"replacement-transaction", "Wallet:transaction:to"},
				{"replacement-log", "Child:Ping"},
				{"replacement-call", "Child.run()"},
				{"replacement-transfer", "Wallet:transfer:to"},
				{"dependent-peer-log", "Peer:Ping"},
			} {
				if order == schema.Isolated && fault.event == "Peer:Ping" {
					continue // A fork on chain 101 never replays chain 202 in Isolated mode.
				}
				t.Run(string(order)+"/"+backend+"/"+fault.phase, func(t *testing.T) {
					testMixedSourceProviderReorg(t, order, backend, fault.event)
				})
			}
		}
	}
}

type mixedSourceEngineFault struct {
	open            func() store.Backend
	kill, restart   func()
	armed, fired    atomic.Bool
	written, resume chan struct{}
	probe           chan error
}

func newMixedSourceEngineFault(t *testing.T, backend, dir string) *mixedSourceEngineFault {
	t.Helper()
	f := &mixedSourceEngineFault{written: make(chan struct{}), resume: make(chan struct{}), probe: make(chan error, 1)}
	var open func() (store.Backend, error)
	if backend == "postgres" {
		server := testpostgres.Start(t)
		open = func() (store.Backend, error) { return store.OpenPostgres(t.Context(), server.URL()) }
		f.kill = func() { server.Kill(t) }
		f.restart = func() { server.Restart(t) }
	} else {
		open = func() (store.Backend, error) { return store.OpenPGlite(t.Context(), dir) }
		kill := testpglite.Track(t, dir)
		f.kill = func() {
			if err := kill(); err != nil {
				t.Fatal(err)
			}
		}
		f.restart = func() {}
	}
	f.open = func() store.Backend {
		t.Helper()
		db, err := open()
		if err != nil {
			t.Fatal(err)
		}
		return db
	}
	return f
}

// The insert has reached the database transaction. Hold the callback open
// while the test kills the engine, then query through that same transaction.
func (f *mixedSourceEngineFault) afterWrite(ctx context.Context, c *Context) error {
	if !f.fired.CompareAndSwap(false, true) {
		return nil
	}
	close(f.written)
	// A peer worker can notice the same engine failure and cancel ctx while
	// interrupt is still stopping PostgreSQL. Probe the interrupted transaction
	// after the stop finishes, independently of the worker's cancellation.
	<-f.resume
	probeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, err := c.DB.Find(probeCtx, "deliveries", store.Row{"chain_id": c.Chain.ID, "event": c.Event.Name})
	f.probe <- err
	return err
}

func (f *mixedSourceEngineFault) interrupt(t *testing.T, app *Application) {
	t.Helper()
	resume := sync.OnceFunc(func() { close(f.resume) })
	defer resume()
	select {
	case <-f.written:
	case <-app.done:
		t.Fatalf("indexer stopped before the replacement callback: %v", app.Wait())
	case <-time.After(time.Minute):
		t.Fatal("replacement callback did not reach its write")
	}
	f.kill()
	resume()
	select {
	case err := <-f.probe:
		if err == nil {
			t.Fatal("the interrupted transaction still answered a query")
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("transaction probe was canceled before it reported the engine failure: %v", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("database interruption did not reach the active callback")
	}
	shutdown, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_ = app.Shutdown(shutdown)
	if shutdown.Err() != nil {
		t.Fatal("interrupted indexer did not stop", shutdown.Err())
	}
}

func checkInterruptedMixedSource(t *testing.T, db *store.Store, net mixedSourceNetwork, original map[string]string, interrupted string) {
	t.Helper()
	ctx := t.Context()
	rows, err := db.Read(ctx, "deliveries")
	if err != nil {
		t.Fatal(err)
	}
	// Both transactions emit a log, but only transaction 1 targets the new child.
	// Its contract CALL and native transfer are distinct callbacks at one checkpoint.
	nodes := reorgNodeRPC{t}
	timestamp := func(height uint64) uint64 {
		t.Helper()
		header := nodes.head(net.replacement.node, height)
		value, err := Number(header["timestamp"].(string))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	blockTime := timestamp(2)
	position := func(kind int, index uint64) checkpoint.Checkpoint {
		return checkpoint.Checkpoint{BlockTimestamp: blockTime, ChainID: 101, BlockNumber: 2, TransactionIndex: 1, EventType: kind, EventIndex: index}
	}
	want := checkpoint.Block(timestamp(1), 101, 1, true)
	expected := map[string]string{}
	for _, event := range []struct {
		name, payload string
		cursor        checkpoint.Checkpoint
	}{
		{"Wallet:transaction:to", net.replacement.child, position(checkpoint.Transactions, 0)},
		{"Child:Ping", net.replacement.amount, position(checkpoint.Logs, 1)},
		{"Child.run()", net.replacement.child, position(checkpoint.Traces, 0)},
		{"Wallet:transfer:to", net.replacement.amount, position(checkpoint.Traces, 0)},
	} {
		if event.name == interrupted {
			break
		}
		expected[event.name] = event.payload
		want = event.cursor
	}
	if interrupted == "Peer:Ping" {
		want = checkpoint.Block(blockTime, 101, 2, true)
	}
	if db.Ordering == schema.Isolated {
		expected["Peer:Ping"] = "23"
	}
	for _, row := range rows.Rows {
		name := fmt.Sprint(row["event"])
		value, exists := expected[name]
		id, hash := "101", net.replacement.blockHash
		if name == "Peer:Ping" {
			id, hash = "202", net.peerHash
		}
		if !exists || row["payload"] != value || fmt.Sprint(row["chain_id"]) != id || row["block_hash"] != hash {
			t.Fatalf("unexpected durable delivery before indexing resumed: %v", row)
		}
		delete(expected, name)
	}
	if len(expected) != 0 {
		t.Fatal("committed deliveries missing after engine restart", expected)
	}
	progress, err := db.Progress(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if progress["101"] != checkpoint.MustEncode(want) {
		t.Fatalf("replacement progress after engine restart: got %q, want %v", progress["101"], want)
	}
	header, err := db.SyncedBlock(ctx, 101, 2)
	if err != nil || header == nil || header.Hash != net.replacement.blockHash {
		t.Fatalf("replacement header missing after engine restart: %v, %v", header, err)
	}
	net.checkDiscoveredChild(t, db, net.replacement.child)
	if db.Ordering == schema.Multichain {
		replay, err := db.PendingMultichainReplay(ctx)
		if err != nil || replay == "" {
			t.Fatalf("peer replay not pending after engine restart: %q, %v", replay, err)
		}
	}
	peer := progress["202"]
	if db.Ordering == schema.Isolated {
		if peer != original["202"] {
			t.Fatalf("isolated fork changed peer progress: %q, want %q", peer, original["202"])
		}
	} else if peer >= original["202"] {
		t.Fatalf("global fork did not rewind peer progress: %q, originally %q", peer, original["202"])
	}
}
