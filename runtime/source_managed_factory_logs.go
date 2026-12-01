package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/ysh0566/ponder-go/filter"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/store"
)

// ManagedFactoryLogCache stores hash-addressed eth_getLogs responses using the
// same request identity and finalized import as the callback RPC cache.
type ManagedFactoryLogCache interface {
	GetRPCRawRequestResults(context.Context, uint64, []any) ([]*string, error)
	InsertRPCRawRequestResults(context.Context, uint64, []store.SourceRPCRawResult) error
}

func (s *SourceRealtimeSync) fetchFactoryBranchBlock(ctx context.Context, block filter.Object, height uint64, cache ManagedFactoryLogCache) (sourceRealtimeData, error) {
	if cache == nil {
		return s.fetchBlockEventData(ctx, block)
	}
	var request filter.Object
	var fresh []filter.Object
	var occupied, usedCached bool
	removed := func(log filter.Object) bool { return log["removed"] != false }
	nodeLogs := func(ctx context.Context, params filter.Object) ([]filter.Object, error) {
		logs, err := s.actions.GetLogs(ctx, params)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(logs, removed) {
			return nil, fmt.Errorf("removed factory log at block %d", height)
		}
		fresh = logs
		return logs, nil
	}
	s.recoveryLogs = func(ctx context.Context, params filter.Object) ([]filter.Object, error) {
		hash, _ := block["hash"].(string)
		if hash == "" || params["blockHash"] != hash {
			return nil, fmt.Errorf("factory log cache requires a hash-addressed block")
		}
		args := []any{params}
		request = filter.Object{"method": "eth_getLogs", "params": args}
		rows, err := cache.GetRPCRawRequestResults(ctx, s.chain.ID, []any{request})
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			return nil, fmt.Errorf("expected one factory log cache lookup result")
		}
		occupied = rows[0] != nil
		if occupied {
			var logs []filter.Object
			if err := json.Unmarshal([]byte(*rows[0]), &logs); err == nil && logs != nil {
				logs, err = rpc.StandardizeLogs(logs, args)
				if err == nil && !slices.ContainsFunc(logs, removed) {
					usedCached = true
					return logs, nil
				}
			}
		}
		return nodeLogs(ctx, params)
	}
	defer func() { s.recoveryLogs = nil }()
	data, err := s.fetchBlockEventData(ctx, block)
	if err != nil && usedCached && ctx.Err() == nil {
		// A shared RPC entry can be well-formed JSON yet disagree with the
		// block's transactions or fail to decode with the current factory ABI.
		s.recoveryLogs = nodeLogs
		data, err = s.fetchBlockEventData(ctx, block)
	}
	if err != nil || occupied || fresh == nil {
		return data, err
	}
	// A miss becomes reusable only after block validation and registration
	// extraction both succeed. Empty, verified replies also carry a height.
	raw, err := json.Marshal(fresh)
	if err != nil {
		return data, err
	}
	err = cache.InsertRPCRawRequestResults(ctx, s.chain.ID, []store.SourceRPCRawResult{{Request: request, BlockNumber: &height, Result: string(raw)}})
	return data, err
}
