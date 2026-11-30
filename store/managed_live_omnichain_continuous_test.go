package store

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/schema"
)

func TestManagedOmnichainLiveJournal(t *testing.T) {
	for _, engine := range []string{"postgres", "pglite"} {
		t.Run(engine, func(t *testing.T) {
			ctx := t.Context()
			o, opts, _ := liveDBFixture(t, engine)
			o.Ordering = schema.Omnichain
			opts.EndBlocks = map[uint64]uint64{1: 7, 10: 9}
			in := ManagedLiveRuntimeOptions{ManagedLiveOptions: opts, StartBlocks: map[uint64]uint64{1: 5, 10: 5}, Continuous: true, SourceCheckpoints: true}
			halt := errors.New("stop between business commit and sync acknowledgement")
			in.ObserveDomain = func(_ context.Context, stage ManagedLiveDomainStage) error {
				if stage.Phase == "business" {
					return halt
				}
				return nil
			}
			open := func() *ManagedLiveDomains {
				t.Helper()
				constructor := OpenManagedLiveRuntimePostgres
				if engine == "pglite" {
					constructor = OpenManagedLiveRuntimePGlite
				}
				d, err := constructor(ctx, o, in)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := d.Close(context.Background()); err != nil {
						t.Error(err)
					}
				})
				return d
			}
			d := open()
			control := func() ManagedLiveControl {
				t.Helper()
				c, err := d.Control(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			head := func(id, n, stamp uint64, parent ManagedLiveHead) ManagedLiveBlock {
				b := liveSegmentsUnitBlock(id, n, parent.Hash)
				b.Head.Checkpoint = checkpoint.MustEncode(checkpoint.Block(stamp, id, n, true))
				return b
			}
			a5 := head(1, 5, 101, opts.FinalizedHeads[1])
			b5 := head(10, 5, 102, opts.FinalizedHeads[10])
			old := head(1, 6, 104, a5.Head)
			replacement := head(1, 6, 102, a5.Head)
			replacement.Head.Hash = fmt.Sprintf("0x%064x", 999)
			digits := map[string]string{a5.Head.Hash: "1", b5.Head.Hash: "2", old.Head.Hash: "3", replacement.Head.Hash: "4"}
			calls := 0
			write := func(ctx context.Context, w *Writer, b ManagedLiveBlock) error {
				calls++
				row, err := w.Find(ctx, "account", Row{"id": "shared"})
				if err != nil {
					return err
				}
				digit := digits[b.Head.Hash]
				if row == nil {
					_, err = w.Indexing().InsertOne(ctx, "account", Row{"id": "shared", "balance": digit}, Conflict{})
					return err
				}
				return w.Write(ctx, "account", Row{"id": "shared", "balance": fmt.Sprint(row["balance"]) + digit}, Update)
			}
			apply := func(id string, blocks ...ManagedLiveBlock) error {
				t.Helper()
				c := control()
				b := ManagedLiveBatch{ID: id, Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, Blocks: blocks}
				if c.Batches == 0 {
					b.Baselines = opts.FinalizedHeads
					b.InitialCheckpoints = map[uint64]string{1: opts.FinalizedHeads[1].Checkpoint, 10: opts.FinalizedHeads[10].Checkpoint}
				}
				a, err := d.RetainBatch(ctx, b)
				if err != nil {
					return err
				}
				run, scope, err := d.NewRuntimeScope(ctx)
				if err != nil {
					return err
				}
				_, err = d.ApplyRuntimeBatch(run, b, a, write)
				return errors.Join(err, scope.Seal(ctx))
			}
			mustApply := func(id string, blocks ...ManagedLiveBlock) {
				t.Helper()
				if err := apply(id, blocks...); err != nil {
					t.Fatal(err)
				}
			}
			finalize := func(id string, h ManagedLiveHead) {
				t.Helper()
				cp, _ := checkpoint.Decode(h.Checkpoint)
				c := control()
				r := ManagedLiveFinalize{ID: id, Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, ExpectedSafeOrdinal: c.SafeOrdinal, Finalized: map[uint64]ManagedLiveHead{cp.ChainID: h}}
				a, err := d.RetainFinalize(ctx, r)
				if err == nil {
					_, err = d.ApplyFinalize(ctx, r, a)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			balance := func(want string) {
				t.Helper()
				liveBatchPGBalance(t, d.storage.businessBackend, d.storage.BusinessStore(), want)
			}
			mustApply("bootstrap")
			if err := apply("unordered", b5, a5); err == nil || calls != 0 {
				t.Fatalf("out of order batch reached handler: %d calls, %v", calls, err)
			}
			mustApply("initial-blocks", a5, b5)
			if err := apply("late", replacement); err == nil || calls != 2 {
				t.Fatalf("out of order block reached handler: %d calls, %v", calls, err)
			}
			mustApply("original-fork", old)
			balance("123")
			finalize("fast-peer", b5.Head)
			finalize("common-prefix", a5.Head)
			c := control()
			if c.OrderedCheckpoint != old.Head.Checkpoint || c.OrderedSafeCheckpoint != a5.Head.Checkpoint || c.SafeHeads[10] != opts.FinalizedHeads[10] {
				t.Fatalf("unexpected global finality: %+v", c)
			}
			r := ManagedLiveDomainReorg{Reorg: ManagedLiveReorg{ID: "earlier-fork", Generation: c.Generation, ExpectedLastOperation: c.LastOperation, ExpectedTail: c.Tail, Ancestor: a5.Head}, Orphaned: []ManagedLiveHead{old.Head}}
			if _, err := d.CoordinateReorg(ctx, r); !errors.Is(err, halt) {
				t.Fatalf("reorg stop: %v", err)
			}
			balance("1")
			if err := d.Close(ctx); err != nil {
				t.Fatal(err)
			}
			in.OpenID = "second-open"
			in.FinalizedHeads = map[uint64]ManagedLiveHead{1: a5.Head, 10: b5.Head}
			in.ObserveDomain = nil
			d = open()
			c = control()
			if c.OrderedCheckpoint != a5.Head.Checkpoint || c.OrderedSafeCheckpoint != c.OrderedCheckpoint || len(c.ReplayTargets) != 2 || c.Serving {
				t.Fatalf("lost replay boundary: %+v", c)
			}
			balance("1")
			mustApply("replacement-and-peer", replacement, b5)
			balance("142")
			c = control()
			if len(c.ReplayTargets) != 0 || c.OrderedCheckpoint != b5.Head.Checkpoint {
				t.Fatalf("replay did not finish: %+v", c)
			}
			finalize("replacement-final", replacement.Head)
			if c = control(); c.OrderedSafeCheckpoint != replacement.Head.Checkpoint {
				t.Fatalf("tie ordered by chain ID: %+v", c)
			}
			if err := d.Close(ctx); err != nil {
				t.Fatal(err)
			}
			in.OpenID = "third-open"
			in.FinalizedHeads[1] = replacement.Head
			d = open()
			balance("14")
			mustApply("replay-peer", b5)
			balance("142")

			// A chain that has finalized its configured end cannot contribute
			// further blocks. The surviving chain can advance its safe prefix.
			a7 := head(1, 7, 105, replacement.Head)
			b6 := head(10, 6, 110, b5.Head)
			b7 := head(10, 7, 112, b6.Head)
			digits[a7.Head.Hash], digits[b6.Head.Hash], digits[b7.Head.Hash] = "5", "6", "7"
			mustApply("unequal-ends", a7, b6, b7)
			finalize("peer-ahead", b6.Head)
			if c = control(); c.OrderedSafeCheckpoint != replacement.Head.Checkpoint {
				t.Fatalf("sealed past a participating peer: %+v", c)
			}
			finalize("first-chain-ended", a7.Head)
			if c = control(); c.OrderedSafeCheckpoint != b6.Head.Checkpoint || c.OrderedCheckpoint != b7.Head.Checkpoint {
				t.Fatalf("incorrect prefix after a chain finalized its end: %+v", c)
			}
			balance("142567")
		})
	}
}

func TestManagedOmnichainLiveIdentity(t *testing.T) {
	o, opts := liveTestOptions()
	o.Ordering = schema.Omnichain
	opts.liveRuntime = true
	opts.runtimeInitial = true
	opts.runtimeLiveOmnichain = true
	opts.runtimeStarts = map[uint64]uint64{1: 5, 10: 5}
	businessIdentity := func() string {
		t.Helper()
		raw, err := runtimeOptionsIdentityPayload([]byte(`{}`), opts)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	business, sync := businessIdentity(), liveDomainSpec(o, opts)
	opts.runtimeFactories = true
	if business == businessIdentity() || sync == liveDomainSpec(o, opts) {
		t.Fatal("factory acquisition must be bound by both store identities")
	}
}
