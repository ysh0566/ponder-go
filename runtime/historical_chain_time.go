package runtime

import (
	"context"
	"fmt"
	"math"

	"github.com/ysh0566/ponder-go/checkpoint"
)

// Reconciliation has already validated the stored branch. Reuse its timestamps
// on restart, even when the node no longer serves the indexed prefix.
func (e *Engine) historicalTimestamp(ctx context.Context, height uint64, head Block) (uint64, error) {
	if head.Number == Hex(height) {
		return Number(head.Timestamp)
	}
	if e.staged == nil {
		if ts, ok, err := e.Store.SyncedBlockTime(ctx, e.chain.ID, height); ok || err != nil {
			return ts, err
		}
	} else if height == e.staged.historyEnd {
		return e.staged.historyEndTime, nil
	}
	b, err := e.block(ctx, Hex(height))
	if err != nil {
		return 0, err
	}
	n, err := Number(b.Number)
	if err != nil || n != height || b.Hash == "" {
		return 0, fmt.Errorf("invalid historical boundary at height %d on chain %s", height, e.chain.Name)
	}
	return Number(b.Timestamp)
}

// Search only between source boundaries. A fresh archive scan can begin well
// after genesis, and a finite end may already be behind the finality cutoff.
func (s *atomicHistoricalScan) planChainTime(ctx context.Context, e *Engine, latest Block, through uint64) error {
	if s == nil {
		return nil
	}
	if e.staged != nil {
		through = min(through, e.staged.historyEnd)
	}
	if s.start >= through {
		_, err := s.beginChainTime(ctx, e, 0, 0)
		return err
	}
	start, err := e.historicalTimestamp(ctx, s.start, latest)
	if err != nil {
		return err
	}
	cutoff, err := e.finalityCutoff(latest)
	if err != nil {
		return err
	}
	end := start
	if e.staged != nil || start < cutoff {
		end, err = e.historicalTimestamp(ctx, through, latest)
		if err != nil {
			return err
		}
		if e.staged == nil && end > cutoff {
			low, high := s.start, through
			end = start
			for high-low > 1 {
				mid := low + (high-low)/2
				ts, err := e.historicalTimestamp(ctx, mid, latest)
				if err != nil {
					return err
				}
				if ts <= cutoff {
					low, end = mid, ts
				} else {
					high = mid
				}
			}
		}
	}
	_, err = s.beginChainTime(ctx, e, start, end)
	return err
}

// Capture business progress after every participating chain has reconciled.
// On retry, newly committed work belongs to this run, while a rewind can
// lower the recoverable baseline.
func (s *atomicHistoricalScan) beginChainTime(ctx context.Context, e *Engine, start, end uint64) (uint64, error) {
	getCursor := e.Store.ChainProgress
	if e.staged != nil {
		getCursor = e.staged.db.Actions().RuntimeCheckpoint
	}
	cursor, err := getCursor(ctx, e.chain.ID)
	if err != nil {
		return 0, err
	}
	var current uint64
	if cursor != "" {
		cp, err := checkpoint.Decode(cursor)
		if err != nil {
			return 0, err
		}
		current = cp.BlockTimestamp
	}
	base := current
	if attempts, ok := ctx.Value(atomicBackfillKey{}).(atomicBackfill); ok {
		attempt := attempts[e.chain.ID]
		if attempt.hasRecovery {
			base = min(base, attempt.recovered)
		}
		attempt.recovered, attempt.hasRecovery = base, true
	}
	s.endTime = end
	s.time = s.registry.BeginHistoricalChainTime(s.chain, start, end, base)
	if current > base {
		resumed := min(current, end)
		s.time.Commit(resumed)
		return resumed, nil
	}
	return 0, nil
}

func (s *atomicHistoricalScan) commitChainTime(b Block) {
	if s != nil && s.time != nil {
		// Engine.process validated the timestamp before committing the block.
		timestamp, _ := Number(b.Timestamp)
		if timestamp <= s.endTime {
			s.time.Commit(timestamp)
		}
	}
}

// A completed short chain still limits opening historical finality. For
// event delivery the coordinator can subsequently admit a finalized tail.
func planOmnichainTime(ctx context.Context, chains []orderedChain) error {
	start, end, finalized := uint64(math.MaxUint64), uint64(0), uint64(math.MaxUint64)
	for _, c := range chains {
		if c.scan == nil {
			return nil
		}
		finalized = min(finalized, c.finalTimestamp)
		if c.start <= c.finalHeight {
			ts, err := c.engine.historicalTimestamp(ctx, c.start, c.latest)
			if err != nil {
				return err
			}
			start = min(start, ts)
		}
		if !c.endFinalized {
			end = math.MaxUint64
		} else if end != math.MaxUint64 {
			ts, err := c.engine.historicalTimestamp(ctx, *c.engine.endBlock, c.latest)
			if err != nil {
				return err
			}
			end = max(end, ts)
		}
	}
	var resumed uint64
	for _, c := range chains {
		ts, err := c.scan.beginChainTime(ctx, c.engine, start, min(end, finalized))
		if err != nil {
			return err
		}
		resumed = max(resumed, ts)
	}
	// A commit on any chain advances the same ordered stream for every label.
	// Only work done since this run opened contributes after a retry.
	if resumed != 0 {
		for _, c := range chains {
			c.scan.time.Commit(resumed)
		}
	}
	return nil
}
