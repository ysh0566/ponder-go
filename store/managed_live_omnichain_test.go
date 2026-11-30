package store

import (
	"encoding/json"
	"github.com/ysh0566/ponder-go/checkpoint"
	"testing"
)

func TestOmnichainAtomicSafeReceiptBinding(t *testing.T) {
	for _, version := range []string{managedLiveOmnichainVersion, managedLiveIsolatedVersion} {
		t.Run(version, func(t *testing.T) { testAtomicSafeReceipts(t, version) })
	}
}

func testAtomicSafeReceipts(t *testing.T, version string) {
	t.Helper()
	head := ManagedLiveHead{Checkpoint: checkpoint.MustEncode(checkpoint.Block(100, 1, 1, true)), Hash: "0x" + "1111111111111111111111111111111111111111111111111111111111111111", ParentHash: "0x" + "0000000000000000000000000000000000000000000000000000000000000000"}
	event := checkpoint.Block(100, 1, 1, true)
	event.EventType = checkpoint.Blocks
	event.EventIndex = 0
	position := checkpoint.MustEncode(event)
	b := ManagedLiveBatch{ID: "batch", Generation: 1, Blocks: []ManagedLiveBlock{{Head: head, InputDigest: "digest", SourceCheckpoint: position}}}
	raw, _ := json.Marshal(managedLiveBatchEvidence{Version: managedLiveBatchVersion, Batch: b})
	batch := managedLiveOperation{ID: b.ID, Kind: "batch", Generation: 1, OwnerToken: "owner", Payload: json.RawMessage(raw)}
	request := ManagedLiveFinalize{ID: atomicSafeID(version, b.ID), Generation: 1, ExpectedLastOperation: b.ID, Finalized: map[uint64]ManagedLiveHead{1: head}, SourceCheckpoints: map[uint64]string{1: position}}
	raw, _ = json.Marshal(managedLiveFinalizeEvidence{Version: managedLiveFinalizeVersion, Request: request})
	safe := managedLiveOperation{ID: request.ID, Kind: "finalize", Generation: 1, OwnerToken: "owner", PreviousOperation: b.ID, Payload: json.RawMessage(raw)}
	for _, name := range []string{"valid", "missing", "wrong-predecessor", "wrong-owner", "wrong-generation", "wrong-mode", "wrong-source-checkpoint", "pending-public", "pending-writer"} {
		t.Run(name, func(t *testing.T) {
			d := managedLiveDurable{Control: ManagedLiveControl{Version: version, LastOperation: safe.ID}, Operations: []managedLiveOperation{batch, safe}}
			pending := ""
			switch name {
			case "missing":
				d.Operations = d.Operations[:1]
			case "wrong-predecessor":
				d.Operations[1].PreviousOperation = "different"
			case "wrong-owner":
				d.Operations[1].OwnerToken = "different"
			case "wrong-generation":
				d.Operations[1].Generation = 2
			case "wrong-mode":
				if version == managedLiveIsolatedVersion {
					d.Operations[1].ID = atomicSafeID(managedLiveOmnichainVersion, b.ID)
				} else {
					d.Operations[1].ID = atomicSafeID(managedLiveIsolatedVersion, b.ID)
				}
			case "wrong-source-checkpoint":
				r := request
				r.SourceCheckpoints = map[uint64]string{1: head.Checkpoint}
				v, _ := json.Marshal(managedLiveFinalizeEvidence{Version: managedLiveFinalizeVersion, Request: r})
				d.Operations[1].Payload = v
			case "pending-public", "pending-writer":
				d.Operations = d.Operations[:1]
				d.Control.LastOperation = batch.ID
				if name == "pending-writer" {
					pending = batch.ID
				}
			}
			err := validateAtomicBatchSafes(d, pending)
			wantOK := name == "valid" || name == "pending-writer"
			if (err == nil) != wantOK {
				t.Fatalf("binding%s err%v", name, err)
			}
		})
	}
}
func TestLegacyLiveRejectsOmnichainWireFields(t *testing.T) {
	for _, fragment := range []string{`{"SourceCheckpoint":""}`, `{"SOURCECHECKPOINTS":null}`, `{"sourceCheckpoint":""}`, `{"sourceCheckpoint":null}`, `{"sourceCheckpoint":"value"}`, `{"sourceCheckpoints":{}}`, `{"sourceCheckpoints":null}`, `{"sourceCheckpoints":{"1":"value"}}`} {
		t.Run(fragment, func(t *testing.T) {
			raw := `{"batch":{"blocks":[` + fragment + `]}}`
			for _, kind := range []string{"batch", "finalize", "recover", "reorg"} {
				if err := validateLegacyLiveExtensions([]managedLiveOperation{{Kind: kind, Payload: json.RawMessage(raw)}}); err == nil {
					t.Fatalf("legacy %s extension accepted", kind)
				}
			}
		})
	}
	if err := validateLegacyLiveExtensions([]managedLiveOperation{{Kind: "batch", Payload: json.RawMessage(`{"batch":{"blocks":[{"head":{}}]}}`)}}); err != nil {
		t.Fatal(err)
	}
}

func TestOmnichainFinalizedPrefixActivation(t *testing.T) {
	_, opts := liveTestOptions()
	opts.runtimeOmnichain = true
	opts.EndBlocks = map[uint64]uint64{1: 4, 10: 4}
	m := &ManagedLive{opts: opts}
	control := ManagedLiveControl{
		Version: managedLiveOmnichainVersion, HistoryCuts: m.historyCuts(),
		Cursors: opts.FinalizedHeads, LogicalCursors: map[uint64]string{},
	}
	for id, head := range control.Cursors {
		control.LogicalCursors[id] = head.Checkpoint
	}
	if !m.canActivateHeads(control, control.Cursors) {
		t.Fatal("all configured ends have been reached")
	}
	// Both physical cursors still equal their local cuts, but the next
	// opening can contribute more events on chain 10.
	m.opts.EndBlocks[10] = 5
	if m.canActivateHeads(control, control.Cursors) {
		t.Fatal("local cuts prematurely activated an unfinished deployment")
	}
}
