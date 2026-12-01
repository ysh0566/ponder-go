//go:build simulation && (assessmentarchive || superassessmentarchive)

package historical

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type recordedRPCFile struct {
	path       string
	hashesOnly bool
	served     atomic.Bool
}

func (c *recordedRPCFile) read() (json.RawMessage, error) {
	file, err := os.Open(c.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, err
	}
	if c.hashesOnly {
		// eth_getBlockByNumber(..., false) returns the same block with transaction hashes.
		var block map[string]json.RawMessage
		if err := json.Unmarshal(data, &block); err != nil {
			return nil, err
		}
		var txs []struct{ Hash string }
		if err := json.Unmarshal(block["transactions"], &txs); err != nil {
			return nil, err
		}
		hashes := make([]string, len(txs))
		for i, tx := range txs {
			hashes[i] = tx.Hash
		}
		block["transactions"], err = json.Marshal(hashes)
		if err != nil {
			return nil, err
		}
		data, err = json.Marshal(block)
		if err != nil {
			return nil, err
		}
	}
	c.served.Store(true)
	return data, nil
}

func runFinalizedRPC(t *testing.T, backend string, build *config.SourceIndexingBuild, model schema.Schema, heads map[uint64]assessmentHead, buildID string) finiteFixture {
	t.Helper()
	plan := build.Executable()
	if len(plan.Chains) != len(heads) || len(plan.FinalizedBlocks) != len(heads) {
		t.Fatal("incomplete finalized RPC snapshot")
	}
	endCheckpoints := make(map[string]string, len(heads))
	for i, chain := range plan.Chains {
		id, err := uintQuantity(chain["id"])
		head, ok := heads[id]
		block := plan.FinalizedBlocks[i]
		height, heightErr := uintQuantity(block["number"])
		if err != nil || !ok || heightErr != nil || height != head.Number || block["hash"] != head.Hash {
			t.Fatalf("chain %d finalized RPC head %v/%v, want %+v", id, block["number"], block["hash"], head)
		}
		timestamp, err := uintQuantity(block["timestamp"])
		if err != nil {
			t.Fatal(err)
		}
		if head.Timestamp != nil && timestamp != *head.Timestamp {
			t.Fatalf("chain %d final timestamp %d, want %d", id, timestamp, *head.Timestamp)
		}
		endCheckpoints[strconv.FormatUint(id, 10)] = checkpoint.MustEncode(checkpoint.Block(timestamp, id, height, true))
	}
	fixture := newManagedFiniteFixture(t, backend, build)
	fixture.options.Owned.Storage.Schema = model
	runner, _ := managedStart(t, fixture, ManagedOptions{BuildID: buildID, Historical: runtimeFixtureInput(fixture)})
	result, err := runner.Run(t.Context())
	if err != nil || !result.Ready || !result.Historical.Completed {
		t.Fatalf("run: ready=%t completed=%t err=%v", result.Ready, result.Historical.Completed, err)
	}
	managedClose(t, runner)
	managedInspect(t, fixture, func(db store.Backend) {
		ns := schema.Quote(fixture.options.Owned.Storage.BusinessNamespace)
		states := managedRows(t, db, fmt.Sprintf(`SELECT c.chain_id::text AS chain_id, p.checkpoint AS latest, f.checkpoint AS finalized,
            f.safe_checkpoint AS safe, r.checkpoint AS cursor FROM %[1]s._ponder_go_chains c
            JOIN %[1]s._ponder_go_progress p USING(chain_id) JOIN %[1]s._ponder_go_finalized f USING(chain_id)
            JOIN %[1]s._ponder_go_runtime_cursor r USING(chain_id)`, ns))
		if len(states) != len(heads) {
			t.Fatalf("expected %d durable chain checkpoints, got %v", len(heads), states)
		}
		for _, state := range states {
			chainID, _ := state["chain_id"].(string)
			want, ok := endCheckpoints[chainID]
			if !ok || state["cursor"] != want || state["latest"] != want || state["finalized"] != want || state["safe"] != want {
				t.Fatalf("chain %s durable checkpoints %v, want %s", chainID, state, want)
			}
		}
	})
	return fixture
}
