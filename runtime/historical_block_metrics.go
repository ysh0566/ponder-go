package runtime

import (
	"context"
	"slices"

	"github.com/ysh0566/ponder-go/interval"
	"github.com/ysh0566/ponder-go/metrics"
)

// Atomic workers discover the exact confirmed prefix while reconciling the
// first poll. Keep its pre-scan gaps so a warm start can distinguish reused
// and newly acquired blocks without another RPC or database query.
type atomicHistoricalScan struct {
	registry *metrics.Registry
	chain    string
	start    uint64
	missing  []interval.Interval
	time     *metrics.HistoricalChainTime
	endTime  uint64
}

type atomicBackfillKey struct{}

type atomicBackfillAttempt struct {
	missing     []interval.Interval
	recovered   uint64
	hasRecovery bool
}

type atomicBackfill map[uint64]*atomicBackfillAttempt

func (e *Engine) historicalScan(ctx context.Context, start uint64, missing []interval.Interval) *atomicHistoricalScan {
	registry := metrics.Historical(ctx)
	if registry == nil {
		return nil
	}
	if attempts, ok := ctx.Value(atomicBackfillKey{}).(atomicBackfill); ok {
		if attempts[e.chain.ID] == nil {
			attempts[e.chain.ID] = &atomicBackfillAttempt{}
		}
		attempt := attempts[e.chain.ID]
		// A failed attempt may already have committed a prefix. Its newly
		// acquired heights still belong to this backfill on the next attempt.
		missing = interval.Union(append(attempt.missing, missing...))
		attempt.missing = missing
	} else {
		missing = slices.Clone(missing)
	}
	return &atomicHistoricalScan{registry: registry, chain: e.chain.Name, start: start, missing: missing}
}

func (s *atomicHistoricalScan) empty() {
	if s != nil {
		s.registry.SetHistoricalBlocks(s.chain, 0, 0, 0)
		s.time.Finish()
	}
}

func (s *atomicHistoricalScan) finish(through uint64) {
	if s == nil {
		return
	}
	if through < s.start {
		s.empty()
		return
	}
	total := float64(through - s.start + 1)
	var completed float64
	for _, gap := range s.missing {
		if uint64(gap[0]) > through {
			break
		}
		completed += float64(min(uint64(gap[1]), through) - uint64(gap[0]) + 1)
	}
	s.registry.SetHistoricalBlocks(s.chain, total, total-completed, completed)
	s.time.Finish()
}
