//go:build simulation && erc20forkarchive

package runtime

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

// The pinned simulator preserves all other header fields when publishing its empty sibling.
func erc20FullBlocks(directory string) func(Block, string, bool) (json.RawMessage, error) {
	return func(want Block, empty string, full bool) (json.RawMessage, error) {
		n, err := Number(want.Number)
		if err != nil {
			return nil, err
		}
		file, err := os.Open(filepath.Join(directory, fmt.Sprintf("%d-block.json.gz", n)))
		if err != nil {
			return nil, err
		}
		defer file.Close()
		reader, err := gzip.NewReader(file)
		if err != nil {
			return nil, err
		}
		defer reader.Close()
		raw, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		var header struct{ Number, Hash, ParentHash, Timestamp, LogsBloom string }
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, err
		}
		if header.Number != want.Number || header.Hash != want.Hash || header.ParentHash != want.ParentHash || header.Timestamp != want.Timestamp || (want.LogsBloom != "" && header.LogsBloom != want.LogsBloom) {
			return nil, fmt.Errorf("full RPC block differs at %d", n)
		}
		if empty == "" && full {
			return raw, nil
		}
		var block map[string]json.RawMessage
		if err := json.Unmarshal(raw, &block); err != nil {
			return nil, err
		}
		if empty != "" {
			block["hash"], _ = json.Marshal(empty)
			block["logsBloom"], _ = json.Marshal("0x" + strings.Repeat("0", 512))
			block["transactions"] = json.RawMessage("[]")
		} else {
			var txs []struct{ Hash string }
			if err := json.Unmarshal(block["transactions"], &txs); err != nil {
				return nil, err
			}
			hashes := make([]string, len(txs))
			for i, tx := range txs {
				hashes[i] = tx.Hash
			}
			block["transactions"], _ = json.Marshal(hashes)
		}
		return json.Marshal(block)
	}
}

func TestSimulationReferenceERC20DeepFork(t *testing.T) {
	type head struct {
		Height uint64
		Hash   string
	}
	var deep struct {
		Ordering                      schema.Ordering
		UnfinalizedBlocks, Ancestor   uint64
		CacheRPCRequests              bool
		Publications                  []head
		Previous, Alternate, Restored head
		CanonicalReplacementHash      string
		PreviousIDs, RestoredIDs      []string
		Snapshots                     map[uint64]erc20Snapshot
	}
	readERC20ForkData(t, "deep-fork.json", &deep)
	if deep.Ordering != schema.Multichain || deep.UnfinalizedBlocks != 100 || !deep.CacheRPCRequests ||
		deep.Alternate.Height != deep.Ancestor+1 || deep.Previous.Height-deep.Ancestor != 5 ||
		deep.Restored.Height <= deep.Previous.Height || len(deep.PreviousIDs) != 11 || len(deep.Snapshots) != 3 || len(deep.RestoredIDs) != 26 || len(deep.Publications) != 5 ||
		deep.Publications[2] != deep.Previous || deep.Publications[3] != deep.Alternate || deep.Publications[4] != deep.Restored {
		t.Fatal("incomplete published deep fork")
	}
	directory := os.Getenv("PONDER_ERC20_FORK_RPC_ARCHIVE")
	if !filepath.IsAbs(directory) {
		t.Fatal("set PONDER_ERC20_FORK_RPC_ARCHIVE to the captured full-block directory")
	}
	var canonical struct {
		Hash         string
		Transactions []struct{ Hash string }
	}
	readSimulationGzip(t, filepath.Join(directory, fmt.Sprintf("%d-block.json.gz", deep.Alternate.Height)), &canonical)
	if canonical.Hash != deep.CanonicalReplacementHash || len(canonical.Transactions) == 0 {
		t.Fatal("missing canonical transactions at the fork height")
	}
	wantTransactions := make([]string, len(canonical.Transactions))
	for i, tx := range canonical.Transactions {
		wantTransactions[i] = tx.Hash
	}
	slices.Sort(wantTransactions)
	// BlockPi returned the same 133 hashes by canonical block hash as the full RPC capture.
	const canonicalTransactionsSHA = "5e42036bf90ad4619a0ec0c693e710871080c2807d576bc9be747037074ff5a5"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(wantTransactions, "\n"))))
	if len(wantTransactions) != 133 || digest != canonicalTransactionsSHA {
		t.Fatalf("canonical fork-height transaction list: got %d hashes with SHA-256 %s", len(wantTransactions), digest)
	}
	schedule := erc20ForkSettings{
		Ordering: deep.Ordering, ReorgWindow: 180, CacheRPCRequests: deep.CacheRPCRequests,
		cacheFrom: deep.Ancestor - 1, fullBlock: erc20FullBlocks(directory),
		Forks: []erc20Fork{{Height: deep.Alternate.Height, CanonicalHash: canonical.Hash, EmptyHash: deep.Alternate.Hash}},
	}
	schedule.checkCache = func(t *testing.T, db *store.Store, stage erc20ForkStage) {
		t.Helper()
		// The displaced canonical tip and its empty replacement share the same ancestor.
		if stage.height != deep.Previous.Height && stage.height != deep.Restored.Height && stage.emptyHash == "" {
			return
		}
		cache, err := db.EnableProtocolCache(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if stage.emptyHash != "" {
			rows, err := cache.Rows(t.Context(), "blocks", 1, stage.height, deep.Previous.Height)
			if err != nil || len(rows.Rows) != 1 {
				t.Fatalf("replacement cache: %d block rows, %v", len(rows.Rows), err)
			}
			var b struct{ Hash string }
			if err := json.Unmarshal([]byte(rows.Rows[0]["row"].(string)), &b); err != nil || b.Hash != stage.emptyHash {
				t.Fatalf("cached replacement %s, want %s: %v", b.Hash, stage.emptyHash, err)
			}
			for _, table := range []string{"logs", "transactions"} {
				rows, err := cache.Rows(t.Context(), table, 1, stage.height, deep.Previous.Height)
				if err != nil || len(rows.Rows) != 0 {
					t.Fatalf("displaced %s: %d cache rows, %v", table, len(rows.Rows), err)
				}
			}
		} else {
			transactions, err := cache.Rows(t.Context(), "transactions", 1, deep.Alternate.Height, deep.Alternate.Height)
			if err != nil {
				t.Fatal(err)
			}
			hashes := make([]string, 0, len(transactions.Rows))
			for _, row := range transactions.Rows {
				var tx struct {
					Hash      string
					BlockHash string `json:"block_hash"`
				}
				if err := json.Unmarshal([]byte(row["row"].(string)), &tx); err != nil || tx.BlockHash != canonical.Hash {
					t.Fatalf("cached transaction at fork height: %v, %v", tx, err)
				}
				hashes = append(hashes, tx.Hash)
			}
			slices.Sort(hashes)
			if !slices.Equal(hashes, wantTransactions) {
				t.Fatalf("cached transactions differ at %d (%d hashes, want %d)", deep.Alternate.Height, len(hashes), len(wantTransactions))
			}
			rows, err := cache.Rows(t.Context(), "logs", 1, deep.Alternate.Height, stage.height)
			if err != nil || len(rows.Rows) != len(stage.ids) {
				t.Fatalf("canonical logs: %d cache rows, want %d: %v", len(rows.Rows), len(stage.ids), err)
			}
		}
	}
	before := []erc20ForkStage{{height: deep.Ancestor, want: deep.Snapshots[deep.Ancestor]}}
	for _, published := range deep.Publications[:2] {
		before = append(before, erc20ForkStage{height: published.Height, wantHash: published.Hash})
	}
	before = append(before, erc20ForkStage{height: deep.Previous.Height, wantHash: deep.Previous.Hash, want: deep.Snapshots[deep.Previous.Height], ids: deep.PreviousIDs},
		erc20ForkStage{height: deep.Alternate.Height, emptyHash: deep.Alternate.Hash, want: deep.Snapshots[deep.Ancestor], removedThrough: deep.Previous.Height})
	after := []erc20ForkStage{{height: deep.Restored.Height, wantHash: deep.Restored.Hash, want: deep.Snapshots[deep.Restored.Height], ids: deep.RestoredIDs}}

	replayERC20Forks(t, schedule, before, after, func(n uint64) bool { return n > deep.Ancestor && n <= deep.Restored.Height })
}
