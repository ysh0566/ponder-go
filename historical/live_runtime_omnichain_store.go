package historical

import (
	"context"
	"github.com/ysh0566/ponder-go/filter"
	source "github.com/ysh0566/ponder-go/runtime"
	"github.com/ysh0566/ponder-go/store"
)

// Each operation re-enters the owned sync lane. A transaction-bound source
// store never escapes a callback or remains held across an indexing yield.
type runtimeHistoricalStore struct{ domains *store.ManagedLiveDomains }

func (s runtimeHistoricalStore) GetIntervals(ctx context.Context, filters []filter.Object) (out *store.SourceIntervalMap, err error) {
	err = s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error {
		out, err = b.GetIntervals(io, filters)
		return err
	})
	return
}
func (s runtimeHistoricalStore) GetChildAddresses(ctx context.Context, f filter.Object) (out *store.SourceAddressMap, err error) {
	err = s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error {
		out, err = b.GetChildAddresses(io, f)
		return err
	})
	return
}
func (s runtimeHistoricalStore) GetEventData(ctx context.Context, a store.SourceEventDataArgs) (out store.SourceEventData, err error) {
	err = s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error { out, err = b.GetEventData(io, a); return err })
	return
}
func (s runtimeHistoricalStore) GetSafeCrashRecoveryBlock(ctx context.Context, id uint64, ts int64) (out *store.SourceRecoveryBlock, err error) {
	err = s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error {
		out, err = b.GetSafeCrashRecoveryBlock(io, id, ts)
		return err
	})
	return
}
func (s runtimeHistoricalStore) WithTransaction(ctx context.Context, fn func(*store.SourceSyncStore) error) error {
	return s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error { return b.WithTransaction(io, fn) })
}

// Keep SQL ownership separate from the RPC acquisition between a miss and its write.
func (s runtimeHistoricalStore) GetRPCRawRequestResults(ctx context.Context, chain uint64, requests []any) (out []*string, err error) {
	err = s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error {
		out, err = b.GetRPCRawRequestResults(io, chain, requests)
		return err
	})
	return
}

func (s runtimeHistoricalStore) InsertRPCRawRequestResults(ctx context.Context, chain uint64, rows []store.SourceRPCRawResult) error {
	return s.domains.WithRuntimeSync(ctx, func(io context.Context, b *store.SourceSyncStore) error {
		return b.InsertRPCRawRequestResults(io, chain, rows)
	})
}

func (r *RuntimeRunner) factoryLogCache(chain filter.Object) source.ManagedFactoryLogCache {
	if runtimeRPCCacheEnabled(chain) {
		return runtimeHistoricalStore{r.domains}
	}
	return nil
}
