package store

import (
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/schema"
)

// Bootstrap headers may be ahead of already executed blocks on another chain.
// Only committed block receipts supply the two global journal boundaries.
func validateOrderedCheckpoints(c ManagedLiveControl) error {
	if c.Version != managedLiveOmnichainContinuousVersion {
		if c.OrderedCheckpoint != "" || c.OrderedSafeCheckpoint != "" {
			return ErrManagedLiveBatchConflict
		}
		return nil
	}
	matches := func(key string, ordinal uint64, heads map[uint64]ManagedLiveHead) bool {
		if ordinal == 0 {
			return key == ""
		}
		at, err := checkpoint.Decode(key)
		return err == nil && heads[at.ChainID].Checkpoint == key
	}
	if !matches(c.OrderedCheckpoint, c.Tail, c.Cursors) || !matches(c.OrderedSafeCheckpoint, c.SafeOrdinal, c.SafeHeads) ||
		c.OrderedSafeCheckpoint > c.OrderedCheckpoint || (c.SafeOrdinal == c.Tail && c.OrderedSafeCheckpoint != c.OrderedCheckpoint) {
		return ErrManagedLiveBatchConflict
	}
	return nil
}

func (o ManagedLiveOptions) multiChainOmnichainLive() bool {
	return o.runtimeLiveOmnichain && len(o.Chains) > 1
}

// These finalized modes commit each batch and its safe receipt together.
func (o ManagedLiveOptions) atomicFinality() bool {
	return o.runtimeOmnichain || (o.runtimeIsolated && !o.liveContinuous)
}

// Only the RuntimeRunner constructor enables this separate on-disk format.
// Legacy finite, recovery and live-domain APIs continue to require multichain.
func managedStorageOrdering(opts *ManagedLiveOptions) schema.Ordering {
	if opts != nil && (opts.runtimeOmnichain || opts.runtimeLiveOmnichain) {
		return schema.Omnichain
	}
	if opts != nil && opts.runtimeIsolated {
		return schema.Isolated
	}
	return schema.Multichain
}

func atomicSafeID(version, batch string) string {
	prefix := "omni-safe-"
	if version == managedLiveIsolatedVersion {
		prefix = "isolated-safe-"
	}
	return prefix + managedHash(batch)[:48]
}
