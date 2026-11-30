//go:build simulation

package runtime

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/config"
	"github.com/ysh0566/ponder-go/events"
	"github.com/ysh0566/ponder-go/indexing"
	"github.com/ysh0566/ponder-go/rpc"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type paintBlock struct {
	Number, Timestamp uint64
	Hash              string
	Logs              []Log
	Calls             []struct{ To, Data, Result string }
}

func scanPaintHistory(t *testing.T, path string, visit func(paintBlock)) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	lines := bufio.NewScanner(reader)
	lines.Buffer(make([]byte, 65536), 16<<20)
	var previous uint64
	for lines.Scan() {
		var block paintBlock
		if err := json.Unmarshal(lines.Bytes(), &block); err != nil {
			t.Fatal(err)
		}
		if block.Number <= previous || len(block.Logs) == 0 {
			t.Fatalf("invalid historical block %d", block.Number)
		}
		previous = block.Number
		visit(block)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
}

func (b paintBlock) eventBlock() (simulationEventBlock, error) {
	header := Block{Number: Hex(b.Number), Timestamp: Hex(b.Timestamp), Hash: b.Hash}
	result := simulationEventBlock{Header: header, Logs: b.Logs}
	var previous string
	for i := range result.Logs {
		log := &result.Logs[i]
		log.BlockHash, log.BlockNumber = header.Hash, header.Number
		if log.TransactionHash != previous {
			idx, err := Number(log.TransactionIndex)
			if err != nil {
				return result, err
			}
			result.Transactions = append(result.Transactions, events.Object{"hash": log.TransactionHash, "transactionIndex": idx, "status": "0x1"})
			previous = log.TransactionHash
		}
	}
	return result, nil
}

func paintTableDigest(t *testing.T, db *store.Store, table schema.Table) (string, string) {
	t.Helper()
	keys := slices.Clone(table.PrimaryKey)
	var cols, order []string
	for _, col := range table.Columns {
		cols = append(cols, schema.Quote(col.Name)+"::text")
		if col.Primary {
			keys = append(keys, col.Name)
		}
	}
	for _, key := range keys {
		order = append(order, schema.Quote(key)+`::text COLLATE "C"`)
	}
	query := "SELECT count(*)::text AS count, encode(sha256(convert_to(coalesce(string_agg(json_build_array(" +
		strings.Join(cols, ", ") + ")::text, chr(10) ORDER BY " + strings.Join(order, ", ") + "), ''), 'UTF8')), 'hex') AS sha256 FROM " + schema.Quote(table.Name)
	got, err := db.QueryReadOnly(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Rows) != 1 {
		t.Fatalf("invalid digest for %s: %v", table.Name, got.Rows)
	}
	return got.Rows[0]["count"].(string), got.Rows[0]["sha256"].(string)
}

func TestSimulationBasePaint(t *testing.T) {
	root := filepath.Join("..", "parity", "simulation", "basepaint")
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	source := read("config.json")
	cfg, err := config.ParseSourceConfiguration(source)
	if err != nil {
		t.Fatal(err)
	}
	var declarations struct {
		Contracts map[string]struct {
			Address string
			ABI     json.RawMessage
		}
	}
	if err := json.Unmarshal(source, &declarations); err != nil {
		t.Fatal(err)
	}
	contracts := map[string]paintContract{}
	for name, decl := range declarations.Contracts {
		parsed, err := abi.Parse(string(decl.ABI))
		if err != nil {
			t.Fatal(err)
		}
		contracts[name] = paintContract{decl.Address, parsed}
	}
	var model schema.Schema
	if err := json.Unmarshal(read("schema.json"), &model); err != nil {
		t.Fatal(err)
	}
	var ref struct {
		Blocks, Logs, Reads int
		CallbackCounts      map[string]int
		CallbackSHA256      string
		Tables              map[string]struct{ Count, SHA256 string }
	}
	if err := json.Unmarshal(read("reference.json"), &ref); err != nil {
		t.Fatal(err)
	}
	if len(model.Tables) != 8 || len(ref.Tables) != 8 || len(ref.CallbackCounts) != 7 || ref.Blocks != 62641 || ref.Logs != 98495 || ref.Reads != 2789 {
		t.Fatal("incomplete BasePaint history reference")
	}
	path := filepath.Join(root, "blocks.ndjson.gz")
	calls := map[string]compactMetadata{}
	scanPaintHistory(t, path, func(b paintBlock) {
		for _, c := range b.Calls {
			height := Hex(b.Number)
			key := strings.Join([]string{height, c.To, c.Data}, "/")
			if _, exists := calls[key]; exists {
				t.Fatalf("duplicate historical read %s", key)
			}
			calls[key] = compactMetadata{Height: height, To: c.To, Data: c.Data, Result: c.Result}
		}
	})
	if len(calls) != ref.Reads {
		t.Fatalf("captured %d historical reads", len(calls))
	}
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			db := simulationStore(t, dialect, model, schema.Multichain)
			used := map[string]bool{}
			counts := map[string]int{}
			digest := sha256.New()
			record := func(name, id, tx string) { counts[name]++; fmt.Fprintf(digest, "%s\t%s\t%s\n", id, name, tx) }
			var handlers []config.SourceIndexingFunction
			for _, name := range []string{"BasePaint:setup", "BasePaintBrush:Transfer", "BasePaint:Started", "BasePaint:Painted", "BasePaint:ArtistsEarned", "BasePaint:ArtistWithdraw", "BasePaint:TransferSingle", "BasePaint:TransferBatch"} {
				contract, _, _ := strings.Cut(name, ":")
				handlers = append(handlers, config.SourceIndexingFunction{Name: name, Fn: paintHandler(name, contracts[contract], record)})
			}
			options := config.SourceBuildOptions{RPCTransports: map[string]rpc.TransportFunc{"base": compactTransport(calls, used)}}
			compiled, err := config.BuildRuntimeSourceIndexing(t.Context(), cfg, options, handlers)
			if err != nil {
				t.Fatal(err)
			}
			g := compiled.Executable()
			scope, release, err := g.AcquireSession()
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			build := indexing.Build{Chains: g.Chains, Contracts: g.Contracts, IndexingFunctions: g.IndexingFunctions, EventCallbacks: g.EventCallbacks, SetupCallbacks: g.SetupCallbacks, FilterSession: scope}
			requesters, err := compiled.NewRuntimeRequesters()
			if err != nil {
				t.Fatal(err)
			}
			clients, err := indexing.NewClientSet(build.Chains, requesters)
			if err != nil {
				t.Fatal(err)
			}
			defer clients.Close(context.Background())
			var blocks, logs int
			chunk := make([]paintBlock, 0, 512)
			apply := func() {
				t.Helper()
				if len(chunk) == 0 {
					return
				}
				last := chunk[len(chunk)-1]
				cp := checkpoint.Block(last.Timestamp, 8453, last.Number, true)
				err := db.Apply(t.Context(), store.Event{ID: "paint-" + Hex(last.Number), Checkpoint: cp}, func(w *store.Writer) error {
					state := &indexing.ErrorState{}
					service, err := indexing.NewService(indexing.Options{Build: build, Database: indexing.NewDatabase(w.Indexing(), state), Clients: clients, Errors: state})
					if err != nil {
						return err
					}
					if blocks == 0 {
						if err := service.ProcessSetupEvents(t.Context()); err != nil {
							return err
						}
					}
					for _, b := range chunk {
						block, err := b.eventBlock()
						if err != nil {
							return err
						}
						decoded, err := block.decode(build.Chains[0], 8453, build.EventCallbacks[0])
						if err != nil {
							return err
						}
						if err := service.ProcessHistoricalEvents(t.Context(), decoded, nil); err != nil {
							return fmt.Errorf("Base block %d: %w", b.Number, err)
						}
						blocks++
						logs += len(b.Logs)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := db.Finalize(t.Context(), cp); err != nil {
					t.Fatal(err)
				}
				clear(chunk)
				chunk = chunk[:0]
			}
			scanPaintHistory(t, path, func(b paintBlock) {
				chunk = append(chunk, b)
				if len(chunk) == cap(chunk) {
					apply()
				}
			})
			apply()
			if blocks != ref.Blocks || logs != ref.Logs || len(used) != ref.Reads {
				t.Fatalf("processed %d blocks, %d logs, %d reads", blocks, logs, len(used))
			}
			if !maps.Equal(counts, ref.CallbackCounts) || fmt.Sprintf("%x", digest.Sum(nil)) != ref.CallbackSHA256 {
				t.Fatalf("callback transcript differs: %v, %x", counts, digest.Sum(nil))
			}
			for _, table := range model.Tables {
				want := ref.Tables[table.Name]
				n, sum := paintTableDigest(t, db, table)
				if n != want.Count || sum != want.SHA256 {
					t.Errorf("%s has %s rows SHA256 %s, want %s rows SHA256 %s", table.Name, n, sum, want.Count, want.SHA256)
				}
			}
		})
	}
}
