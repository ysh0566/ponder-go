package historical

import (
	"fmt"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/metrics"
	source "github.com/ysh0566/ponder-go/runtime"
)

// The historical end is capped at opening finality. Persisted business
// checkpoints establish cached time independently of the RPC cache.
func beginChainTime(r *metrics.Registry, name, start, end, recovered string) (*metrics.HistoricalChainTime, error) {
	if r == nil {
		return nil, nil
	}
	first, err := checkpoint.Decode(start)
	if err != nil {
		return nil, err
	}
	last, err := checkpoint.Decode(end)
	if err != nil {
		return nil, err
	}
	var cached uint64
	if recovered != "" {
		resume, err := checkpoint.Decode(recovered)
		if err != nil {
			return nil, err
		}
		cached = resume.BlockTimestamp
	}
	return r.BeginHistoricalChainTime(name, first.BlockTimestamp, last.BlockTimestamp, cached), nil
}

func omnichainTimes(registry *metrics.Registry, chains []source.SourceHistoricalChain, recovered []source.SourceCrashRecoveryCheckpoint) ([]*metrics.HistoricalChainTime, error) {
	if registry == nil {
		return nil, nil
	}
	progress := make([]*source.SourceSyncProgress, len(chains))
	for i, chain := range chains {
		progress[i] = chain.Local.Progress
	}
	start, err := source.GetSourceOmnichainCheckpoint(progress, source.SourceSyncStart)
	if err != nil {
		return nil, err
	}
	end, err := source.GetSourceOmnichainCheckpoint(progress, source.SourceSyncEnd)
	if err != nil {
		return nil, err
	}
	if end == nil {
		return nil, fmt.Errorf("finite Omnichain backfill has no end")
	}
	finalized, err := source.GetSourceOmnichainCheckpoint(progress, source.SourceSyncFinalized)
	if err != nil {
		return nil, err
	}
	cursors := make(map[uint64]string, len(recovered))
	for _, c := range recovered {
		cursors[c.ChainID] = c.Checkpoint
	}
	times := make([]*metrics.HistoricalChainTime, len(chains))
	for i, chain := range chains {
		times[i], err = beginChainTime(registry, fmt.Sprint(chain.Chain["name"]), *start, min(*end, *finalized), cursors[chain.Local.ChainID])
		if err != nil {
			return nil, err
		}
	}
	return times, nil
}

// The authenticated acquisition range covers the safe cursor through the
// opening historical end. On a warm start the first block can be behind
// that range, in the retained business branch.
func runtimeChainTime(registry *metrics.Registry, name string, start, end uint64, first, recovered string, lineage *runtimeLineage) (*metrics.HistoricalChainTime, error) {
	if start >= end {
		return registry.BeginHistoricalChainTime(name, 0, 0, 0), nil
	}
	if first == "" {
		h, err := lineage.head(start)
		if err != nil {
			return nil, err
		}
		first = h.Checkpoint
	}
	h, err := lineage.head(end)
	if err != nil {
		return nil, err
	}
	return beginChainTime(registry, name, first, h.Checkpoint, recovered)
}
