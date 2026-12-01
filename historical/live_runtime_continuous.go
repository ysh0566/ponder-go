package historical

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/rpc"
	source "github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

// RuntimeLiveOptions enables live polling for default multichain, Isolated and
// Omnichain deployments.
// Wait is a cancellable scheduling boundary; OnProgress observes completed
// native transitions and cannot supply fetched blocks or database receipts.
type RuntimeLiveOptions struct {
	// HeaderCacheCapacity is an optimization only: 0 defaults to4096; 1..4096
	// can reduce memory without changing any proof or persistence requirement.
	HeaderCacheCapacity int
	// PollingInterval overrides each source chain's polling interval when positive.
	PollingInterval time.Duration
	RetryInterval   time.Duration
	Wait            func(context.Context, time.Duration) error
	OnProgress      func(context.Context, RuntimeLiveProgress) error
	OnDurableReorg  func(context.Context, store.ManagedLiveDomainStage) error
}

func runtimeDomainObserver(r *RuntimeRunner) func(context.Context, store.ManagedLiveDomainStage) error {
	if r.options.Live == nil || r.options.Live.OnDurableReorg == nil {
		return nil
	}
	return func(ctx context.Context, e store.ManagedLiveDomainStage) error {
		return r.options.Live.OnDurableReorg(context.WithValue(ctx, runtimeRunnerCallbackKey{}, r), e)
	}
}
func (r *RuntimeRunner) PublicCheckpoints(ctx context.Context) (map[uint64]string, error) {
	return r.domains.RuntimePublicCheckpoints(ctx)
}

type RuntimeLiveProgress struct {
	Type    string
	ChainID uint64
	Head    store.ManagedLiveHead
}

type runtimeLiveItem struct {
	index    int
	event    source.SourceRealtimeEvent
	head     bool
	baseline store.ManagedLiveHead
	initial  string
	// replay holds a real RPC-acquired and ABI-decoded initial block after a
	// global undo restores an inclusive Down cursor. It is not a header receipt.
	replay *runtimeAcquiredBlock
}
type runtimeLiveFetchError struct {
	chainID uint64
	err     error
}

func (e *runtimeLiveFetchError) Error() string { return e.err.Error() }
func (e *runtimeLiveFetchError) Unwrap() error { return e.err }

type runtimeLiveQueue struct {
	cancel   context.CancelFunc
	stop     func()
	joins    []func()
	releases []func()
	next     func() (*source.SourceEventBatch, error, bool)
	children []*source.SourceHistoricalChildren
}

func (q *runtimeLiveQueue) close() {
	q.cancel()
	q.stop()
	for _, join := range q.joins {
		join()
	}
	for _, release := range q.releases {
		release()
	}
}
func runtimeLight(b indexing.Object) indexing.Object {
	return indexing.Object{"number": runtimeHeaderScalar(b["number"]), "hash": b["hash"], "parentHash": b["parentHash"], "timestamp": runtimeHeaderScalar(b["timestamp"])}
}

type runtimeHeadSchedule struct {
	ws       string
	interval time.Duration
}

func newRuntimeHeadSchedule(chain indexing.Object, override time.Duration) (runtimeHeadSchedule, error) {
	name := fmt.Sprint(chain["name"])
	ws, _ := chain["ws"].(string)
	if err := config.ValidateWebSocketEndpoint(name, ws); err != nil {
		return runtimeHeadSchedule{}, err
	}
	interval := time.Second
	if v := chain["pollingInterval"]; v != nil && !filter.IsUndefined(v) {
		// Compiled numeric declarations use float64. Node timers use whole milliseconds.
		if n, ok := v.(float64); ok {
			v = math.Trunc(n)
		}
		ms, err := uintQuantity(v)
		if err != nil || ms < 100 || ms > uint64(math.MaxInt64/int64(time.Millisecond)) {
			return runtimeHeadSchedule{}, fmt.Errorf("invalid polling interval for chain %s: %v", name, chain["pollingInterval"])
		}
		interval = time.Duration(ms) * time.Millisecond
	}
	if override > 0 {
		interval = override
	}
	return runtimeHeadSchedule{ws: ws, interval: interval}, nil
}

func (r *RuntimeRunner) liveWait(ctx context.Context, d time.Duration, heads <-chan struct{}) error {
	if d == 0 {
		d = time.Second
	}
	if wait := r.options.Live.Wait; wait != nil {
		ctx = context.WithValue(ctx, runtimeRunnerCallbackKey{}, r)
		if heads == nil {
			return wait(ctx, d)
		}
		// A head interrupts the clock hook. Join it before starting the next read.
		clock, cancel := context.WithCancel(ctx)
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- wait(clock, d) }()
		select {
		case err := <-result:
			return err
		case <-heads:
			cancel()
			if err := <-result; err != nil && !errors.Is(err, context.Canceled) {
				return err
			}
			return ctx.Err()
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-heads:
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func (r *RuntimeRunner) liveNotify(ctx context.Context, kind string, id uint64, head store.ManagedLiveHead) error {
	if r.options.Live.OnProgress == nil {
		return nil
	}
	return r.options.Live.OnProgress(context.WithValue(ctx, runtimeRunnerCallbackKey{}, r), RuntimeLiveProgress{Type: kind, ChainID: id, Head: head})
}
func runtimeHashBlock(ctx context.Context, requester rpc.Requester, id uint64, hash string) (indexing.Object, error) {
	var raw indexing.Object
	params := []any{hash, false}
	if err := requester.Call(ctx, "eth_getBlockByHash", params, &raw); err != nil {
		return nil, &runtimeLiveFetchError{id, err}
	}
	if raw == nil {
		return nil, fmt.Errorf("retained runtime block %s unavailable", hash)
	}
	return rpc.StandardizeSourceBlock(raw, rpc.ActionRequest{Method: "eth_getBlockByHash", Params: params})
}
func (r *RuntimeRunner) liveBranch(ctx context.Context, requester rpc.Requester, id uint64, c store.ManagedLiveControl, known *runtimeLiveHeaders) (indexing.Object, []indexing.Object, error) {
	cursor := c.Cursors[id]
	final := r.finalized[id]
	if h, ok := c.Finality[id]; ok {
		final = h
	}
	at, _ := checkpoint.Decode(cursor.Checkpoint)
	f, _ := checkpoint.Decode(final.Checkpoint)
	if f.BlockNumber > at.BlockNumber {
		final = cursor
		f = at
	}
	retained := []indexing.Object{}
	head := cursor
	for {
		raw := known.get(head.Hash)
		if raw == nil {
			var err error
			raw, err = runtimeHashBlock(ctx, requester, id, head.Hash)
			if err != nil {
				return nil, nil, err
			}
			known.put(raw)
		}
		actual, err := runtimeHead(id, raw)
		if err != nil || actual != head {
			return nil, nil, fmt.Errorf("retained runtime raw header differs from durable identity: %w", err)
		}
		cp, _ := checkpoint.Decode(head.Checkpoint)
		if cp.BlockNumber == f.BlockNumber {
			if head != final {
				return nil, nil, store.ErrManagedLiveDeepReorg
			}
			for i, j := 0, len(retained)-1; i < j; i, j = i+1, j-1 {
				retained[i], retained[j] = retained[j], retained[i]
			}
			return runtimeLight(raw), retained, nil
		}
		if cp.BlockNumber < f.BlockNumber {
			return nil, nil, store.ErrManagedLiveDeepReorg
		}
		retained = append(retained, runtimeLight(raw))
		parent := known.get(head.ParentHash)
		if parent == nil {
			parent, err = runtimeHashBlock(ctx, requester, id, head.ParentHash)
			if err != nil {
				return nil, nil, err
			}
			known.put(parent)
		}
		head, err = runtimeHead(id, parent)
		if err != nil {
			return nil, nil, err
		}
	}
}

// Probe a disconnected Isolated chain without holding up other generators.
// Readiness waits for the consumer to restore or enroll the returning chain.
func (r *RuntimeRunner) waitForIsolatedRPC(ctx context.Context, i int, requester rpc.Requester, c store.ManagedLiveControl, known *runtimeLiveHeaders) iter.Seq2[*source.SourceEventBatch, error] {
	return func(yield func(*source.SourceEventBatch, error) bool) {
		for {
			if err := r.liveWait(ctx, r.options.Live.RetryInterval, nil); err != nil {
				yield(nil, err)
				return
			}
			id := runtimeChainID(r.build.Chains[i])
			recovered := true
			var err error
			item := &runtimeLiveItem{index: i}
			if r.offlineAtOpen[id] != nil {
				var finalized store.ManagedLiveHead
				finalized, err = r.verifyReturningChain(ctx, i, requester, c.Cursors[id])
				recovered = finalized.Hash != ""
				if recovered && c.Cursors[id].Hash == "" {
					if opening, known := r.finalized[id]; known {
						finalized = opening
					}
					item.baseline, item.initial, err = r.acquireBootstrap(ctx, requester, i, finalized)
				}
				if err != nil && !rpc.IsTransient(err) {
					yield(nil, err)
					return
				}
			} else {
				// Rebuild from the committed cursor and try the next actual source
				// step. A node can serve its head while still failing gap, log or
				// trace reads. Keep healthy workers running throughout those retries.
				seq, _, probeErr := r.liveChainSource(ctx, i, requester, c, known, runtimeHeadSchedule{interval: r.headSchedules[i].interval})
				if probeErr == nil {
					for _, e := range seq {
						probeErr = e
						break
					}
				}
				var fetch *runtimeLiveFetchError
				if probeErr != nil && !errors.As(probeErr, &fetch) {
					yield(nil, probeErr)
					return
				}
				err = probeErr
			}
			if canceled := ctx.Err(); canceled != nil {
				yield(nil, canceled)
				return
			}
			kind := "fetch-retry"
			recovered = recovered && err == nil
			if recovered {
				kind = "rpc-recovered"
			}
			item.event = source.SourceRealtimeEvent{Type: kind}
			if !yield(&source.SourceEventBatch{Events: []indexing.Object{{"runtimeLive": item}}}, nil) || recovered {
				return
			}
		}
	}
}

// Returning chains authenticate their stored position, or supply finality for
// their first bootstrap. A zero head means the endpoint is still behind.
func (r *RuntimeRunner) verifyReturningChain(ctx context.Context, i int, requester rpc.Requester, cursor store.ManagedLiveHead) (store.ManagedLiveHead, error) {
	id := runtimeChainID(r.build.Chains[i])
	raw, err := r.acquireChainFinality(ctx, i, requester.(rpc.AsyncRequester))
	if err != nil {
		return store.ManagedLiveHead{}, err
	}
	head, err := runtimeHead(id, raw)
	if err != nil {
		return store.ManagedLiveHead{}, err
	}
	// The node can return a hash-addressed orphan. Anchor replay to the
	// canonical numbered chain, including the case where the heights match.
	previous := r.finalized[id]
	current, _ := checkpoint.Decode(head.Checkpoint)
	if previous.Hash == "" {
		if cursor.Hash != "" {
			return store.ManagedLiveHead{}, errors.Join(store.ErrManagedLiveReceiptConflict, store.ErrMissingIsolatedBaseline)
		}
		if current.BlockNumber < r.lastSetupBlock(i) {
			return store.ManagedLiveHead{}, nil
		}
		return head, nil
	}
	if cursor.Hash == "" {
		cursor = previous
	}
	limit, _ := checkpoint.Decode(previous.Checkpoint)
	if current.BlockNumber < limit.BlockNumber {
		// A lagging endpoint cannot authenticate this cursor yet.
		return store.ManagedLiveHead{}, nil
	}
	if current.BlockTimestamp < limit.BlockTimestamp {
		return store.ManagedLiveHead{}, store.ErrManagedLiveFinalityRegression
	}
	err = r.walkFinalizedLineageFrom(ctx, requester, id, head, cursor, func(n uint64, acquired store.ManagedLiveHead) error {
		if n == limit.BlockNumber && acquired != previous {
			return store.ErrManagedLiveDeepReorg
		}
		return nil
	})
	if err != nil {
		return store.ManagedLiveHead{}, err
	}
	return head, nil
}

func (r *RuntimeRunner) newLiveQueue(ctx context.Context, epoch *indexing.RuntimeEpoch, c store.ManagedLiveControl, known *runtimeLiveHeaders, offline map[uint64]bool) (q *runtimeLiveQueue, err error) {
	run, cancel := context.WithCancel(ctx)
	q = &runtimeLiveQueue{cancel: cancel, stop: func() {}, children: make([]*source.SourceHistoricalChildren, len(r.build.Chains))}
	owned := q
	ok := false
	defer func() {
		if !ok {
			owned.close()
		}
	}()
	gens := []source.SourceEventGenerator{}
	for i, chain := range r.build.Chains {
		id := runtimeChainID(chain)
		work, release, e := r.domains.BeginRuntimeIO(run)
		if e != nil {
			return nil, e
		}
		q.releases = append(q.releases, release)
		add := func(seq iter.Seq2[*source.SourceEventBatch, error]) {
			gen, join := source.ManagedSourceEventGenerator(work, seq)
			gens = append(gens, gen)
			q.joins = append(q.joins, join)
		}
		if offline[id] {
			add(r.waitForIsolatedRPC(work, i, epoch.Requester(i), c, known))
			continue
		}
		seq, child, e := r.liveChainSource(work, i, epoch.Requester(i), c, known, r.headSchedules[i])
		if e != nil {
			return nil, e
		}
		q.children[i] = child
		add(seq)
	}
	q.next, q.stop = iter.Pull2(source.MergeSourceEventsByCompletion(run, gens))
	ok = true
	return q, nil
}

// liveChainSource reads from one durable cursor. Each call owns its child
// addresses and synchronizer, including any tentative branch reconstruction.
func (r *RuntimeRunner) liveChainSource(work context.Context, i int, requester rpc.Requester, c store.ManagedLiveControl, known *runtimeLiveHeaders, schedule runtimeHeadSchedule) (iter.Seq2[*source.SourceEventBatch, error], *source.SourceHistoricalChildren, error) {
	chain := r.build.Chains[i]
	id := runtimeChainID(chain)
	filters := []filter.Object{}
	for _, cb := range r.session.Callbacks(r.build.EventCallbacks[i]) {
		filters = append(filters, cb["filter"].(map[string]any))
	}
	var child *source.SourceHistoricalChildren
	var err error
	if runtimeRPCCacheEnabled(chain) && !r.options.FactorySources {
		err = r.domains.WithRuntimeSync(work, func(io context.Context, s *store.SourceSyncStore) error {
			var e error
			child, e = source.GetSourceChildAddresses(io, true, filters, s)
			return e
		})
	} else {
		child, err = source.GetSourceChildAddresses(work, false, filters, nil)
	}
	if err != nil {
		return nil, nil, err
	}
	final, retained, e := r.liveBranch(work, requester, id, c, known)
	if e != nil {
		return nil, nil, e
	}
	window, e := uintQuantity(chain["reorgWindow"])
	if e != nil {
		return nil, nil, e
	}
	realtimeChain := source.SourceRealtimeChain{ID: id, Name: fmt.Sprint(chain["name"]), ReorgWindow: window, PollingInterval: uint64(max(1, schedule.interval.Milliseconds()))}
	syncer, e := source.NewManagedSourceRealtimeSync(requester, child, final, retained, filters, realtimeChain)
	if e == nil && r.options.FactorySources {
		syncer, e = source.RestoreManagedFactoryBranchWithCache(work, requester, child, final, retained, filters, realtimeChain, r.factoryLogCache(chain))
		if errors.Is(e, source.ErrManagedFactoryAcquisition) {
			e = &runtimeLiveFetchError{id, e}
		}
	}
	if e != nil {
		return nil, nil, e
	}
	cursor, _ := checkpoint.Decode(c.Cursors[id].Checkpoint)
	seq := func(yield func(*source.SourceEventBatch, error) bool) {
		emit := func(event source.SourceRealtimeEvent, head bool) bool {
			return yield(&source.SourceEventBatch{Events: []indexing.Object{{"runtimeLive": &runtimeLiveItem{index: i, event: event, head: head}}}}, nil)
		}
		n := cursor.BlockNumber
		var heads <-chan struct{}
		if schedule.ws != "" && n < r.ends[id] {
			watch, stop := context.WithCancel(work)
			defer stop()
			heads = source.HeadNotifications(watch, schedule.ws)
		}
		first := true
		if r.options.SourceCheckpoints && !store.ManagedLiveReachedBlock(c, id, n) {
			raw, e := rpc.NewActions(requester).GetSourceBlockByNumber(work, source.Hex(n), true)
			if e != nil {
				yield(nil, &runtimeLiveFetchError{id, e})
				return
			}
			actual, e := runtimeHead(id, raw)
			if e != nil || actual != c.Cursors[id] {
				yield(nil, errors.Join(store.ErrManagedLiveDeepReorg, e))
				return
			}
			historical, e := source.NewSourceHistoricalSync(id, requester, nil, child, r.options.Historical.Acquisition)
			if e != nil {
				yield(nil, e)
				return
			}
			prepared, e := source.PrepareManagedSourceBlock(work, chain, r.build.EventCallbacks[i], r.session, child, historical, n, raw)
			if e != nil {
				yield(nil, &runtimeLiveFetchError{id, e})
				return
			}
			input, e := prepared.DecodeInMemory()
			if e != nil {
				yield(nil, e)
				return
			}
			replay := &runtimeAcquiredBlock{index: i, id: id, head: actual, raw: raw, events: input}
			if !yield(&source.SourceEventBatch{Events: []indexing.Object{{"runtimeLive": &runtimeLiveItem{index: i, event: source.SourceRealtimeEvent{Type: "block", Block: raw}, replay: replay}}}}, nil) {
				return
			}
		}
		for {
			if e := work.Err(); e != nil {
				yield(nil, e)
				return
			}
			if n >= r.ends[id] {
				emit(source.SourceRealtimeEvent{Type: "head"}, true)
				return
			}
			if !first {
				if e := r.liveWait(work, schedule.interval, heads); e != nil {
					yield(nil, e)
					return
				}
			}
			first = false
			progress := source.NewSourceSyncProgressRPC(requester.(rpc.AsyncRequester))
			task := progress.BeginBlockByNumber(work, "latest", true, source.SourceSyncProgressRequestOptions{RetryNullBlockRequest: true})
			// Drain the admitted source future before releasing its epoch permit.
			result, open := <-task
			if !open {
				yield(nil, fmt.Errorf("live source future closed without a result"))
				return
			}
			if err := work.Err(); err != nil {
				yield(nil, err)
				return
			}
			if result.Err != nil {
				yield(nil, &runtimeLiveFetchError{id, result.Err})
				return
			}
			raw := result.Block
			number, e := uintQuantity(raw["number"])
			if e != nil {
				yield(nil, e)
				return
			}
			if number > r.ends[id] {
				raw, e = rpc.NewActions(requester).GetSourceBlockByNumber(work, source.Hex(r.ends[id]), true)
				if e != nil {
					yield(nil, &runtimeLiveFetchError{id, e})
					return
				}
			}
			failed := false
			for event, e := range syncer.SyncManaged(work, raw) {
				if e != nil {
					if errors.Is(e, source.ErrManagedRealtimeFinality) {
						yield(nil, errors.Join(store.ErrManagedLiveDeepReorg, e))
					} else {
						yield(nil, &runtimeLiveFetchError{id, e})
					}
					failed = true
					break
				}
				if event.Type == "block" {
					n, _ = uintQuantity(event.Block["number"])
				}
				if !emit(event, false) {
					return
				}
				if event.Type == "reorg" {
					return
				}
			}
			if failed {
				return
			}
			if !emit(source.SourceRealtimeEvent{Type: "head", Block: raw}, true) {
				return
			}
		}
	}
	return seq, child, nil
}

func (r *RuntimeRunner) runContinuous(ctx context.Context, epoch *indexing.RuntimeEpoch, c store.ManagedLiveControl, headers map[uint64]indexing.Object, result RuntimeResult, ready func(bool)) (out RuntimeResult, runErr error) {
	ctx = metrics.WithHistorical(ctx, nil)
	out = result
	var q *runtimeLiveQueue
	defer func() {
		if runErr != nil {
			r.transitioning.Store(true)
			ready(false)
			out.Ready = false
			out.Completed = false
		}
		if q != nil {
			q.close()
		}
		if epoch != nil {
			runErr = errors.Join(runErr, epoch.Abort(context.Background()))
		}
	}()
	capacity := r.options.Live.HeaderCacheCapacity
	if capacity == 0 {
		capacity = 4096
	}
	known := newRuntimeLiveHeaders(capacity)
	for _, raw := range headers {
		known.put(raw)
	}
	learned, err := epoch.Seal(ctx)
	if err != nil {
		return out, err
	}
	epoch = nil
	publishPhases := func() {
		if registry := metrics.ChainSync(ctx); registry != nil {
			for _, chain := range r.build.Chains {
				id := runtimeChainID(chain)
				if r.offlineAtOpen[id] == nil {
					registry.SetSyncPhase(fmt.Sprint(chain["name"]), store.ManagedLiveReachedBlock(c, id, r.ends[id]))
				}
			}
		}
	}
	publishPhases()
	seen := map[uint64]bool{}
	activate := func() error {
		if e := r.domains.ActivateRuntime(ctx, r.nextID("live-activate"), c.Cursors); e != nil {
			return e
		}
		r.transitioning.Store(false)
		ready(true)
		out.Ready = true
		if r.options.OnActivated != nil {
			if e := r.options.OnActivated(context.WithValue(ctx, runtimeRunnerCallbackKey{}, r)); e != nil {
				return e
			}
		}
		return r.liveNotify(ctx, "ready", 0, store.ManagedLiveHead{})
	}
	if c.Serving {
		ready(true)
	}
	if len(r.offlineAtOpen) == 0 && runtimeCanActivate(c) && !c.Serving {
		if err = activate(); err != nil {
			return out, err
		}
		c, err = r.domains.Control(ctx)
		if err != nil {
			return out, err
		}
	}
	var offline map[uint64]bool
	if r.build.Ordering == string(schema.Isolated) {
		offline = make(map[uint64]bool)
		for id := range r.offlineAtOpen {
			offline[id] = true
		}
	}
	waitForRetry := func(fetch *runtimeLiveFetchError) error {
		if offline != nil {
			offline[fetch.chainID] = true
			return r.liveNotify(ctx, "fetch-retry", fetch.chainID, store.ManagedLiveHead{})
		}
		if err := r.liveNotify(ctx, "fetch-retry", 0, store.ManagedLiveHead{}); err != nil {
			return err
		}
		return r.liveWait(ctx, r.options.Live.RetryInterval, nil)
	}
	sealQueue := func() error {
		q.close()
		q = nil
		var err error
		learned, err = epoch.Seal(ctx)
		if err == nil {
			epoch = nil
		}
		return err
	}
	restart := func() error {
		for {
			var e error
			epoch, e = r.newEpoch(ctx, learned)
			if e != nil {
				return e
			}
			q, e = r.newLiveQueue(epoch.Context(), epoch, c, known, offline)
			if e == nil {
				seen = map[uint64]bool{}
				return nil
			}
			var fetch *runtimeLiveFetchError
			if !errors.As(e, &fetch) || ctx.Err() != nil {
				return e
			}
			// A failed constructor has already canceled and joined its partial
			// queue. Seal this generation before any retry; keep only profiles.
			r.transitioning.Store(true)
			ready(false)
			out.Ready = false
			learned, e = epoch.Seal(ctx)
			if e != nil {
				return e
			}
			epoch = nil
			c, e = r.domains.Control(ctx)
			if e != nil {
				return e
			}
			if c.Serving {
				if e = r.domains.PauseRuntime(ctx, r.nextID("restore-pause")); e != nil {
					return e
				}
			}
			if e = waitForRetry(fetch); e != nil {
				return e
			}
			c, e = r.domains.Control(ctx)
			if e != nil {
				return e
			}
		}
	}
	if err = restart(); err != nil {
		return out, err
	}
	retryFetch := func(e error) error {
		var fetch *runtimeLiveFetchError
		if !errors.As(e, &fetch) || ctx.Err() != nil {
			return e
		}
		r.transitioning.Store(true)
		ready(false)
		out.Ready = false
		if e = sealQueue(); e != nil {
			return e
		}
		c, e = r.domains.Control(ctx)
		if e != nil {
			return e
		}
		if c.Serving {
			if e = r.domains.PauseRuntime(ctx, r.nextID("fetch-pause")); e != nil {
				return e
			}
		}
		if e = waitForRetry(fetch); e != nil {
			return e
		}
		c, e = r.domains.Control(ctx)
		if e != nil {
			return e
		}
		return restart()
	}
	for {
		batch, e, ok := q.next()
		if e != nil {
			if e = retryFetch(e); e != nil {
				return out, e
			}
			continue
		}
		if !ok {
			q.close()
			q = nil
			all := true
			for id, end := range r.ends {
				all = all && store.ManagedLiveReachedBlock(c, id, end)
			}
			if !all {
				return out, fmt.Errorf("continuous source ended before configured ranges completed")
			}
			learned, e = epoch.Seal(ctx)
			if e != nil {
				return out, e
			}
			epoch = nil
			if !c.Serving {
				if !runtimeCanActivate(c) {
					return out, store.ErrManagedLivePendingActions
				}
				if e = activate(); e != nil {
					return out, e
				}
			}
			out.Completed = true
			return out, nil
		}
		if len(batch.Events) != 1 {
			return out, fmt.Errorf("invalid live source envelope")
		}
		item, ok := batch.Events[0]["runtimeLive"].(*runtimeLiveItem)
		if !ok {
			return out, fmt.Errorf("invalid live source item")
		}
		i := item.index
		id := runtimeChainID(r.build.Chains[i])
		event := item.event
		switch event.Type {
		case "fetch-retry":
			if e = r.liveNotify(ctx, "fetch-retry", id, store.ManagedLiveHead{}); e != nil {
				return out, e
			}
			continue
		case "rpc-recovered":
			if e = sealQueue(); e != nil {
				return out, e
			}
			if r.offlineAtOpen[id] != nil {
				if _, initialized := c.Cursors[id]; !initialized {
					epoch, e = r.newEpoch(ctx, learned)
					if e != nil {
						return out, e
					}
					if e = r.applyBootstrap(ctx, epoch, c, map[uint64]store.ManagedLiveHead{id: item.baseline}, map[uint64]string{id: item.initial}); e != nil {
						return out, e
					}
					c, e = r.domains.Control(ctx)
					if e != nil {
						return out, e
					}
					r.finalized[id] = c.FinalizedHeads[id]
					if e = r.notifySetupCommitted(ctx, c); e != nil {
						return out, e
					}
					learned, e = epoch.Seal(ctx)
					if e != nil {
						return out, e
					}
					epoch = nil
				}
				delete(r.offlineAtOpen, id)
				cursor := c.Cursors[id]
				cp, _ := checkpoint.Decode(cursor.Checkpoint)
				if store.ManagedLiveReachedBlock(c, id, cp.BlockNumber) {
					r.observeSyncHead(ctx, i, cursor)
				}
				metrics.ChainSync(ctx).SetSyncPhase(fmt.Sprint(r.build.Chains[i]["name"]), store.ManagedLiveReachedBlock(c, id, r.ends[id]))
			}
			delete(offline, id)
			if e = restart(); e != nil {
				return out, e
			}
			continue
		}
		if item.head {
			seen[id] = true
			if !c.Serving && len(seen) == len(r.build.Chains) && runtimeCanActivate(c) {
				if e = sealQueue(); e != nil {
					return out, e
				}
				if e = activate(); e != nil {
					return out, e
				}
				c, e = r.domains.Control(ctx)
				if e != nil {
					return out, e
				}
				if e = restart(); e != nil {
					return out, e
				}
			}
			continue
		}
		head, e := runtimeHead(id, event.Block)
		if e != nil {
			return out, e
		}
		known.put(event.Block)
		switch event.Type {
		case "block":
			var input []indexing.Object
			if item.replay != nil {
				input = item.replay.events
			} else {
				input, e = source.DecodeSourceRealtimeEvent(r.build.Chains[i], r.build.EventCallbacks[i], r.session, q.children[i], event)
				if e != nil {
					return out, e
				}
			}
			if e = epoch.Clients().Prefetch(epoch.Context(), input); e != nil {
				return out, e
			}
			digest, e := runtimeInputsDigest(input)
			if e != nil {
				return out, e
			}
			b := store.ManagedLiveBatch{ID: r.nextID("live-block"), Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, Blocks: []store.ManagedLiveBlock{{Head: head, InputDigest: digest}}}
			a, e := r.domains.RetainBatch(ctx, b)
			if e != nil {
				return out, e
			}
			receipt, e := epoch.Process(epoch.Context(), b, a, input, false)
			if e != nil {
				return out, e
			}
			if event.BlockCallback != nil {
				event.BlockCallback(true)
			}
			epoch.Clients().Clear()
			out.LiveBlocks++
			c, e = r.domains.Control(ctx)
			if e != nil {
				return out, e
			}
			r.observeSyncHead(ctx, i, head)
			if store.ManagedLiveReachedBlock(c, id, r.ends[id]) {
				metrics.ChainSync(ctx).SetSyncPhase(fmt.Sprint(r.build.Chains[i]["name"]), true)
			}
			if r.options.OnCommitted != nil {
				number, _ := uintQuantity(event.Block["number"]) // already checked by runtimeHead
				group := GroupResult{ChainID: id, Checkpoint: head.Checkpoint, BlockRange: [2]float64{float64(number), float64(number)}, Events: len(input)}
				if e = r.notifyCommitted(ctx, []GroupResult{group}, receipt, c, 1, false); e != nil {
					return out, e
				}
			}
			if e = r.liveNotify(ctx, "block", id, head); e != nil {
				return out, e
			}
		case "finalize":
			accepted, err := r.acceptContinuousFinality(epoch.Context(), epoch, i, c, head, known)
			if err != nil {
				if err = retryFetch(err); err != nil {
					return out, err
				}
				continue
			}
			if !accepted {
				continue
			}
			f := store.ManagedLiveFinalize{ID: r.nextID("live-finalize"), Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, ExpectedSafeOrdinal: c.SafeOrdinal, Finalized: map[uint64]store.ManagedLiveHead{id: head}}
			if e = r.persistContinuousFinality(ctx, epoch, q.children[i], i, c, head, f); e != nil {
				return out, e
			}
			a, e := r.domains.RetainFinalize(ctx, f)
			if e != nil {
				return out, e
			}
			if _, e = r.domains.ApplyFinalize(ctx, f, a); e != nil {
				return out, e
			}
			c, e = r.domains.Control(ctx)
			if e != nil {
				return out, e
			}
			if e = r.liveNotify(ctx, "finalize", id, head); e != nil {
				return out, e
			}
		case "reorg":
			r.transitioning.Store(true)
			ready(false)
			out.Ready = false
			if e = sealQueue(); e != nil {
				return out, e
			}
			if c.Serving {
				if e = r.domains.PauseRuntime(ctx, r.nextID("reorg-pause")); e != nil {
					return out, e
				}
			}
			c, e = r.domains.Control(ctx)
			if e != nil {
				return out, e
			}
			if e = r.liveNotify(ctx, "paused", id, head); e != nil {
				return out, e
			}
			orphaned := []store.ManagedLiveHead{}
			cursor, _ := checkpoint.Decode(c.Cursors[id].Checkpoint)
			ancestor, _ := checkpoint.Decode(head.Checkpoint)
			if ancestor.BlockNumber > cursor.BlockNumber {
				head = c.Cursors[id]
			}
			for _, raw := range event.ReorgedBlocks {
				h, e := runtimeHead(id, raw)
				if e != nil {
					return out, e
				}
				cp, _ := checkpoint.Decode(h.Checkpoint)
				a, _ := checkpoint.Decode(head.Checkpoint)
				if cp.BlockNumber > a.BlockNumber && cp.BlockNumber <= cursor.BlockNumber {
					orphaned = append(orphaned, h)
					known.put(raw)
				}
			}
			request := store.ManagedLiveDomainReorg{Reorg: store.ManagedLiveReorg{ID: r.nextID("live-reorg"), Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, Ancestor: head}, Orphaned: orphaned}
			if e = r.coordinateRuntimeReorg(ctx, i, request); e != nil {
				return out, e
			}
			c, e = r.domains.Control(ctx)
			if e != nil {
				return out, e
			}
			r.restoreIndexingTime(ctx, c)
			publishPhases()
			if e = r.liveNotify(ctx, "reorg", id, head); e != nil {
				return out, e
			}
			if e = restart(); e != nil {
				return out, e
			}
		default:
			return out, fmt.Errorf("unsupported actual source realtime event %q", event.Type)
		}
	}
}

// Finalized raw cache and business finality are separate fault domains. Source
// persistence is an idempotent native transaction before the receipt-backed
// business transition; a failed business transition is sealed for replay/reopen.
func (r *RuntimeRunner) persistContinuousFinality(ctx context.Context, epoch *indexing.RuntimeEpoch, child *source.SourceHistoricalChildren, i int, c store.ManagedLiveControl, head store.ManagedLiveHead, request store.ManagedLiveFinalize) error {
	id := runtimeChainID(r.build.Chains[i])
	authenticated, err := r.domains.RuntimeFinalizeHeaders(ctx, request)
	if err != nil {
		return err
	}
	// The native finalize planner is still authoritative when raw cache is off.
	if !runtimeRPCCacheEnabled(r.build.Chains[i]) {
		return nil
	}
	lineage := authenticated[id]
	prior := r.finalized[id]
	if h, ok := c.Finality[id]; ok {
		prior = h
	}
	from, _ := checkpoint.Decode(prior.Checkpoint)
	to, _ := checkpoint.Decode(head.Checkpoint)
	syncer, err := source.NewSourceHistoricalSync(id, epoch.Requester(i), nil, child, r.options.Historical.Acquisition)
	if err != nil {
		return err
	}
	for n := from.BlockNumber + 1; n <= to.BlockNumber; n++ {
		raw, err := rpc.NewActions(epoch.Requester(i)).GetSourceBlockByNumber(epoch.Context(), source.Hex(n), true)
		if err != nil {
			return err
		}
		h, err := runtimeHead(id, raw)
		if err != nil {
			return err
		}
		if expected, ok := lineage[n]; !ok || expected != h {
			return store.ErrManagedLiveBatchConflict
		}
		if n == to.BlockNumber && h != head {
			return store.ErrManagedLiveDeepReorg
		}
		prepared, err := source.PrepareManagedSourceBlock(epoch.Context(), r.build.Chains[i], r.build.EventCallbacks[i], r.session, child, syncer, n, raw)
		if err != nil {
			return err
		}
		if err = r.domains.WithRuntimeSync(epoch.Context(), func(io context.Context, s *store.SourceSyncStore) error {
			_, e := prepared.PersistAndDecodeWithLimit(io, s, r.historicalQueryLimit())
			return e
		}); err != nil {
			return err
		}
	}
	return nil
}

func (r *RuntimeRunner) coordinateRuntimeReorg(ctx context.Context, index int, request store.ManagedLiveDomainReorg) error {
	result, err := r.domains.CoordinateReorg(ctx, request)
	if err != nil {
		var stage *store.ManagedStageError
		if errors.As(err, &stage) && stage.Outcome == "observer" {
			return err
		}
		if resume := r.domains.Resume(ctx); resume != nil {
			return fmt.Errorf("runtime reorg sealed; close/reopen required: %w", errors.Join(err, resume))
		}
		result, err = r.domains.CoordinateReorg(ctx, request)
	}
	if err == nil && result.Outcome == "reorg" && (len(request.Orphaned) != 0 || (result.Reorg != nil && len(result.Reorg.Removed) != 0)) {
		r.observeSyncHead(ctx, index, request.Reorg.Ancestor)
		metrics.ChainSync(ctx).SetSyncPhase(fmt.Sprint(r.build.Chains[index]["name"]), false)
		metrics.ObserveReorg(ctx, fmt.Sprint(r.build.Chains[index]["name"]))
	}
	return err
}
