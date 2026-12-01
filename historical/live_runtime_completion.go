package historical

import (
	"context"
	"errors"
	"fmt"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/rpc"
	source "github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
	"iter"
	"sync"
	"time"
)

type runtimeAcquiredBlock struct {
	rangeFirst store.ManagedLiveHead
	index      int
	id         uint64
	head       store.ManagedLiveHead
	raw        indexing.Object
	events     []indexing.Object
	history    bool
}
type runtimeBlockQueue struct {
	cancel context.CancelFunc
	stop   func()
	next   func() (*source.SourceEventBatch, error, bool)
	jobs   sync.WaitGroup
}

func (r *RuntimeRunner) historicalQueryLimit() int {
	querySize, chains := r.options.Historical.QuerySize, len(r.build.Chains)
	if r.build.Ordering == string(schema.Isolated) {
		// Each isolated worker receives a share of the total budget and reads one chain.
		querySize /= chains
		chains = 1
	}
	return source.SourceHistoricalQueryLimit(querySize, chains)
}

func (q *runtimeBlockQueue) close() { q.cancel(); q.stop(); q.jobs.Wait() }
func (r *RuntimeRunner) newBlockQueue(ctx context.Context, epoch *indexing.RuntimeEpoch, c store.ManagedLiveControl, ends map[uint64]uint64, proofs map[uint64]*runtimeLineage, headers map[uint64]indexing.Object, children []*source.SourceHistoricalChildren, syncers []*source.SourceHistoricalSync, realtime []*source.SourceRealtimeSync, expected store.ManagedLiveHead) *runtimeBlockQueue {
	run, cancel := context.WithCancel(ctx)
	q := &runtimeBlockQueue{cancel: cancel}
	generators := make([]source.SourceEventGenerator, len(r.build.Chains))
	for i, chain := range r.build.Chains {
		i, chain := i, chain
		id, _ := uintQuantity(chain["id"])
		number, nextErr := store.ManagedLiveNextBlock(c, id)
		if nextErr != nil {
			number = 9007199254740992
		}
		previous := c.Cursors[id]
		rawPrevious := headers[id]
		generators[i] = source.SourceEventGenerator{Next: func(call context.Context) <-chan source.SourceEventStep {
			out := make(chan source.SourceEventStep, 1)
			if end, enabled := ends[id]; !enabled || number > end {
				out <- source.SourceEventStep{Done: true}
				close(out)
				return out
			}
			n := number
			number++
			work, release, err := r.domains.BeginRuntimeIO(run)
			if err != nil {
				out <- source.SourceEventStep{Err: err}
				close(out)
				return out
			}
			q.jobs.Add(1)
			go func() {
				defer q.jobs.Done()
				defer release()
				defer close(out)
				acquired, err := r.acquireRuntimeBlock(work, epoch, i, n, previous, rawPrevious, proofs, children, syncers, realtime, expected)
				if err != nil {
					out <- source.SourceEventStep{Err: err}
					return
				}
				previous, rawPrevious = acquired.head, acquired.raw
				out <- source.SourceEventStep{Batch: &source.SourceEventBatch{Events: []indexing.Object{{"runtimeBlock": acquired}}, Checkpoint: acquired.head.Checkpoint, BlockRange: [2]float64{float64(n), float64(n)}}}
			}()
			return out
		}}
	}
	q.next, q.stop = iter.Pull2(source.MergeSourceEventsByCompletion(run, generators))
	return q
}
func (r *RuntimeRunner) acquireRuntimeBlock(ctx context.Context, epoch *indexing.RuntimeEpoch, i int, number uint64, previous store.ManagedLiveHead, rawPrevious indexing.Object, proofs map[uint64]*runtimeLineage, children []*source.SourceHistoricalChildren, syncers []*source.SourceHistoricalSync, realtime []*source.SourceRealtimeSync, expected store.ManagedLiveHead) (*runtimeAcquiredBlock, error) {
	chain := r.build.Chains[i]
	id, _ := uintQuantity(chain["id"])
	raw, err := rpc.NewActions(epoch.Requester(i)).GetSourceBlockByNumber(ctx, source.Hex(number), true)
	if err != nil {
		return nil, err
	}
	head, err := runtimeHead(id, raw)
	if err != nil {
		return nil, err
	}
	if actual, _ := uintQuantity(raw["number"]); actual != number {
		return nil, fmt.Errorf("RPC returned a different height for chain %d block %d", id, number)
	}
	previousCP, _ := checkpoint.Decode(previous.Checkpoint)
	sameInitial := r.options.SourceCheckpoints && number == previousCP.BlockNumber && head == previous
	final, _ := checkpoint.Decode(r.finalized[id].Checkpoint)
	if (!sameInitial && head.ParentHash != previous.Hash) || (expected.Hash != "" && expected != head) {
		if number <= final.BlockNumber {
			return nil, store.ErrManagedLiveDeepReorg
		}
		return nil, &runtimeBoundedFork{i, head}
	}
	history := number <= final.BlockNumber
	b := &runtimeAcquiredBlock{index: i, id: id, head: head, raw: raw, history: history}
	if history {
		if number == final.BlockNumber && head != r.finalized[id] {
			return nil, fmt.Errorf("canonical finalized identity changed")
		}
		proven, err := proofs[id].head(number)
		if err != nil {
			return nil, err
		}
		if proven != head {
			return nil, fmt.Errorf("historical block differs from authenticated finalized lineage")
		}
		prepared, err := source.PrepareManagedSourceBlock(ctx, chain, r.build.EventCallbacks[i], r.session, children[i], syncers[i], number, raw)
		if err != nil {
			return nil, err
		}
		if !runtimeRPCCacheEnabled(chain) {
			b.events, err = prepared.DecodeInMemoryContext(ctx)
			return b, err
		}
		err = r.domains.WithRuntimeSync(ctx, func(io context.Context, s *store.SourceSyncStore) error {
			var e error
			b.events, e = prepared.PersistAndDecodeWithLimit(io, s, r.historicalQueryLimit())
			return e
		})
		return b, err
	}
	if realtime[i] == nil {
		filters := []filter.Object{}
		for _, cb := range r.session.Callbacks(r.build.EventCallbacks[i]) {
			filters = append(filters, cb["filter"].(map[string]any))
		}
		window, _ := uintQuantity(chain["reorgWindow"])
		realtime[i], err = source.NewSourceRealtimeSync(epoch.Requester(i), nil, children[i], rawPrevious, filters, source.SourceRealtimeChain{ID: id, Name: fmt.Sprint(chain["name"]), ReorgWindow: window, PollingInterval: 1000}, source.SourceRealtimeOptions{})
		if err != nil {
			return nil, err
		}
	}
	got := false
	events := realtime[i].Sync(ctx, raw, nil)
	if expected.Hash != "" {
		events = realtime[i].SyncManaged(ctx, raw)
	}
	for event, e := range events {
		if e != nil {
			return nil, e
		}
		if event.Type == "finalize" {
			continue
		}
		if event.Type != "block" {
			return nil, fmt.Errorf("unexpected realtime source event %q after checking parent hash", event.Type)
		}
		b.events, e = source.DecodeSourceRealtimeEvent(chain, r.build.EventCallbacks[i], r.session, children[i], event)
		if e != nil {
			return nil, e
		}
		got = true
	}
	if !got {
		return nil, fmt.Errorf("realtime synchronizer did not acquire expected block")
	}
	return b, nil
}

func (r *RuntimeRunner) boundedQueueEnds(control store.ManagedLiveControl, activated bool) (map[uint64]uint64, bool, error) {
	ends := map[uint64]uint64{}
	work := false
	for _, c := range r.build.Chains {
		if r.offlineAtOpen[runtimeChainID(c)] != nil {
			continue
		}
		cp, _ := checkpoint.Decode(control.Cursors[runtimeChainID(c)].Checkpoint)
		end := r.ends[runtimeChainID(c)]
		if !activated {
			if !runtimeHistoricalComplete(control) {
				end = control.HistoryCuts[runtimeChainID(c)]
			} else {
				end = cp.BlockNumber
				if target, ok := control.ReplayTargets[runtimeChainID(c)]; ok {
					t, e := checkpoint.Decode(target)
					if e != nil {
						return nil, false, e
					}
					end = t.BlockNumber
				}
			}
		}
		ends[runtimeChainID(c)] = end
		if !store.ManagedLiveReachedBlock(control, runtimeChainID(c), end) {
			work = true
		}
	}

	return ends, work, nil
}

// RunIndexing allows a managed multichain or omnichain build to use
// runtime.LaunchApplication and its normal HTTP lifecycle.
func (r *RuntimeRunner) RunIndexing(ctx context.Context, ready func(bool)) error {
	_, err := r.RunIndexingWithResult(ctx, ready)
	return err
}

// RunIndexingWithResult preserves the readiness of a partial finalized backfill
// when the application keeps serving after this opening finishes.
func (r *RuntimeRunner) RunIndexingWithResult(ctx context.Context, ready func(bool)) (bool, error) {
	ready(false)
	result, err := r.run(ctx, ready)
	caughtUp := err == nil && result.Ready
	ready(caughtUp)
	return caughtUp, err
}

func (r *RuntimeRunner) Run(ctx context.Context) (RuntimeResult, error) {
	return r.run(ctx, func(bool) {})
}

func (r *RuntimeRunner) run(ctx context.Context, ready func(bool)) (result RuntimeResult, runErr error) {
	r.mu.Lock()
	if r.seeding {
		r.mu.Unlock()
		return result, store.ErrManagedLiveBusy
	}
	if !r.attempted.CompareAndSwap(false, true) {
		r.mu.Unlock()
		return result, fmt.Errorf("runtime owner already attempted; close and reopen")
	}
	if r.closing {
		r.mu.Unlock()
		return result, store.ErrManagedLiveClosed
	}
	run, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	r.runDone = make(chan struct{})
	r.active.Store(true)
	r.mu.Unlock()
	var epoch *indexing.RuntimeEpoch
	var queue *runtimeBlockQueue
	proofs := make(map[uint64]*runtimeLineage)
	defer func() {
		if runErr != nil {
			r.failed.Store(true)
			result.Ready = false
			result.Completed = false
		}
		if queue != nil {
			queue.close()
		}
		for _, lineage := range proofs {
			if err := lineage.close(); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}
		if epoch != nil {
			runErr = errors.Join(runErr, epoch.Abort(context.Background()))
		}
		if runErr != nil {
			r.failed.Store(true)
			result.Ready = false
			result.Completed = false
			if control, e := r.domains.Control(context.Background()); e == nil && control.Serving {
				runErr = errors.Join(runErr, r.domains.PauseRuntime(context.Background(), r.nextID("error-pause")))
			}
		}
		cancel()
		r.mu.Lock()
		r.active.Store(false)
		close(r.runDone)
		r.mu.Unlock()
	}()
	var control store.ManagedLiveControl
	var recoveredStarts map[uint64]string
	var err error
	measurements := metrics.Historical(run)
	if measurements != nil && !r.finalizedOmnichain() {
		control, recoveredStarts, err = r.domains.RuntimeBackfillControl(run)
	} else {
		control, err = r.domains.Control(run)
	}
	if err != nil {
		return result, err
	}
	result.Recovered = control.Recoveries > 0
	epoch, err = r.newEpoch(run, nil)
	if err != nil {
		return result, err
	}
	headers := map[uint64]indexing.Object{}
	children := make([]*source.SourceHistoricalChildren, len(r.build.Chains))
	syncers := make([]*source.SourceHistoricalSync, len(children))
	realtime := make([]*source.SourceRealtimeSync, len(children))
	// Report the affected chain when restoring a factory prefix fails.
	makeSources := func() (int, error) {
		for i, c := range r.build.Chains {
			id, _ := uintQuantity(c["id"])
			if r.offlineAtOpen[id] != nil {
				continue
			}
			filters := []filter.Object{}
			for _, cb := range r.session.Callbacks(r.build.EventCallbacks[i]) {
				filters = append(filters, cb["filter"].(map[string]any))
			}
			var child *source.SourceHistoricalChildren
			if runtimeRPCCacheEnabled(c) && !r.options.FactorySources {
				if err := r.domains.WithRuntimeSync(epoch.Context(), func(io context.Context, s *store.SourceSyncStore) error {
					var e error
					child, e = source.GetSourceChildAddresses(io, true, filters, s)
					return e
				}); err != nil {
					return -1, err
				}
			} else {
				var e error
				child, e = source.GetSourceChildAddresses(epoch.Context(), false, filters, nil)
				if e != nil {
					return -1, e
				}
			}
			if r.options.FactorySources {
				if cursor, exists := control.Cursors[id]; exists {
					raw, e := runtimeHashBlock(epoch.Context(), epoch.Requester(i), id, cursor.Hash)
					if e != nil {
						return i, e
					}
					actual, e := runtimeHead(id, raw)
					if e != nil || actual != cursor {
						return i, fmt.Errorf("factory prefix root differs from durable cursor: %w", e)
					}
					cp, e := checkpoint.Decode(cursor.Checkpoint)
					if e != nil {
						return i, e
					}
					scan := true
					if !store.ManagedLiveReachedBlock(control, id, cp.BlockNumber) {
						if cp.BlockNumber == 0 {
							scan = false
						} else {
							expectedParent := raw["parentHash"]
							beforeTime, _ := uintQuantity(raw["timestamp"])
							raw, e = runtimeHashBlock(epoch.Context(), epoch.Requester(i), id, raw["parentHash"].(string))
							if e == nil {
								pn, pe := uintQuantity(raw["number"])
								pt, te := uintQuantity(raw["timestamp"])
								if pe != nil || te != nil || raw["hash"] != expectedParent || pn+1 != cp.BlockNumber || pt > beforeTime {
									return i, fmt.Errorf("factory Down prefix parent differs")
								}
							}
							if e != nil {
								return i, e
							}
						}
					}
					if scan {
						_, e = source.RestoreManagedFactoryBranchWithCache(epoch.Context(), epoch.Requester(i), child, raw, nil, filters, source.SourceRealtimeChain{ID: id, Name: fmt.Sprint(c["name"])}, r.factoryLogCache(c))
						if e != nil {
							return i, e
						}
					}
				}
			}
			children[i] = child
			var e error
			var logReader source.SourceIntervalReader
			if runtimeRPCCacheEnabled(c) {
				logReader = runtimeHistoricalStore{r.domains}
			}
			syncers[i], e = source.NewManagedHistoricalBlockSync(epoch.Context(), id, epoch.Requester(i), child, r.options.Historical.Acquisition, filters, logReader)
			if e != nil {
				return -1, e
			}
			realtime[i] = nil
		}
		return -1, nil
	}
	// The finalized Omnichain coordinator owns its historical child map. Its
	// uncached generator scans the factory interval from the configured start,
	// even when the business events resume at a later crash checkpoint.
	if !r.finalizedOmnichain() {
		if _, err = makeSources(); err != nil {
			return result, err
		}
	}
	window, isolatedWindows := r.startBackfillWindows(run)
	openingControl := control
	chainTimes := make(map[uint64]*metrics.HistoricalChainTime)
	control, err = r.bootstrapRuntime(run, epoch, control)
	if err != nil {
		return result, err
	}

	for i, c := range r.build.Chains {
		id, _ := uintQuantity(c["id"])
		if r.offlineAtOpen[id] != nil {
			continue
		}
		cursor := control.Cursors[id]
		n, e := checkpoint.Decode(cursor.Checkpoint)
		if e != nil {
			return result, e
		}
		raw, e := rpc.NewActions(epoch.Requester(i)).GetSourceBlockByNumber(epoch.Context(), source.Hex(n.BlockNumber), true)
		if e != nil {
			return result, e
		}
		h, e := runtimeHead(id, raw)
		if e != nil || h != cursor {
			return result, fmt.Errorf("safe restart header differs from canonical RPC: %w", e)
		}
		headers[id] = raw
		if store.ManagedLiveReachedBlock(control, id, n.BlockNumber) {
			metrics.ChainSync(run).SetSyncBlock(fmt.Sprint(c["name"]), n.BlockNumber, n.BlockTimestamp)
		}
		final, e := checkpoint.Decode(r.finalized[id].Checkpoint)
		if e != nil {
			return result, e
		}
		high := final.BlockNumber
		if !r.sparseChains[id] {
			high = min(high, r.ends[id])
		}
		lineage, e := newRuntimeLineage(id, high, r.logScanLineageStart(id, n.BlockNumber))
		if e != nil {
			return result, e
		}
		proofs[id] = lineage
		e = r.walkFinalizedLineage(epoch.Context(), epoch.Requester(i), id, cursor, func(number uint64, head store.ManagedLiveHead) error {
			if number <= high {
				return lineage.append(number, head)
			}
			return nil
		})
		if e != nil {
			return result, e
		}
		if e = lineage.finish(); e != nil {
			return result, e
		}
		if !r.finalizedOmnichain() && measurements != nil {
			start, end := r.starts[id], min(control.HistoryCuts[id], r.ends[id])
			total, reused := float64(0), float64(0)
			if start <= end {
				total = float64(end - start + 1)
				next, e := store.ManagedLiveNextBlock(control, id)
				if e != nil {
					return result, e
				}
				if next > start {
					reused = min(total, float64(next-start))
				}
			}
			name := fmt.Sprint(c["name"])
			measurements.SetHistoricalBlocks(name, total, reused, 0)
			chainTimes[id], err = runtimeChainTime(measurements, name, start, end, recoveredStarts[id], store.ManagedLiveCursorCheckpoint(openingControl, id), lineage)
			if err != nil {
				return result, err
			}
			if store.ManagedLiveReachedBlock(control, id, end) {
				chainTimes[id].Finish()
				delete(chainTimes, id)
			}
		}
		if isolatedWindows[id] != nil && store.ManagedLiveReachedBlock(control, id, control.HistoryCuts[id]) {
			isolatedWindows[id].Finish()
		}
	}
	r.restoreIndexingTime(run, control)
	if r.finalizedOmnichain() {
		owned := epoch
		epoch = nil
		return r.runOmnichainFinalized(run, owned, control, proofs, result, window, len(openingControl.Cursors) > 0)
	}
	activated := false
	ordered := newOmnichainLivePoll(run, r)
	boundedDefault := r.options.Live == nil && r.build.Ordering == "multichain"
	var fork *runtimeBoundedFork
	var fetchFailure error

	rebuildSources := func() error {
		factoryIndex, err := makeSources()
		fetchFailure = nil
		if err == nil || ordered == nil {
			return err
		}
		if factoryIndex >= 0 {
			// The node may have discarded the old factory branch since the
			// previous poll. Rewind only after confirming a different canonical
			// header at the durable cursor's height.
			id := runtimeChainID(r.build.Chains[factoryIndex])
			cursor := control.Cursors[id]
			var competing *runtimeBoundedFork
			probeErr := checkOmnichainCursor(epoch.Context(), epoch, factoryIndex, id, cursor)
			if errors.As(probeErr, &competing) && competing.head.Hash != cursor.Hash {
				fork = competing
				return nil
			}
			if retryOmnichainSource(probeErr) {
				fetchFailure = probeErr
				return nil
			}
		}
		if retryOmnichainSource(err) {
			fetchFailure = err
			return nil
		}
		return err
	}
	for {
		if err = run.Err(); err != nil {
			return result, err
		}
		if queue == nil {
			if window != nil && runtimeHistoricalComplete(control) {
				window.Finish()
				window = nil
			}
			if ordered == nil && r.options.Live != nil && historicalCompleteExcept(control, r.offlineAtOpen) {
				owned := epoch
				epoch = nil
				return r.runContinuous(run, owned, control, headers, result, ready)
			}

			if fetchFailure != nil {
				r.transitioning.Store(true)
				ready(false)
				result.Ready, activated = false, false
				learned, e := epoch.Seal(run)
				if e != nil {
					return result, e
				}
				epoch = nil
				if control.Serving {
					if e = r.domains.PauseRuntime(run, r.nextID("fetch-pause")); e != nil {
						return result, e
					}
				}
				control, e = r.domains.Control(run)
				if e != nil {
					return result, e
				}
				if e = r.liveNotify(run, "fetch-retry", 0, store.ManagedLiveHead{}); e != nil {
					return result, e
				}
				if e = r.liveWait(run, r.options.Live.RetryInterval, nil); e != nil {
					return result, e
				}
				epoch, e = r.newEpoch(run, learned)
				if e != nil {
					return result, e
				}
				ordered.chains = nil
				if e = rebuildSources(); e != nil {
					return result, e
				}
				continue
			}
			var orderedEnds map[uint64]uint64
			var finished bool
			if ordered != nil && fork == nil {
				orderedEnds, err = ordered.next(epoch.Context(), epoch, control)
				if err == nil && len(orderedEnds) == 0 {
					control, finished, err = ordered.finalize(run, epoch, control, children)
				}
				if err != nil && !errors.As(err, &fork) {
					if !retryOmnichainSource(err) {
						return result, err
					}
					fetchFailure = err
					continue
				}
			}
			if boundedDefault && fork == nil {
				e := r.checkBoundedTips(epoch.Context(), epoch, control)
				if e != nil && !errors.As(e, &fork) {
					return result, e
				}
			}
			if fork != nil {
				r.transitioning.Store(true)
				ready(false)
				result.Ready = false
				request, e := r.boundedReorgBranch(epoch.Context(), epoch, control, fork)
				if e != nil {
					if ordered != nil && retryOmnichainSource(e) {
						fetchFailure = e
						fork = nil
						continue
					}
					return result, e
				}
				learned, e := epoch.Seal(run)
				if e != nil {
					return result, e
				}
				epoch = nil
				rewind := runtimeReorgHasWrites(control, request)
				control, e = r.applyBoundedReorg(run, fork.index, control, request)
				if e != nil {
					return result, e
				}
				for id, cursor := range control.Cursors {
					headers[id] = runtimeCursorHeader(cursor)
				}
				epoch, e = r.newEpoch(run, learned)
				if e != nil {
					return result, e
				}
				if ordered != nil {
					ordered.chains = nil
					if rewind {
						if e = r.liveNotify(run, "reorg", runtimeChainID(r.build.Chains[fork.index]), request.Reorg.Ancestor); e != nil {
							return result, e
						}
					}
				}
				fork, activated = nil, false
				if e = rebuildSources(); e != nil {
					return result, e
				}
				continue
			}
			if !activated && len(r.offlineAtOpen) == 0 && runtimeCanActivate(control) && (ordered == nil || len(orderedEnds) == 0) {
				learned, e := epoch.Seal(run)
				if e != nil {
					return result, e
				}
				epoch = nil
				if e = r.domains.ActivateRuntime(run, r.nextID("activate"), control.Cursors); e != nil {
					return result, e
				}
				result.Ready, e = r.domains.Ready(run)
				if e != nil || !result.Ready {
					return result, errors.Join(fmt.Errorf("runtime activation failed"), e)
				}
				r.transitioning.Store(false)
				ready(true)
				if r.options.OnActivated != nil {
					if e = r.options.OnActivated(context.WithValue(run, runtimeRunnerCallbackKey{}, r)); e != nil {
						return result, e
					}
				}
				if ordered != nil {
					if e = r.liveNotify(run, "ready", 0, store.ManagedLiveHead{}); e != nil {
						return result, e
					}
				}
				activated = true
				epoch, e = r.newEpoch(run, learned)
				if e != nil {
					return result, e
				}
				control, e = r.domains.Control(run)
				if e != nil {
					return result, e
				}
				if e = rebuildSources(); e != nil {
					return result, e
				}
				if fork != nil || fetchFailure != nil {
					continue
				}
			}
			ends := orderedEnds
			work := len(ends) != 0
			if ordered == nil {
				ends, work, err = r.boundedQueueEnds(control, activated)
				if err != nil {
					return result, err
				}
			} else if !work && !finished {
				ordered.chains = nil
				if e := r.liveWait(run, ordered.interval, ordered.notifications); e != nil {
					return result, e
				}
				continue
			}
			if !work {
				if !activated {
					return result, fmt.Errorf("bounded range ended before replay/activation completed")
				}
				_, e := epoch.Seal(run)
				if e != nil {
					return result, e
				}
				epoch = nil
				for _, chain := range r.build.Chains {
					metrics.ChainSync(run).SetSyncPhase(fmt.Sprint(chain["name"]), true)
				}
				result.Completed = true
				return result, nil
			}
			var expected store.ManagedLiveHead
			if ordered != nil {
				expected = ordered.selected
			}
			queue = r.newBlockQueue(epoch.Context(), epoch, control, ends, proofs, headers, children, syncers, realtime, expected)
		}
		extractStart := time.Now()
		batch, e, ok := queue.next()
		received := time.Now()
		if (boundedDefault || ordered != nil) && e != nil && errors.As(e, &fork) {
			r.transitioning.Store(true)
			queue.close()
			queue = nil
			continue
		}
		if e != nil {
			if ordered != nil && retryOmnichainSource(e) {
				queue.close()
				queue = nil
				fetchFailure = e
				continue
			}
			return result, e
		}
		if !ok {
			queue.close()
			queue = nil
			continue
		}
		if len(batch.Events) != 1 {
			return result, fmt.Errorf("invalid runtime source envelope")
		}
		block, ok := batch.Events[0]["runtimeBlock"].(*runtimeAcquiredBlock)
		if !ok {
			return result, fmt.Errorf("invalid runtime acquired block")
		}
		i, id := block.index, block.id
		input := block.events
		prefetch := epoch.Clients().Prefetch
		if block.history {
			prefetch = epoch.PrefetchHistorical
		}
		if e = prefetch(epoch.Context(), input); e != nil {
			return result, e
		}
		var receipt store.ManagedLiveBatchResult
		attempts := 0
		for {
			digest, e := runtimeInputsDigest(input)
			if e != nil {
				return result, e
			}
			b := store.ManagedLiveBatch{ID: r.nextID("block"), Generation: control.Generation, ExpectedLastOperation: control.LastOperation, ExpectedTail: control.Tail, Blocks: []store.ManagedLiveBlock{{Head: block.head, InputDigest: digest}}}
			a, e := r.domains.RetainBatch(run, b)
			if e != nil {
				return result, e
			}
			apply := func() error {
				attempts++
				var err error
				receipt, err = epoch.Process(epoch.Context(), b, a, input, block.history)
				return err
			}
			if block.history {
				e = r.retryHistorical(epoch.Context(), apply)
			} else {
				e = apply()
			}
			var invalid *indexing.InvalidEventAccessError
			if e == nil {
				break
			}
			if !block.history || !errors.As(e, &invalid) {
				return result, e
			}
			if runtimeRPCCacheEnabled(r.build.Chains[i]) {
				e = r.domains.WithRuntimeSync(epoch.Context(), func(io context.Context, s *store.SourceSyncStore) error {
					var e error
					chains := []source.SourceHistoricalChain{{Chain: r.build.Chains[i], Local: source.SourceLocalHistoricalOptions{ChainID: id, EventCallbacks: r.build.EventCallbacks[i], Children: children[i], FilterSession: r.session}}}
					input, e = source.RefetchHistoricalSourceEvents(io, chains, input, s, nil)
					return e
				})
			} else {
				var prepared *source.PreparedManagedSourceBlock
				number, _ := uintQuantity(block.raw["number"])
				prepared, e = source.PrepareManagedSourceBlock(epoch.Context(), r.build.Chains[i], r.build.EventCallbacks[i], r.session, children[i], syncers[i], number, block.raw)
				if e == nil {
					input, e = prepared.DecodeInMemoryContext(epoch.Context())
				}
			}
			if e != nil {
				return result, e
			}
			result.Refetches++
		}
		if ordered != nil && !block.history {
			observed := &ordered.observed[i]
			if observed.head == block.head && observed.ack != nil {
				observed.ack(true)
				observed.ack = nil
			}
		}
		headers[id] = block.raw
		control, e = r.domains.Control(run)
		if e != nil {
			return result, e
		}
		r.observeSyncHead(run, i, block.head)
		cp, _ := checkpoint.Decode(block.head.Checkpoint)
		if block.history {
			result.HistoricalBlocks++
			if timing := chainTimes[id]; timing != nil {
				if cp.BlockNumber == control.HistoryCuts[id] {
					timing.Finish()
					delete(chainTimes, id)
				} else {
					timing.Commit(cp.BlockTimestamp)
				}
			}
			metrics.Historical(run).AddHistoricalBlocks(fmt.Sprint(r.build.Chains[i]["name"]), 1)
			if isolatedWindows[id] != nil && store.ManagedLiveReachedBlock(control, id, control.HistoryCuts[id]) {
				isolatedWindows[id].Finish()
			}
			if store.ManagedLiveReachedBlock(control, id, r.ends[id]) {
				metrics.ChainSync(run).SetSyncPhase(fmt.Sprint(r.build.Chains[i]["name"]), true)
			}
		} else {
			result.LiveBlocks++
			metrics.ChainSync(run).SetSyncPhase(fmt.Sprint(r.build.Chains[i]["name"]), false)
		}
		epoch.Clients().Clear()
		if r.options.OnCommitted != nil || (block.history && r.options.Historical.OnCommitted != nil) {
			group := GroupResult{ChainID: id, Events: len(input), Checkpoint: batch.Checkpoint, BlockRange: batch.BlockRange}
			if e := r.notifyCommitted(run, []GroupResult{group}, receipt, control, attempts, block.history); e != nil {
				return result, e
			}
		}
		if r.options.SourceCheckpoints && r.options.Live != nil {
			// Observe the real business receipt before finality. This is also a
			// cancellable boundary for a crash between execution and safe pruning.
			if e = r.liveNotify(run, "source-block", id, block.head); e != nil {
				return result, e
			}
		}
		if ordered != nil && !block.history {
			if e = r.liveNotify(run, "block", id, block.head); e != nil {
				return result, e
			}
		}
		final, _ := checkpoint.Decode(r.finalized[id].Checkpoint)
		if (r.build.Ordering != string(schema.Isolated) || r.options.Live != nil) && block.history && cp.BlockNumber == min(final.BlockNumber, r.ends[id]) {
			f := store.ManagedLiveFinalize{ID: r.nextID("finalize"), Generation: control.Generation, ExpectedLastOperation: control.LastOperation, ExpectedTail: control.Tail, ExpectedSafeOrdinal: control.SafeOrdinal, Finalized: map[uint64]store.ManagedLiveHead{id: block.head}}
			a, e := r.domains.RetainFinalize(run, f)
			if e != nil {
				return result, e
			}
			finalize := metrics.Historical(run).StartTransform("finalize")
			if _, e = r.domains.ApplyFinalize(run, f, a); e != nil {
				return result, e
			}
			finalize()
			control, e = r.domains.Control(run)
			if e != nil {
				return result, e
			}
		}
		if block.history {
			metrics.Historical(run).ObserveHistoricalGroup(received.Sub(extractStart), time.Since(received))
		}
	}
}

// An Omnichain transaction can commit a group for each participating chain.
// Deliver all groups in that transaction before stopping on observer errors.
func (r *RuntimeRunner) notifyCommitted(ctx context.Context, groups []GroupResult, receipt store.ManagedLiveBatchResult, control store.ManagedLiveControl, attempts int, historical bool) error {
	if !receipt.Applied {
		return nil
	}
	ctx = context.WithValue(ctx, runtimeRunnerCallbackKey{}, r)
	var errs []error
	for _, group := range groups {
		group.Applied = receipt.Applied
		group.Reconciled = receipt.Reconciled
		group.Attempts = attempts
		if observe := r.options.Historical.OnCommitted; historical && observe != nil {
			if err := observe(ctx, group); err != nil {
				errs = append(errs, err)
			}
		}
		if observe := r.options.OnCommitted; observe != nil {
			safe := control.LogicalSafe[group.ChainID]
			if safe == "" {
				// Block-only deployments populate SafeAnchors on the first
				// prune. Their baseline always precedes the first indexed block.
				safe = control.SafeAnchors[group.ChainID]
			}
			commit := RuntimeCommit{
				GroupResult: group,
				OperationID: receipt.OperationID,
				Head:        control.Cursors[group.ChainID],
				Historical:  historical,
				Safe:        safe != "" && group.Checkpoint <= safe,
			}
			if err := observe(ctx, commit); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// The physical header remains valid for source checkpoints inside a block.
// Ordered chains share one historical phase. A cold Isolated peer which
// joins directly in realtime has no historical phase on this opening.
func (r *RuntimeRunner) startBackfillWindows(ctx context.Context) (*metrics.BackfillWindow, map[uint64]*metrics.BackfillWindow) {
	registry := metrics.Historical(ctx)
	if registry == nil {
		return nil, nil
	}
	if r.build.Ordering == string(schema.Isolated) {
		windows := make(map[uint64]*metrics.BackfillWindow, len(r.build.Chains))
		for _, chain := range r.build.Chains {
			id := runtimeChainID(chain)
			if r.offlineAtOpen[id] != nil {
				continue
			}
			window := registry.NewBackfillWindow(fmt.Sprint(chain["name"]))
			window.Start()
			windows[id] = window
		}
		return nil, windows
	}
	names := make([]string, 0, len(r.build.Chains))
	for _, chain := range r.build.Chains {
		names = append(names, fmt.Sprint(chain["name"]))
	}
	window := registry.NewBackfillWindow(names...)
	window.Start()
	return window, nil
}

func (r *RuntimeRunner) observeSyncHead(ctx context.Context, index int, head store.ManagedLiveHead) {
	if registry := metrics.ChainSync(ctx); registry != nil {
		if cp, err := checkpoint.Decode(head.Checkpoint); err == nil {
			registry.SetSyncBlock(fmt.Sprint(r.build.Chains[index]["name"]), cp.BlockNumber, cp.BlockTimestamp)
			if !r.finalizedOmnichain() && cp != checkpoint.Block(cp.BlockTimestamp, cp.ChainID, cp.BlockNumber, false) {
				r.indexingTime.Commit(registry, cp.ChainID, cp.BlockTimestamp)
			}
		}
	}
}

func (r *RuntimeRunner) restoreIndexingTime(ctx context.Context, control store.ManagedLiveControl) {
	r.indexingTime.Restore(metrics.ChainSync(ctx), func(id uint64) (uint64, bool) {
		if r.offlineAtOpen[id] != nil {
			return 0, false
		}
		return indexedCursorTime(id, store.ManagedLiveCursorCheckpoint(control, id))
	})
}

func indexedCursorTime(id uint64, cursor string) (uint64, bool) {
	cp, err := checkpoint.Decode(cursor)
	return cp.BlockTimestamp, err == nil && cp.ChainID == id && cp != checkpoint.Block(cp.BlockTimestamp, id, cp.BlockNumber, false)
}

func runtimeChainID(c indexing.Object) uint64 { id, _ := uintQuantity(c["id"]); return id }
