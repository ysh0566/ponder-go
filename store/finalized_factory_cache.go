package store

import (
	"context"
	"fmt"

	"github.com/ysh0566/ponder-go/filter"
)

// SeedFinalizedFactoryDiscovery copies a factory's contiguous discovery prefix
// and its registrations in one transaction. Fragment identities include the
// chain, parent address, event, child location and configured discovery bounds.
func (d *ManagedLiveDomains) SeedFinalizedFactoryDiscovery(ctx context.Context, donor *ManagedLiveDomains, chain uint64, factories []filter.Object, verify func(context.Context, ManagedLiveHead) error) error {
	return d.withFinalizedCache(ctx, donor, chain, verify, func(finalized uint64) error {
		if !d.live().opts.runtimeFactories || len(factories) == 0 {
			return fmt.Errorf("factory discovery import requires a managed writer with factory sources")
		}
		source, err := donor.storage.syncBackend.Begin(ctx)
		if err != nil {
			return err
		}
		defer source.Rollback(context.Background())
		if err := source.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"); err != nil {
			return err
		}
		target, err := d.storage.syncBackend.Begin(ctx)
		if err != nil {
			return err
		}
		defer target.Rollback(context.Background())
		if err := copyFinalizedFactoryPrefixes(ctx, source, target, donor.storage.syncCache, d.storage.syncCache, factories, chain, finalized); err != nil {
			return err
		}
		return target.Commit(ctx)
	})
}

func copyFinalizedFactoryPrefixes(ctx context.Context, source, target Transaction, src, dst *ProtocolCache, factories []filter.Object, chain, finalized uint64) error {
	seen := map[string]bool{}
	for _, factory := range factories {
		if id, ok := logOnlyQuantity(factory["chainId"]); !ok || id != chain {
			return fmt.Errorf("factory chain differs from requested chain %d", chain)
		}
		start, end, err := logSourceBounds(factory)
		if err != nil {
			return err
		}
		for _, fragment := range filter.FactoryFragmentIDs(factory) {
			if !seen[fragment] && start <= min(end, finalized) {
				err := copyFactoryPrefix(ctx, source, target, src, dst, fragment, chain, start, min(end, finalized))
				if err != nil {
					return err
				}
				seen[fragment] = true
			}
		}
	}
	return nil
}

func copyFactoryPrefix(ctx context.Context, source, target Transaction, src, dst *ProtocolCache, fragment string, chain, start, limit uint64) error {
	// A birth in an earlier gap can change every subsequent child match.
	// Read only the component containing the first integer discovery height.
	coverage := `WITH prefix AS (
		SELECT least(upper(part)-1,$4::numeric)::bigint AS last FROM ` + src.table("intervals") + `
		CROSS JOIN LATERAL unnest(blocks) AS part
		WHERE fragment_id=$1 AND chain_id=$2 AND lower(part)<=$3::numeric AND upper(part)-1 >= $3::numeric
	) SELECT last::text, (SELECT count(*)::text FROM ` + src.table("factory_addresses") + ` a
		JOIN ` + src.table("factories") + ` f ON a.factory_id=f.id
		WHERE f.fragment_id=$1 AND a.chain_id=$2 AND a.block_number BETWEEN $3 AND last) AS births FROM prefix`
	proof, err := source.Query(ctx, coverage, fragment, chain, start, limit)
	if err != nil || len(proof.Rows) == 0 {
		return err
	}
	last := proof.Rows[0]["last"]
	// The same fragment can have different identity-column values in the two databases.
	local, err := target.Query(ctx, "INSERT INTO "+dst.table("factories")+"(fragment_id) VALUES ($1) ON CONFLICT(fragment_id) DO UPDATE SET fragment_id=excluded.fragment_id RETURNING id::text", fragment)
	if err != nil {
		return err
	}
	localID := local.Rows[0]["id"]
	rows := `DECLARE seed_rows NO SCROLL CURSOR FOR SELECT row_to_json(birth)::text AS raw FROM (
		SELECT $1::integer AS factory_id, a.chain_id, a.block_number, a.address
		FROM ` + src.table("factory_addresses") + ` a JOIN ` + src.table("factories") + ` f ON a.factory_id=f.id
		WHERE f.fragment_id=$2 AND a.chain_id=$3 AND a.block_number BETWEEN $4 AND $5) birth`
	if err := source.Exec(ctx, rows, localID, fragment, chain, start, last); err != nil {
		return err
	}
	addresses := dst.table("factory_addresses")
	// Two certified scans must agree on absence as well as on birth heights.
	// A new row inside an already scanned range conflicts with that prior scan.
	counts := `WITH scanned AS (SELECT range_agg(numrange(lower(part),upper(part)-1,'[]')) AS heights
		FROM ` + dst.table("intervals") + ` CROSS JOIN LATERAL unnest(blocks) AS part
		WHERE fragment_id=$2 AND chain_id=$3)
		SELECT count(*)::text AS births, (count(*) FILTER (
			WHERE block_number::numeric <@ (SELECT heights FROM scanned)))::text AS covered
		FROM ` + addresses + ` WHERE factory_id=$1 AND block_number <= $4`
	before, err := target.Query(ctx, counts, localID, fragment, chain, last)
	if err != nil {
		return err
	}
	if err := copySeedRows(ctx, source, target, addresses, "factory_id,address"); err != nil {
		return err
	}
	if err := source.Exec(ctx, "CLOSE seed_rows"); err != nil {
		return err
	}
	got, err := target.Query(ctx, counts, localID, fragment, chain, last)
	if err != nil {
		return err
	}
	if got.Rows[0]["births"] != proof.Rows[0]["births"] || got.Rows[0]["covered"] != before.Rows[0]["covered"] {
		return fmt.Errorf("conflicting finalized factory registrations for %s", fragment)
	}
	return target.Exec(ctx, "INSERT INTO "+dst.table("intervals")+" AS old (chain_id,fragment_id,blocks) VALUES($1,$2,nummultirange(numrange($3::numeric,$4::numeric+1,'[]'))) ON CONFLICT(fragment_id) DO UPDATE SET blocks=old.blocks+excluded.blocks", chain, fragment, start, last)
}
