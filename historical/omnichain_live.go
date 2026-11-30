package historical

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/rpc"
	source "github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/store"
)

type omnichainPollChain struct {
	id, through uint64
	final       store.ManagedLiveHead
	next        store.ManagedLiveHead
}

type omnichainObservedHead struct {
	head store.ManagedLiveHead
	ack  func(bool)
}

type omnichainLivePoll struct {
	observed      []omnichainObservedHead
	r             *RuntimeRunner
	chains        []omnichainPollChain
	watermark     string
	selected      store.ManagedLiveHead
	interval      time.Duration
	notifications <-chan struct{}
}

func newOmnichainLivePoll(ctx context.Context, r *RuntimeRunner) *omnichainLivePoll {
	if r.options.Live == nil || r.build.Ordering != "omnichain" || len(r.build.Chains) < 2 {
		return nil
	}
	interval := r.headSchedules[0].interval
	var endpoints []string
	for _, schedule := range r.headSchedules {
		interval = min(interval, schedule.interval)
		if schedule.ws != "" {
			endpoints = append(endpoints, schedule.ws)
		}
	}
	return &omnichainLivePoll{r: r, interval: interval, observed: make([]omnichainObservedHead, len(r.build.Chains)), notifications: source.HeadNotifications(ctx, endpoints...)}
}

func checkOmnichainCursor(ctx context.Context, epoch *indexing.RuntimeEpoch, i int, id uint64, cursor store.ManagedLiveHead) error {
	at, _ := checkpoint.Decode(cursor.Checkpoint)
	canonical, err := boundedHeaderAt(ctx, epoch.Requester(i), id, at.BlockNumber)
	if err != nil {
		return err
	}
	if canonical != cursor {
		return &runtimeBoundedFork{i, canonical}
	}
	return nil
}

// Sample every participating chain before releasing any blocks. A chain with
// an irreversible finite end still supplies candidates but no longer limits peers.
func (p *omnichainLivePoll) sample(ctx context.Context, epoch *indexing.RuntimeEpoch, c store.ManagedLiveControl) error {
	r := p.r
	chains := make([]omnichainPollChain, len(r.build.Chains))
	limit := checkpoint.MaxString
	for i, chain := range r.build.Chains {
		id := runtimeChainID(chain)
		req := epoch.Requester(i)
		raw, err := rpc.NewActions(req).GetSourceBlockByNumber(ctx, "latest", false)
		if err != nil {
			return &runtimeLiveFetchError{id, err}
		}
		latest, err := runtimeHead(id, raw)
		if err != nil {
			return err
		}
		at, _ := checkpoint.Decode(latest.Checkpoint)
		// Keep the original receipt time while a tip waits for another chain.
		if p.observed[i].head != latest {
			sample := omnichainObservedHead{head: latest}
			if at.BlockNumber <= r.ends[id] && !store.ManagedLiveReachedBlock(c, id, at.BlockNumber) && latest.Checkpoint > c.ReplayTargets[id] {
				sample.ack = metrics.StartRealtimeBlock(ctx, fmt.Sprint(chain["name"]), at.BlockTimestamp)
			}
			p.observed[i] = sample
		}
		cursor := c.Cursors[id]
		position, _ := checkpoint.Decode(cursor.Checkpoint)
		if at.BlockNumber < position.BlockNumber {
			return &runtimeLiveFetchError{id, fmt.Errorf("chain %d head is behind its committed cursor", id)}
		}
		if err := checkOmnichainCursor(ctx, epoch, i, id, cursor); err != nil {
			return err
		}
		raw, err = r.finalityAtHead(ctx, i, req.(rpc.AsyncRequester), raw)
		if err != nil {
			return err
		}
		final, err := runtimeHead(id, raw)
		if err != nil {
			return err
		}
		f, _ := checkpoint.Decode(final.Checkpoint)
		if f.BlockNumber > at.BlockNumber || f.BlockTimestamp > at.BlockTimestamp || (f.BlockNumber == at.BlockNumber && final != latest) {
			return fmt.Errorf("chain %d finality conflicts with sampled head", id)
		}
		chains[i] = omnichainPollChain{id: id, through: min(at.BlockNumber, r.ends[id]), final: final}
		if f.BlockNumber < r.ends[id] {
			limit = min(limit, latest.Checkpoint)
		}
	}
	p.chains, p.watermark = chains, limit
	return nil
}

// Peek at one header per chain. Fetch callback data only for the globally
// earliest eligible block. At equal timestamps the full checkpoint breaks ties.
func (p *omnichainLivePoll) next(ctx context.Context, epoch *indexing.RuntimeEpoch, c store.ManagedLiveControl) (map[uint64]uint64, error) {
	if p.chains == nil {
		if err := p.sample(ctx, epoch, c); err != nil {
			return nil, err
		}
	}
	first := -1
	for i := range p.chains {
		chain := &p.chains[i]
		n, err := store.ManagedLiveNextBlock(c, chain.id)
		if err != nil {
			return nil, err
		}
		if n > chain.through {
			continue
		}
		// A not-yet-executed block may have moved before committed peer
		// writes. Confirm it by number before rewinding the shared suffix.
		if chain.next.Hash == "" || chain.next.Checkpoint <= c.OrderedCheckpoint {
			h, err := boundedHeaderAt(ctx, epoch.Requester(i), chain.id, n)
			if err != nil {
				return nil, err
			}
			cursor := c.Cursors[chain.id]
			at, _ := checkpoint.Decode(cursor.Checkpoint)
			if (n == at.BlockNumber && h != cursor) || (n > at.BlockNumber && h.ParentHash != cursor.Hash) {
				return nil, &runtimeBoundedFork{i, h}
			}
			if n > at.BlockNumber && h.Checkpoint <= cursor.Checkpoint {
				return nil, fmt.Errorf("chain %d block %d precedes its parent checkpoint", chain.id, n)
			}
			chain.next = h
		}
		if chain.next.Checkpoint <= c.OrderedCheckpoint {
			return nil, &runtimeBoundedFork{i, chain.next}
		}
		if chain.next.Checkpoint <= p.watermark && (first < 0 || chain.next.Checkpoint < p.chains[first].next.Checkpoint) {
			first = i
		}
	}
	p.selected = store.ManagedLiveHead{}
	if first < 0 {
		return nil, nil
	}
	chain := &p.chains[first]
	p.selected, chain.next = chain.next, store.ManagedLiveHead{}
	point, _ := checkpoint.Decode(p.selected.Checkpoint)
	return map[uint64]uint64{chain.id: point.BlockNumber}, nil
}

// Authenticate the executed part of a sampled final branch. The opening
// lineage already covers historical blocks. Later targets use hash ancestry.
func (p *omnichainLivePoll) finalize(ctx context.Context, epoch *indexing.RuntimeEpoch, c store.ManagedLiveControl, children []*source.SourceHistoricalChildren) (store.ManagedLiveControl, bool, error) {
	// Verify all peers before advancing any finality or announcing readiness.
	for i, chain := range p.chains {
		if err := checkOmnichainCursor(epoch.Context(), epoch, i, chain.id, c.Cursors[chain.id]); err != nil {
			return c, false, err
		}
	}
	all := true
	for i, chain := range p.chains {
		id := chain.id
		final, _ := checkpoint.Decode(chain.final.Checkpoint)
		end := p.r.ends[id]
		all = all && final.BlockNumber >= end && store.ManagedLiveReachedBlock(c, id, end)
		cursor := c.Cursors[id]
		at, _ := checkpoint.Decode(cursor.Checkpoint)
		n := min(final.BlockNumber, at.BlockNumber)
		if !store.ManagedLiveReachedBlock(c, id, n) {
			continue
		}
		prior, _ := checkpoint.Decode(c.LogicalFinality[id])
		if n < prior.BlockNumber || (n == prior.BlockNumber && c.LogicalFinality[id] == checkpoint.MustEncode(checkpoint.Block(prior.BlockTimestamp, id, n, true))) {
			continue
		}
		// The regular historical commit path acknowledges the opening cut.
		opening, _ := checkpoint.Decode(p.r.finalized[id].Checkpoint)
		if n <= opening.BlockNumber && n != min(opening.BlockNumber, end) {
			continue
		}
		h := chain.final
		for level := final.BlockNumber; level > n; level-- {
			raw, err := runtimeHashBlock(epoch.Context(), epoch.Requester(i), id, h.ParentHash)
			if err != nil {
				return c, false, err
			}
			parent, err := runtimeHead(id, raw)
			if err != nil {
				return c, false, err
			}
			point, _ := checkpoint.Decode(parent.Checkpoint)
			child, _ := checkpoint.Decode(h.Checkpoint)
			if point.BlockNumber+1 != level || parent.Hash != h.ParentHash || point.BlockTimestamp > child.BlockTimestamp {
				return c, false, store.ErrManagedLiveDeepReorg
			}
			h = parent
		}
		if n == at.BlockNumber && h != cursor {
			return c, false, &runtimeBoundedFork{i, h}
		}
		f := store.ManagedLiveFinalize{ID: p.r.nextID("live-finalize"), Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, ExpectedSafeOrdinal: c.SafeOrdinal, Finalized: map[uint64]store.ManagedLiveHead{id: h}}
		if err := p.r.persistContinuousFinality(ctx, epoch, children[i], i, c, h, f); err != nil {
			return c, false, err
		}
		a, err := p.r.domains.RetainFinalize(ctx, f)
		if err != nil {
			return c, false, err
		}
		if _, err = p.r.domains.ApplyFinalize(ctx, f, a); err != nil {
			return c, false, err
		}
		c, err = p.r.domains.Control(ctx)
		if err != nil {
			return c, false, err
		}
		if err = p.r.liveNotify(ctx, "finalize", id, h); err != nil {
			return c, false, err
		}
	}
	return c, all, nil
}

func retryOmnichainSource(err error) bool {
	var fetch *runtimeLiveFetchError
	return errors.As(err, &fetch) || rpc.IsTransient(err) || errors.Is(err, source.ErrManagedFactoryAcquisition)
}
