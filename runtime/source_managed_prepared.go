package runtime

import (
	"context"
	"fmt"
	"strings"

	protocol "github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/store"
)

type PreparedManagedSourceBlock struct {
	chain            protocol.Object
	callbacks        []protocol.Object
	session          *filter.Session
	children         *SourceHistoricalChildren
	id, number       uint64
	expected         filter.Object
	data             sourceHistoricalAcquisition
	factories        []store.SourceFactoryChildren
	eventIntervals   []store.SourceFilterInterval
	factoryIntervals []store.SourceFactoryInterval
	useStoredEvents  bool
}

func managedEventInterval(f filter.Object) bool {
	return filter.IsManagedTraceFilter(f) || (f["type"] == "log" && len(filter.GetFilterFactories(f)) == 0)
}

// NewManagedHistoricalBlockSync prepares the per-chain synchronizer used by the
// managed block runner. Load confirmed SQL event and factory coverage once per
// epoch, before concurrent block acquisition.
func NewManagedHistoricalBlockSync(ctx context.Context, chain uint64, requester rpc.Requester, children *SourceHistoricalChildren, options SourceHistoricalOptions, filters []filter.Object, reader SourceIntervalReader) (*SourceHistoricalSync, error) {
	syncer, err := NewSourceHistoricalSync(chain, requester, nil, children, options)
	if err != nil || reader == nil {
		return syncer, err
	}
	// An interval-only reader can still serve static logs. Reusing a discovery
	// interval also requires the registrations observed inside that interval.
	registrations, canReadChildren := reader.(SourceChildReader)
	var sources []filter.Object
	for _, f := range filters {
		hasFactory := len(filter.GetFilterFactories(f)) != 0
		if (!hasFactory && (f["type"] == "log" || filter.IsManagedTraceFilter(f))) || (hasFactory && canReadChildren) {
			sources = append(sources, f)
		}
	}
	if len(sources) == 0 {
		return syncer, nil
	}
	coverage, err := GetSourceCachedIntervals(ctx, true, sources, reader)
	if err != nil {
		return nil, err
	}
	syncer.finalizedEventIntervals = make(map[string][]store.SourceInterval)
	syncer.finalizedFactoryPrefixes = make(map[string]store.SourceInterval)
	syncer.finalizedFactoryBirths = make(map[uint64][]managedFactoryBirth)
	for _, entry := range coverage {
		if _, factory := entry.Key["childAddressLocation"]; factory {
			if err := syncer.loadFinalizedFactory(ctx, entry, registrations); err != nil {
				return nil, err
			}
		} else if managedEventInterval(entry.Key) {
			for _, part := range entry.Values {
				syncer.finalizedEventIntervals[filter.EncodeFragment(part.Fragment)] = part.Intervals
			}
		}
	}
	return syncer, nil
}

func (s *SourceHistoricalSync) loadFinalizedFactory(ctx context.Context, entry store.SourceIntervalEntry, reader SourceChildReader) error {
	id, ok := entry.Key["id"].(string)
	if !ok {
		return fmt.Errorf("source factory id must be a string")
	}
	if _, loaded := s.finalizedFactoryPrefixes[id]; loaded {
		return nil
	}
	bounds, err := sourceFilterTotalInterval(entry.Key)
	if err != nil {
		return err
	}
	// GetChildAddresses combines all parents of this factory. Only trust a
	// prefix covered by every parent, stopping at the first missing height.
	common := sourceIntervalIntersectionMany(entry.Values)
	spans := sourceIntervalIntersection([]store.SourceInterval{bounds}, common)
	if len(spans) == 0 || spans[0][0] != bounds[0] {
		return nil
	}
	births, err := reader.GetChildAddresses(ctx, entry.Key)
	if err != nil {
		return err
	}
	prefix := spans[0]
	s.finalizedFactoryPrefixes[id] = prefix
	for _, birth := range births.Entries {
		height := birth.BlockNumber
		if float64(height) >= prefix[0] && float64(height) <= prefix[1] {
			s.finalizedFactoryBirths[height] = append(s.finalizedFactoryBirths[height], managedFactoryBirth{id, birth.Address})
		}
	}
	return nil
}

// PrepareManagedSourceBlock does all RPC acquisition before taking the sync
// transaction. A slow provider cannot hold the shared sync connection while a
// different chain's completed block is being dispatched or refetched.
func PrepareManagedSourceBlock(ctx context.Context, chain protocol.Object, callbacks []protocol.Object, session *filter.Session, children *SourceHistoricalChildren, syncer *SourceHistoricalSync, number uint64, expected filter.Object) (*PreparedManagedSourceBlock, error) {
	id, err := sourceEventChainID(protocol.Object{"chain": chain})
	if err != nil {
		return nil, err
	}
	filters := []filter.Object{}
	for _, cb := range session.Callbacks(callbacks) {
		filters = append(filters, cb["filter"].(map[string]any))
	}
	span := store.SourceInterval{float64(number), float64(number)}
	cached, err := EmptySourceCachedIntervals(filters)
	if err != nil {
		return nil, err
	}
	if syncer.finalizedEventIntervals != nil {
		for _, entry := range cached {
			if _, factory := entry.Key["childAddressLocation"]; factory {
				id, _ := entry.Key["id"].(string)
				if prefix, ok := syncer.finalizedFactoryPrefixes[id]; ok {
					for i := range entry.Values {
						entry.Values[i].Intervals = []store.SourceInterval{prefix}
					}
				}
				continue
			}
			if !managedEventInterval(entry.Key) {
				continue
			}
			for i, part := range entry.Values {
				entry.Values[i].Intervals = syncer.finalizedEventIntervals[filter.EncodeFragment(part.Fragment)]
			}
		}
	}
	required, factories, err := RequiredSourceIntervals(filters, span, cached)
	if err != nil {
		return nil, err
	}
	// Advance the active map at the actual birth block. Live handoff and
	// replacement branches keep their own branch-bound reconstruction.
	for _, birth := range syncer.finalizedFactoryBirths[number] {
		children.Upsert(birth.id, filter.ChildAddress{Address: birth.address, Block: number})
	}
	prepared, err := syncer.prepareBlockRangeData(ctx, span, required, factories, expected)
	if err != nil {
		return nil, err
	}
	// SQL supplies rows for covered trace filters. Only the missing trace
	// fragments need a callTracer request. Decode still uses all callbacks.
	acquire := filters
	if syncer.finalizedEventIntervals != nil {
		acquire = make([]filter.Object, 0, len(filters))
		for _, f := range filters {
			if !filter.IsManagedTraceFilter(f) {
				acquire = append(acquire, f)
			}
		}
		for _, item := range required {
			if filter.IsManagedTraceFilter(item.Filter) {
				acquire = append(acquire, item.Filter)
			}
		}
	}
	data, err := fetchSourceHistoricalAcquisition(ctx, syncer.base.requester, syncer.base.actions, children, acquire, number, prepared.logs, &rpc.ActionOptions{EthGetLogsBlockRange: syncer.base.options.EthGetLogsBlockRange, Logger: syncer.base.options.Logger}, true)
	if err != nil {
		return nil, err
	}
	if data.RawBlock == nil {
		return nil, fmt.Errorf("historical source returned no acquired header")
	}
	if err = managedSourceHeaderEqual(data.RawBlock, expected); err != nil {
		return nil, err
	}
	p := &PreparedManagedSourceBlock{chain: chain, callbacks: callbacks, session: session, children: children, id: id, number: number, expected: expected, data: data, factories: prepared.children, useStoredEvents: len(syncer.finalizedEventIntervals) != 0}
	if syncer.finalizedEventIntervals != nil {
		p.factoryIntervals = factories
		for _, item := range required {
			if managedEventInterval(item.Filter) {
				p.eventIntervals = append(p.eventIntervals, item)
			}
		}
	}
	return p, nil
}
func managedSourceHeaderEqual(actual, expected filter.Object) error {
	for _, k := range []string{"number", "timestamp"} {
		a, e := sourceHistoricalNumber(actual[k])
		b, e2 := sourceHistoricalNumber(expected[k])
		if e != nil || e2 != nil || a != b {
			return fmt.Errorf("historical acquired header differs from selected identity: %s", k)
		}
	}
	for _, k := range []string{"hash", "parentHash"} {
		if !strings.EqualFold(fmt.Sprint(actual[k]), fmt.Sprint(expected[k])) {
			return fmt.Errorf("historical acquired header differs from selected identity: %s", k)
		}
	}
	return nil
}
func (p *PreparedManagedSourceBlock) PersistAndDecode(ctx context.Context, s *store.SourceSyncStore) ([]protocol.Object, error) {
	return p.PersistAndDecodeWithLimit(ctx, s, 100000)
}

// PersistAndDecodeWithLimit reads the persisted block with an initial SQL row
// limit. The sync store expands the query until it includes the entire block.
func (p *PreparedManagedSourceBlock) PersistAndDecodeWithLimit(ctx context.Context, s *store.SourceSyncStore, limit int) ([]protocol.Object, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("historical event query limit must be positive")
	}
	if err := s.InsertChildAddresses(ctx, p.id, p.factories); err != nil {
		return nil, err
	}
	for _, write := range []func() error{func() error { return s.InsertBlocks(ctx, p.id, []filter.Object{p.data.RawBlock}) }, func() error { return s.InsertTransactions(ctx, p.id, p.data.RawTransactions) }, func() error { return s.InsertTransactionReceipts(ctx, p.id, p.data.RawTransactionReceipts) }, func() error { return s.InsertTraces(ctx, p.id, p.data.RawTraces) }, func() error { return s.InsertLogs(ctx, p.id, p.data.RawLogs) }} {
		if err := write(); err != nil {
			return nil, err
		}
	}
	filters := []filter.Object{}
	for _, cb := range p.session.Callbacks(p.callbacks) {
		filters = append(filters, cb["filter"].(map[string]any))
	}
	data, err := s.GetEventData(ctx, store.SourceEventDataArgs{FilterSession: p.session, Filters: filters, FromBlock: float64(p.number), ToBlock: float64(p.number), ChainID: p.id, Limit: limit})
	if err != nil {
		return nil, err
	}
	identity, err := s.GetBlockIdentity(ctx, p.id, p.number)
	if err != nil {
		return nil, err
	}
	timestamp, err := sourceHistoricalNumber(p.expected["timestamp"])
	if err != nil {
		return nil, err
	}
	if identity == nil || identity.Number != p.number || identity.Timestamp != timestamp || !strings.EqualFold(identity.Hash, fmt.Sprint(p.expected["hash"])) || !strings.EqualFold(identity.ParentHash, fmt.Sprint(p.expected["parentHash"])) {
		return nil, fmt.Errorf("persisted source block differs from acquired canonical identity")
	}
	for _, b := range data.Blocks {
		n, e := sourceLocalBlockQuantity(b["number"])
		ts, e2 := sourceLocalBlockQuantity(b["timestamp"])
		if e != nil || e2 != nil || n != p.number || ts != timestamp || !strings.EqualFold(fmt.Sprint(b["hash"]), identity.Hash) {
			return nil, fmt.Errorf("projected source block differs from acquired identity")
		}
	}
	events, err := p.decode(metrics.Historical(ctx), data)
	if err != nil {
		return nil, err
	}
	if len(p.eventIntervals) != 0 || len(p.factoryIntervals) != 0 {
		if err := s.InsertIntervals(ctx, p.id, p.eventIntervals, p.factoryIntervals); err != nil {
			return nil, err
		}
	}
	return events, nil
}

func (p *PreparedManagedSourceBlock) decode(registry *metrics.Registry, data store.SourceEventData) ([]protocol.Object, error) {
	raw, err := sourceLocalBuild(registry, SourceLocalHistoricalOptions{ChainID: p.id, EventCallbacks: p.callbacks, FilterSession: p.session, Children: p.children}, data)
	if err != nil {
		return nil, err
	}
	return sourceHistoryDecodeSession(registry, p.chain, p.callbacks, p.session, &protocol.Decoder{}, raw)
}

func (p *PreparedManagedSourceBlock) DecodeInMemory() ([]protocol.Object, error) {
	return p.DecodeInMemoryContext(context.Background())
}

// DecodeInMemoryContext attributes event building and decoding to a historical run.
func (p *PreparedManagedSourceBlock) DecodeInMemoryContext(ctx context.Context) ([]protocol.Object, error) {
	if p.useStoredEvents {
		return nil, fmt.Errorf("finalized event cache requires SQL event extraction")
	}
	return p.decode(metrics.Historical(ctx), p.data.SourceEventData)
}
