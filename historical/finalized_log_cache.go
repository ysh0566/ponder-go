package historical

import (
	"context"
	"fmt"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/rpc"
	source "github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/store"
)

type cacheSeedDonorKey struct{}

type finalizedCacheKind uint8

const (
	finalizedLogs finalizedCacheKind = iota
	finalizedTraces
	finalizedRPCResults
	finalizedFactoryDiscovery
)

// SeedFinalizedLogs warms a managed writer's finalized historical static logs
// from an idle managed indexer. Call it for each desired chain before Run. Both deployments
// retain their own business tables, checkpoints and recovery ledgers.
func (r *RuntimeRunner) SeedFinalizedLogs(ctx context.Context, donor *RuntimeRunner, chainID uint64) error {
	return r.seedFinalizedCache(ctx, donor, chainID, finalizedLogs)
}

// SeedFinalizedTraces warms contract CALL and native transfer sources, including
// factory children, before a new managed deployment begins its historical run.
func (r *RuntimeRunner) SeedFinalizedTraces(ctx context.Context, donor *RuntimeRunner, chainID uint64) error {
	return r.seedFinalizedCache(ctx, donor, chainID, finalizedTraces)
}

// SeedFinalizedRPCResults imports block-numbered RPC responses from an idle
// donor before this writer's first Run, including hash-addressed log responses
// warmed during factory branch recovery. The recipient verifies the donor's
// original finalized block on its own node. This also works for block-only jobs.
func (r *RuntimeRunner) SeedFinalizedRPCResults(ctx context.Context, donor *RuntimeRunner, chainID uint64) error {
	return r.seedFinalizedCache(ctx, donor, chainID, finalizedRPCResults)
}

// SeedFinalizedFactoryDiscovery imports verified factory scan prefixes and child
// birth heights for finalized historical acquisition before the first Run.
func (r *RuntimeRunner) SeedFinalizedFactoryDiscovery(ctx context.Context, donor *RuntimeRunner, chainID uint64) error {
	return r.seedFinalizedCache(ctx, donor, chainID, finalizedFactoryDiscovery)
}

func (r *RuntimeRunner) seedFinalizedCache(ctx context.Context, donor *RuntimeRunner, chainID uint64, kind finalizedCacheKind) error {
	if donor == nil || donor == r {
		return fmt.Errorf("a separate managed cache donor is required")
	}
	ctx, finish, err := r.beginCacheSeed(ctx, donor)
	if err != nil {
		return err
	}
	defer finish()
	for i, chain := range r.build.Chains {
		if runtimeChainID(chain) != chainID {
			continue
		}
		verify := func(ctx context.Context, anchor store.ManagedLiveHead) error {
			cp, err := checkpoint.Decode(anchor.Checkpoint)
			if err != nil {
				return err
			}
			r.sequence++
			requests, err := r.options.Requesters(ctx, r.sequence)
			if err != nil {
				return err
			}
			if len(requests) != len(r.build.Chains) || requests[i] == nil {
				return fmt.Errorf("missing cache verification requester on chain %d", chainID)
			}
			block, err := rpc.NewActions(requests[i]).GetSourceBlockByNumber(ctx, source.Hex(cp.BlockNumber), false)
			if err != nil {
				return err
			}
			actual, err := runtimeHead(chainID, block)
			if err != nil {
				return err
			}
			if actual != anchor {
				return fmt.Errorf("chain %d finalized header differs at block %d", chainID, cp.BlockNumber)
			}
			return nil
		}
		if kind == finalizedRPCResults {
			return r.domains.SeedFinalizedRPCResults(ctx, donor.domains, chainID, verify)
		}
		if kind == finalizedFactoryDiscovery {
			var factories []filter.Object
			for _, cb := range r.build.EventCallbacks[i] {
				factories = append(factories, filter.GetFilterFactories(cb["filter"].(filter.Object))...)
			}
			return r.domains.SeedFinalizedFactoryDiscovery(ctx, donor.domains, chainID, factories, verify)
		}
		var filters []filter.Object
		for _, cb := range r.build.EventCallbacks[i] {
			f := cb["filter"].(filter.Object)
			if (kind == finalizedTraces && filter.IsManagedTraceFilter(f)) || (kind == finalizedLogs && f["type"] == "log" && len(filter.GetFilterFactories(f)) == 0) {
				filters = append(filters, f)
			}
		}
		if kind == finalizedTraces {
			if len(filters) == 0 {
				return fmt.Errorf("chain %d has no contract CALL or native transfer sources", chainID)
			}
			return r.domains.SeedFinalizedTraces(ctx, donor.domains, chainID, filters, verify)
		}
		if len(filters) == 0 {
			return fmt.Errorf("chain %d has no static log sources", chainID)
		}
		return r.domains.SeedFinalizedLogs(ctx, donor.domains, chainID, filters, verify)
	}
	return fmt.Errorf("unknown cache chain %d", chainID)
}

// Both owners expose the same cancellable operation to Close. Run can be
// retried after a busy seed, and no lifecycle mutex is held across RPC or SQL.
func (r *RuntimeRunner) beginCacheSeed(ctx context.Context, donor *RuntimeRunner) (context.Context, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !donor.mu.TryLock() {
		return nil, nil, store.ErrManagedLiveBusy
	}
	defer donor.mu.Unlock()
	if r.closing || donor.closing {
		return nil, nil, store.ErrManagedLiveClosed
	}
	if r.seeding || donor.seeding || donor.active.Load() {
		return nil, nil, store.ErrManagedLiveBusy
	}
	if r.attempted.Load() {
		return nil, nil, fmt.Errorf("seed the new deployment before Run")
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	owners := []*RuntimeRunner{r, donor}
	for _, owner := range owners {
		owner.seeding, owner.cancel, owner.runDone = true, cancel, done
	}
	run = context.WithValue(run, runtimeRunnerCallbackKey{}, r)
	run = context.WithValue(run, cacheSeedDonorKey{}, donor)
	return run, func() {
		cancel()
		for _, owner := range owners {
			owner.mu.Lock()
			owner.seeding, owner.cancel = false, nil
			owner.mu.Unlock()
		}
		close(done)
	}, nil
}
