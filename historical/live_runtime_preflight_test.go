package historical

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/store"
)

// The connection string must parse so a rejected plan reaches its own
// validation. Any attempt to open storage fails the test.
func unopenedPostgresURL(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			t.Error("invalid runtime plan opened a PostgreSQL connection")
			conn.Close()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	return "postgres://test@" + listener.Addr().String() + "/test?sslmode=disable"
}

func TestRuntimePreflightRejectsUnsupported(t *testing.T) {
	for _, kind := range []string{"experimental_isolated", "omnichain", "setup", "start_zero", "invalid_cache_policy", "future_end", "uncached_future_end", "source_future_end"} {
		t.Run(kind, func(t *testing.T) {
			p := newFiniteRPC(t, 3)
			b := runtimeBuild(t, p, 3, 1, indexing.Handler(func(context.Context, *indexing.HandlerArgs) error { return nil }))
			x := b.Executable()
			reason := ""
			switch kind {
			case "experimental_isolated", "omnichain":
				x.Ordering = kind
				reason = "exceeds chain finality"
				if kind == "omnichain" {
					reason = "chain finality"
				}
			case "setup":
				x.SetupCallbacks[0] = []indexing.Object{{"name": "bad:setup"}}
				reason = "non-nil indexing.Handler"
			case "start_zero":
				x.EventCallbacks[0][0]["filter"].(map[string]any)["fromBlock"] = float64(0)
				reason = "startBlock>=1"
			case "invalid_cache_policy":
				x.Chains[0]["cacheRpcRequests"] = "false"
				reason = "boolean cacheRpcRequests"
			case "future_end", "uncached_future_end", "source_future_end":
				if kind == "uncached_future_end" {
					x.Chains[0]["cacheRpcRequests"] = false
				}
				x.EventCallbacks[0][0]["filter"].(map[string]any)["toBlock"] = float64(4)
				reason = "exceeds acquired latest"
			}
			epochs := []uint64{}
			_, err := OpenRuntimePostgres(context.Background(), RuntimeOptions{SourceCheckpoints: kind == "source_future_end", Historical: Options{Build: b, Owned: indexing.OwnedOptions{Storage: store.IndependentStorageOptions{PostgresURL: unopenedPostgresURL(t), BusinessNamespace: "invalid_before_ddl", SyncNamespace: "invalid_before_ddl_sync"}}}, BuildID: "preflight-v1", OpenID: "preflight", Requesters: runtimeFactory(p, &epochs)})
			if err == nil || !strings.Contains(err.Error(), reason) {
				t.Fatalf("unsupported %s reached storage or silently defaulted: %v", kind, err)
			}
		})
	}
}
