package historical

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/indexing"
)

// Open a compiled Go indexer at minimum capacity, then reopen its committed
// deployment with a larger explicit budget and verify the durable ready state.
func TestRuntimePostgresPoolBudget(t *testing.T) {
	p := newFiniteRPC(t, 3)
	raw := fmt.Sprintf(`{"database":{"kind":"postgres","connectionString":%q,"poolConfig":{"max":5,"connectionTimeoutMillis":1500}},"chains":{"one":{"id":1,"rpc":%q,"reorgWindow":1},"two":{"id":2,"rpc":%q,"reorgWindow":1}},"blocks":{"Blocks":{"chain":{"one":{},"two":{}},"startBlock":1,"endBlock":2,"interval":1}}}`, os.Getenv("PONDER_TEST_POSTGRES"), p.server.URL+"/1", p.server.URL+"/2")
	calls := 0
	b := runtimeSourceBuild(t, raw, config.SourceIndexingFunction{Name: "Blocks:block", Fn: indexing.Handler(func(ctx context.Context, a *indexing.HandlerArgs) error {
		calls++
		return finiteIncrement(ctx, a)
	})})
	f := newManagedFiniteFixture(t, "postgres", b)
	// The fixture has checked the dedicated test database. The runner must
	// reach it from the compiled project alone.
	f.options.Owned.Storage.PostgresURL = ""
	o := RuntimeOptions{Historical: runtimeFixtureInput(f), BuildID: "pool-budget"}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for _, tc := range []struct{ override, want int }{{0, 5}, {14, 14}} {
		o.OpenID = fmt.Sprintf("pool-open-%d", tc.want)
		o.Historical.Owned.Storage.PostgresPoolMax = tc.override
		func() {
			r, err := OpenRuntimePostgres(ctx, o)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := r.Close(ctx); err != nil {
					t.Error(err)
				}
			}()
			if max := r.options.Historical.Owned.Storage.PostgresPoolMax; max != tc.want {
				t.Fatalf("runtime uses %d, want %d", max, tc.want)
			}
			if _, err := r.Run(ctx); err != nil {
				t.Fatal(err)
			}
			if ready, err := r.Ready(ctx); !ready || err != nil || calls != 4 {
				t.Fatalf("ready=%t err=%v total indexed blocks=%d", ready, err, calls)
			}
		}()
	}
}
