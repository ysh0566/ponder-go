package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/filter"
)

// SeedFinalizedLogs copies cached static-log coverage and its protocol rows to a
// new managed deployment. Both owners must be idle. Verify must check the
// donor's original finalized header against the recipient's canonical chain.
func (d *ManagedLiveDomains) SeedFinalizedLogs(ctx context.Context, donor *ManagedLiveDomains, chain uint64, filters []filter.Object, verify func(context.Context, ManagedLiveHead) error) error {
	return d.seedFinalizedEvents(ctx, donor, chain, filters, verify, false)
}

// SeedFinalizedTraces imports finalized CALL and native transfer coverage with its
// trace rows, blocks, transactions, receipts and factory discovery prefixes.
func (d *ManagedLiveDomains) SeedFinalizedTraces(ctx context.Context, donor *ManagedLiveDomains, chain uint64, filters []filter.Object, verify func(context.Context, ManagedLiveHead) error) error {
	return d.seedFinalizedEvents(ctx, donor, chain, filters, verify, true)
}

func (d *ManagedLiveDomains) seedFinalizedEvents(ctx context.Context, donor *ManagedLiveDomains, chain uint64, filters []filter.Object, verify func(context.Context, ManagedLiveHead) error, traces bool) error {
	return d.withFinalizedCache(ctx, donor, chain, verify, func(finalized uint64) error {
		ids := map[string]bool{}
		var factories []filter.Object
		for _, f := range filters {
			if id, ok := logOnlyQuantity(f["chainId"]); !ok || id != chain {
				return fmt.Errorf("event filter chain differs from requested chain %d", chain)
			}
			if traces {
				if !filter.IsManagedTraceFilter(f) {
					return fmt.Errorf("only managed CALL and transfer filters can be seeded")
				}
				factories = append(factories, filter.GetFilterFactories(f)...)
			} else if f["type"] != "log" || len(filter.GetFilterFactories(f)) != 0 {
				return fmt.Errorf("only static log filters can be seeded")
			}
			fragments, err := filter.GetFragments(f)
			if err != nil {
				return err
			}
			for _, part := range fragments {
				for _, id := range part["adjacentIds"].([]any) {
					ids[fmt.Sprint(id)] = true
				}
			}
		}
		from := max(d.live().opts.runtimeStarts[chain], donor.live().opts.runtimeStarts[chain])
		to := min(finalized, d.live().opts.EndBlocks[chain], donor.live().opts.EndBlocks[chain])
		if len(ids) == 0 || from > to {
			return nil
		}
		return d.copyFinalizedEvents(ctx, donor, chain, from, to, ids, factories, traces)
	})
}

// withFinalizedCache keeps both owners idle while reading and importing rows
// that were already finalized when the donor first opened.
func (d *ManagedLiveDomains) withFinalizedCache(ctx context.Context, donor *ManagedLiveDomains, chain uint64, verify func(context.Context, ManagedLiveHead) error, copyThrough func(uint64) error) error {
	if donor == nil || donor == d || verify == nil {
		return fmt.Errorf("a separate cache donor and a canonical header check are required")
	}
	if !d.mu.TryLock() {
		return ErrManagedLiveBusy
	}
	defer d.mu.Unlock()
	if !donor.mu.TryLock() {
		return ErrManagedLiveBusy
	}
	defer donor.mu.Unlock()
	for _, owner := range []*ManagedLiveDomains{d, donor} {
		if !owner.live().opts.liveRuntime || !runtimeRPCCacheEnabled(owner.live().opts, chain) {
			return fmt.Errorf("chain %d requires a managed runtime with caching enabled", chain)
		}
		if err := owner.runtimeQuiescent(); err != nil {
			return err
		}
		if err := owner.gate(ctx); err != nil {
			return err
		}
	}
	target, err := d.live().readVerifiedState(ctx)
	if err != nil {
		return err
	}
	if target.Control.Batches != 0 || target.Control.Activations != 0 {
		return fmt.Errorf("seed the new deployment before indexing starts")
	}
	state, err := donor.live().readVerifiedState(ctx)
	if err != nil {
		return err
	}
	ops, err := orderLiveOperations(state.Operations, state.Control.LastOperation)
	if err != nil {
		return err
	}
	if len(ops) == 0 || ops[0].Kind != "open" {
		return ErrManagedLiveReceiptConflict
	}
	var initial ManagedLiveControl
	if err := decodeLiveJSON(ops[0].Payload, &initial); err != nil {
		return err
	}
	// Raw protocol rows may survive a reorg. Restrict reuse to heights that
	// were already irreversible when this donor first acquired any data.
	anchor, ok := initial.FinalizedHeads[chain]
	if !ok {
		return fmt.Errorf("donor has no initial finalized header for chain %d", chain)
	}
	fromHead, err := checkpoint.Decode(anchor.Checkpoint)
	if err != nil {
		return err
	}
	toHead, err := checkpoint.Decode(d.live().opts.FinalizedHeads[chain].Checkpoint)
	if err != nil {
		return err
	}
	if fromHead.ChainID != chain || toHead.ChainID != chain || fromHead.BlockNumber > toHead.BlockNumber {
		return fmt.Errorf("recipient has not finalized the donor header for chain %d", chain)
	}
	if err = verify(ctx, anchor); err != nil {
		return err
	}
	return copyThrough(fromHead.BlockNumber)
}

func (d *ManagedLiveDomains) copyFinalizedEvents(ctx context.Context, donor *ManagedLiveDomains, chain, from, to uint64, ids map[string]bool, factories []filter.Object, traces bool) error {
	source, err := donor.storage.syncBackend.Begin(ctx)
	if err != nil {
		return err
	}
	defer source.Rollback(context.Background())
	if err = source.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"); err != nil {
		return err
	}
	src, dst := donor.storage.syncCache, d.storage.syncCache
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	// The source interval format stores an inclusive end plus one. Intersect
	// actual integer heights before re-encoding so touching sentinels alone
	// cannot mark a neighboring block as cached.
	coverageSQL := `WITH clipped AS (
		SELECT fragment_id, greatest(lower(part), $2::numeric) AS lo,
		       least(upper(part)-1, $3::numeric) AS hi
		FROM ` + src.table("intervals") + ` CROSS JOIN LATERAL unnest(blocks) AS part
		WHERE chain_id=$1 AND fragment_id IN (SELECT jsonb_object_keys($4::jsonb))
	), spans AS (
		SELECT fragment_id, range_agg(numrange(lo, hi+1, '[]')) AS encoded
		FROM clipped WHERE lo <= hi GROUP BY fragment_id
	) SELECT jsonb_object_agg(fragment_id, encoded::text)::text AS fragments,
	         (SELECT range_agg(numrange(lo, hi, '[]'))::text FROM clipped WHERE lo <= hi) AS heights FROM spans`
	coverage, err := source.Query(ctx, coverageSQL, chain, from, to, string(raw))
	if err != nil {
		return err
	}
	spans := coverage.Rows[0]
	if spans["heights"] == nil {
		return nil
	}
	target, err := d.storage.syncBackend.Begin(ctx)
	if err != nil {
		return err
	}
	defer target.Rollback(context.Background())
	if err := copyFinalizedFactoryPrefixes(ctx, source, target, src, dst, factories, chain, to); err != nil {
		return err
	}
	type protocolTable struct{ name, height, keys string }
	event := protocolTable{"logs", "block_number", "chain_id,block_number,log_index"}
	if traces {
		event = protocolTable{"traces", "block_number", "chain_id,block_number,transaction_index,trace_address"}
	}
	for _, table := range []protocolTable{
		{"blocks", "number", "chain_id,number"},
		{"transactions", "block_number", "chain_id,block_number,transaction_index"},
		{"transaction_receipts", "block_number", "chain_id,block_number,transaction_index"},
		event,
	} {
		query := "DECLARE seed_rows NO SCROLL CURSOR FOR SELECT row_to_json(t)::text AS raw FROM " + src.table(table.name) + " AS t WHERE chain_id=$1 AND " + table.height + " BETWEEN $2 AND $3 AND " + table.height + "::numeric <@ $4::nummultirange"
		if err = source.Exec(ctx, query, chain, from, to, spans["heights"]); err != nil {
			return err
		}
		if err = copySeedRows(ctx, source, target, dst.table(table.name), table.keys); err != nil {
			return err
		}
		if err = source.Exec(ctx, "CLOSE seed_rows"); err != nil {
			return err
		}
	}
	if err = target.Exec(ctx, "INSERT INTO "+dst.table("intervals")+" AS old (chain_id,fragment_id,blocks) SELECT $1, key, value::nummultirange FROM jsonb_each_text($2::jsonb) ON CONFLICT (fragment_id) DO UPDATE SET blocks=old.blocks+excluded.blocks", chain, spans["fragments"]); err != nil {
		return err
	}
	return target.Commit(ctx)
}

func copySeedRows(ctx context.Context, source, target Transaction, table, keys string) error {
	incoming := "json_populate_recordset(NULL::" + table + ", $1::json)"
	for {
		rows, err := source.Query(ctx, "FETCH FORWARD 128 FROM seed_rows")
		if err != nil || len(rows.Rows) == 0 {
			return err
		}
		var batch []string
		for _, row := range rows.Rows {
			value, ok := row["raw"].(string)
			if !ok {
				return fmt.Errorf("invalid cached row from %s", table)
			}
			batch = append(batch, value)
		}
		data := "[" + strings.Join(batch, ",") + "]"
		if err = target.Exec(ctx, "INSERT INTO "+table+" SELECT * FROM "+incoming+" ON CONFLICT ("+keys+") DO NOTHING", data); err != nil {
			return err
		}
		// Repeated seeding is safe, including when a previous commit's result
		// was uncertain. Conflicting data aborts without publishing coverage.
		conflicts, err := target.Query(ctx, "SELECT 1 FROM "+incoming+" AS i JOIN "+table+" AS d USING ("+keys+") WHERE to_jsonb(i) <> to_jsonb(d) LIMIT 1", data)
		if err != nil {
			return err
		}
		if len(conflicts.Rows) != 0 {
			return fmt.Errorf("conflicting finalized cache row in %s", table)
		}
	}
}
