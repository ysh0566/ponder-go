package store

import "context"

// SeedFinalizedRPCResults imports responses with an explicit positive block
// number through the donor's verified opening finality. Blockless cache entries
// can depend on the donor's head and must be resolved by the recipient.
func (d *ManagedLiveDomains) SeedFinalizedRPCResults(ctx context.Context, donor *ManagedLiveDomains, chain uint64, verify func(context.Context, ManagedLiveHead) error) error {
	return d.withFinalizedCache(ctx, donor, chain, verify, func(finalized uint64) error {
		source, err := donor.storage.syncBackend.Begin(ctx)
		if err != nil {
			return err
		}
		defer source.Rollback(context.Background())
		// A single SQL cursor retains one snapshot throughout the paged read.
		src := donor.storage.syncCache.table("rpc_request_results")
		query := "DECLARE seed_rows NO SCROLL CURSOR FOR SELECT row_to_json(t)::text AS raw FROM " + src + " AS t WHERE chain_id=$1 AND block_number > 0 AND block_number <= $2"
		if err := source.Exec(ctx, query, chain, finalized); err != nil {
			return err
		}
		target, err := d.storage.syncBackend.Begin(ctx)
		if err != nil {
			return err
		}
		defer target.Rollback(context.Background())
		if err := copySeedRows(ctx, source, target, d.storage.syncCache.table("rpc_request_results"), "chain_id,request_hash"); err != nil {
			return err
		}
		return target.Commit(ctx)
	})
}
