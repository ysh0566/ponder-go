package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/ysh0566/ponder-go/internal/devstatus"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/query"
)

// ApplicationIndexer reports whether the configured index is caught up.
// Returning nil marks finite indexing complete while HTTP continues serving,
// unless the indexer provides an explicit result via ApplicationIndexerWithResult.
type ApplicationIndexer interface {
	RunIndexing(context.Context, func(bool)) error
}

// ApplicationIndexerWithResult supports jobs that can finish a run successfully
// before their index is caught up. The callback reports changes during the run.
// The returned bool is the final readiness when err is nil.
type ApplicationIndexerWithResult interface {
	ApplicationIndexer
	RunIndexingWithResult(context.Context, func(bool)) (bool, error)
}

func runApplicationIndexer(ctx context.Context, indexer ApplicationIndexer, ready func(bool)) (bool, error) {
	if worker, ok := indexer.(ApplicationIndexerWithResult); ok {
		return worker.RunIndexingWithResult(ctx, ready)
	}
	err := indexer.RunIndexing(ctx, ready)
	return err == nil, err
}

type Application struct {
	http   *query.HTTPServer
	cancel context.CancelFunc
	done   chan struct{}
	ready  chan struct{}
	err    error
}

// StartApplication waits for the first successful sync. The listener serves
// health and progress from the start of backfill.
func StartApplication(ctx context.Context, engine *Engine, routes *query.Server, host string, port int) (*Application, error) {
	var indexer ApplicationIndexer
	if engine != nil {
		indexer = engine
	}
	app, err := LaunchApplication(ctx, indexer, routes, host, port)
	if err != nil {
		return nil, err
	}
	select {
	case <-app.ready:
		return app, nil
	case <-app.done:
		if app.err != nil {
			return nil, app.err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("application stopped before initial sync")
	}
}

// LaunchApplication returns the bound address before historical indexing completes.
func LaunchApplication(ctx context.Context, indexer ApplicationIndexer, routes *query.Server, host string, port int) (*Application, error) {
	if routes == nil || !routes.HasDatabase() {
		return nil, errors.New("application requires a query server with a store")
	}
	if override, ok := os.LookupEnv("PONDER_HOSTNAME"); ok {
		host = override
	}
	if raw := os.Getenv("PONDER_PORT"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > 65535 {
			return nil, fmt.Errorf("invalid PONDER_PORT %q", raw)
		}
		port = n
	}
	command := os.Getenv("PONDER_COMMAND")
	switch command {
	case "dev", "start", "serve":
	default:
		command = "start"
		if indexer == nil {
			command = "serve"
		}
	}
	routes.SetApplicationMetrics(command)
	run, cancel := context.WithCancel(ctx)
	routes.Ready.Store(false)
	listener, err := query.Listen(run, host, port, routes)
	if err != nil {
		cancel()
		return nil, err
	}
	app := &Application{http: listener, cancel: cancel, done: make(chan struct{}), ready: make(chan struct{})}
	var once sync.Once
	setReady := func(ready bool) {
		ready = ready && run.Err() == nil
		routes.Ready.Store(ready)
		if ready {
			once.Do(func() { close(app.ready) })
		}
	}
	path := os.Getenv(devstatus.FileEnv)
	var monitor *devMonitor
	if path != "" && os.Getenv("PONDER_COMMAND") == "dev" {
		monitor = newDevMonitor()
		run = context.WithValue(run, devMonitorKey{}, monitor)
	}
	type indexingResult struct {
		ready bool
		err   error
	}
	var indexing chan indexingResult
	if indexer == nil {
		setReady(true)
	} else {
		indexing = make(chan indexingResult, 1)
		indexCtx := metrics.WithDatabase(run, routes.Metrics)
		indexCtx = metrics.WithRPC(indexCtx, routes.Metrics)
		indexCtx = metrics.WithChainSync(indexCtx, routes.Metrics)
		indexCtx = metrics.WithRealtime(indexCtx, routes.Metrics)
		indexCtx = metrics.WithReorgs(indexCtx, routes.Metrics)
		indexCtx = metrics.WithHistorical(indexCtx, routes.Metrics)
		indexCtx = metrics.WithHandlers(indexCtx, routes.Metrics)
		go func(out chan<- indexingResult) {
			ready, err := runApplicationIndexer(indexCtx, indexer, setReady)
			out <- indexingResult{ready: ready, err: err}
		}(indexing)
	}
	var reporters sync.WaitGroup
	if monitor != nil {
		reporters.Go(func() { reportDevProgress(run, routes, listener.Addr().String(), path, monitor) })
	}
	go func() {
		defer close(app.done)
		defer reporters.Wait()
		select {
		case <-run.Done():
		case <-listener.Done():
		case result := <-indexing:
			app.err = result.err
			indexing = nil
			if app.err == nil && run.Err() == nil {
				setReady(result.ready)
				select {
				case <-run.Done():
				case <-listener.Done():
				}
			}
		}
		cancel()
		setReady(false)
		shutdown, finish := context.WithTimeout(context.Background(), 3*time.Second)
		defer finish()
		httpErr := listener.Shutdown(shutdown)
		if indexing != nil {
			app.err = (<-indexing).err
		}
		setReady(false)
		if errors.Is(app.err, context.Canceled) || ctx.Err() != nil && errors.Is(app.err, ctx.Err()) {
			app.err = nil
		}
		app.err = errors.Join(app.err, httpErr)
	}()
	return app, nil
}
func (a *Application) Addr() net.Addr { return a.http.Addr() }
func (a *Application) Wait() error    { <-a.done; return a.err }
func (a *Application) Shutdown(ctx context.Context) error {
	a.cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return a.err
	}
}

// reportDevProgress runs only while an interactive watcher is attached.
func reportDevProgress(ctx context.Context, routes *query.Server, address, path string, monitor *devMonitor) {
	timer := time.NewTicker(time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		ready, readyErr := routes.IsReady(ctx)
		report := devstatus.Snapshot{Address: address, Ready: ready, ReadinessUnavailable: readyErr != nil}
		names := monitor.sample(time.Now(), routes.ChainNames, &report)
		if chains, err := routes.Status(ctx); err == nil {
			report.Blocks = make(map[string]uint64, len(chains))
			for name, chain := range chains {
				if n := names[chain.ID]; n != "" {
					name = n
				}
				report.Blocks[name] = chain.Block.Number
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err := report.Write(path); err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
