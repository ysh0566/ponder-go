//go:build simulation && uniswaparchive

package runtime

import (
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/ysh0566/ponder-go/abi"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/store"
)

type v4BenchmarkWindow struct {
	From, To                         uint64
	BlocksWithLogs, Initialize, Swap int
	SHA256, FirstParent, LastHash    string
}

type v4BenchmarkDigest struct {
	Rows   int
	SHA256 string
}

func readV4BenchmarkJSON(t *testing.T, path string, target any) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, target); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

type v4BenchmarkWriter struct {
	conn       *pgx.Conn
	tables     map[string]schema.Table
	batch      map[string][][]any
	swapHash   hash.Hash
	swapQuery  string
	swaps      int
	previousID string
}

// Read the same compact, column-name-ordered JSON as the independent reference.
func v4BenchmarkRowQuery(table schema.Table, key string) string {
	cols := slices.Clone(table.Columns)
	slices.SortFunc(cols, func(a, b schema.Column) int { return strings.Compare(a.Name, b.Name) })
	fields := make([]string, 0, len(cols))
	order := schema.Quote(key)
	for _, col := range cols {
		name := schema.Quote(col.Name)
		expr := name
		switch col.Type {
		case "hex":
			expr = "lower(" + name + ")"
			if col.Name == key {
				order = expr
			}
		case "bigint":
			expr += "::text"
		}
		fields = append(fields, expr+" AS "+name)
	}
	return "SELECT row_to_json(r)::text FROM (SELECT " + strings.Join(fields, ", ") +
		" FROM pg_temp." + schema.Quote(table.Name) + " ORDER BY " + order + ` COLLATE "C") r`
}

func hashV4BenchmarkRows(t *testing.T, conn *pgx.Conn, query string, digest hash.Hash) int {
	t.Helper()
	rows, err := conn.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		io.WriteString(digest, row)
		io.WriteString(digest, "\n")
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return count
}

func (w *v4BenchmarkWriter) appendRow(t *testing.T, name string, row store.Row) {
	t.Helper()
	table := w.tables[name]
	if len(row) != len(table.Columns) {
		t.Fatalf("%s: handler returned %d fields for %d columns", name, len(row), len(table.Columns))
	}
	values := make([]any, len(table.Columns))
	for i, col := range table.Columns {
		value := row[cmp.Or(col.Property, col.Name)]
		if value == nil {
			t.Fatalf("missing %s.%s", name, col.Name)
		}
		if n, ok := value.(*big.Int); ok {
			value = pgtype.Numeric{Int: n, Valid: true}
		}
		values[i] = value
	}
	w.batch[name] = append(w.batch[name], values)
	if len(w.batch["pool"])+len(w.batch["swap"]) >= 4096 {
		w.flush(t)
	}
}

func (w *v4BenchmarkWriter) flush(t *testing.T) {
	t.Helper()
	swapCount := len(w.batch["swap"])
	for name, rows := range w.batch {
		if len(rows) == 0 {
			continue
		}
		var columns []string
		for _, col := range w.tables[name].Columns {
			columns = append(columns, col.Name)
		}
		n, err := w.conn.CopyFrom(t.Context(), pgx.Identifier{"pg_temp", name}, columns, pgx.CopyFromRows(rows))
		if err != nil || n != int64(len(rows)) {
			t.Fatalf("copy %s: wrote %d of %d rows: %v", name, n, len(rows), err)
		}
		clear(rows)
		w.batch[name] = rows[:0]
	}
	if swapCount == 0 {
		return
	}
	n := hashV4BenchmarkRows(t, w.conn, w.swapQuery, w.swapHash)
	if n != swapCount {
		t.Fatalf("read %d swaps after writing %d", n, swapCount)
	}
	w.swaps += n
	// Swap keys increase across the whole input. Pools stay until the final
	// primary-key scan because their IDs are independent of log order.
	if _, err := w.conn.Exec(t.Context(), "TRUNCATE pg_temp.swap"); err != nil {
		t.Fatal(err)
	}
}

func (w *v4BenchmarkWriter) replayWindow(t *testing.T, dir string, chain uint64, win v4BenchmarkWindow, events map[string]abi.Event) {
	t.Helper()
	name := fmt.Sprintf("%d-%d.jsonl.gz", win.From, win.To)
	file, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stream, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	digest := sha256.New()
	in := json.NewDecoder(io.TeeReader(stream, digest))
	var boundaries json.RawMessage
	if err := in.Decode(&boundaries); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	number := func(raw json.RawMessage) uint64 {
		n, err := strconv.ParseUint(string(raw), 10, 64)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return n
	}
	blocks, pools, swaps := 0, 0, 0
	for {
		var block [4]json.RawMessage
		err := in.Decode(&block)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		height, timestamp := number(block[0]), number(block[2])
		if height < win.From || height > win.To {
			t.Fatalf("%s: unexpected height %d", name, height)
		}
		var logs [][5]json.RawMessage
		if err := json.Unmarshal(block[3], &logs); err != nil {
			t.Fatal(err)
		}
		blocks++
		for _, entry := range logs {
			var topics []string
			var data string
			if err := json.Unmarshal(entry[3], &topics); err != nil || len(topics) == 0 {
				t.Fatalf("%s: invalid log topics at %d", name, height)
			}
			if err := json.Unmarshal(entry[4], &data); err != nil {
				t.Fatal(err)
			}
			ev, ok := events[topics[0]]
			if !ok {
				t.Fatalf("%s: unexpected event at %d: %s", name, height, topics[0])
			}
			args, err := abi.DecodeEventLog(ev, topics, data)
			if err != nil {
				t.Fatal(err)
			}
			id, err := checkpoint.Encode(checkpoint.Checkpoint{BlockTimestamp: timestamp, ChainID: chain, BlockNumber: height,
				TransactionIndex: number(entry[1]), EventType: checkpoint.Logs, EventIndex: number(entry[0])})
			if err != nil || id <= w.previousID {
				t.Fatalf("%s: invalid or out-of-order checkpoint %q after %q: %v", name, id, w.previousID, err)
			}
			w.previousID = id
			table, row, err := simulationPoolManagerRow(Event{ID: id, Name: "PoolManager:" + ev.Name, Args: args}, chain)
			if err != nil {
				t.Fatal(err)
			}
			w.appendRow(t, table, row)
			if table == "pool" {
				pools++
			} else {
				swaps++
			}
		}
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != win.SHA256 || blocks != win.BlocksWithLogs || pools != win.Initialize || swaps != win.Swap {
		t.Fatalf("input %s: SHA-256 %x, %d nonempty blocks, %d pools, %d swaps differ from manifest", name, digest.Sum(nil), blocks, pools, swaps)
	}
}

func TestUniswapV4BenchmarkBusinessRows(t *testing.T) {
	root := filepath.Join("..", "parity")
	var config struct {
		Contracts map[string]struct{ ABI []abi.Event }
	}
	readV4BenchmarkJSON(t, filepath.Join(root, "simulation/uniswap-v4/config.json"), &config)
	events := make(map[string]abi.Event)
	for _, ev := range config.Contracts["PoolManager"].ABI {
		if ev.Type == "event" && (ev.Name == "Initialize" || ev.Name == "Swap") {
			events[abi.EventSelector(ev)] = ev
		}
	}
	var model schema.Schema
	readV4BenchmarkJSON(t, filepath.Join(root, "simulation/uniswap-v4/schema.json"), &model)
	for i := range model.Tables {
		table := &model.Tables[i]
		if table.Name == "swap" {
			// The benchmark isolates the chains and keys swaps by (id, chain_id).
			table.PrimaryKey = []string{"id", "chain_id"}
			for j := range table.Columns {
				if table.Columns[j].Name == "id" {
					table.Columns[j].Primary = false
					table.Columns[j].NotNull = true
				}
			}
		}
	}
	if err := model.Validate(schema.Isolated); err != nil {
		t.Fatal(err)
	}
	var reference struct {
		Uniswap map[string]map[string]v4BenchmarkDigest
	}
	readV4BenchmarkJSON(t, filepath.Join(root, "runs/native-benchmark-reference-rows/results.json"), &reference)
	for _, network := range []struct {
		name           string
		id, start, end uint64
	}{
		{"ethereum", 1, 21_700_000, 22_500_000},
		{"unichain", 130, 0, 15_500_000},
		{"optimism", 10, 131_000_000, 136_000_000},
		{"base", 8453, 25_500_000, 28_500_000},
	} {
		chain := network.name
		t.Run(chain, func(t *testing.T) {
			dir, url := os.Getenv("UNISWAP_"+strings.ToUpper(chain)+"_ARCHIVE"), os.Getenv("PONDER_TEST_POSTGRES")
			if dir == "" || url == "" {
				t.Fatal("set the chain's archive directory and PONDER_TEST_POSTGRES")
			}
			var manifest struct {
				ChainID uint64
				Windows []v4BenchmarkWindow
			}
			readV4BenchmarkJSON(t, filepath.Join(root, "runs/native-uniswap-"+chain+"-input/manifest.json"), &manifest)
			windows := manifest.Windows
			if manifest.ChainID != network.id || len(windows) == 0 || windows[0].From != network.start || windows[len(windows)-1].To != network.end {
				t.Fatal("manifest does not cover the configured chain and benchmark range")
			}
			conn, err := pgx.Connect(t.Context(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			w := v4BenchmarkWriter{conn: conn, tables: map[string]schema.Table{}, batch: map[string][][]any{}, swapHash: sha256.New()}
			for _, table := range model.Tables {
				w.tables[table.Name] = table
				if _, err := conn.Exec(t.Context(), model.TableDDL(table, "pg_temp")); err != nil {
					t.Fatal(err)
				}
			}
			w.swapQuery = v4BenchmarkRowQuery(w.tables["swap"], "id")
			for i, win := range windows {
				if i > 0 && (windows[i-1].To+1 != win.From || windows[i-1].LastHash != win.FirstParent) {
					t.Fatalf("discontinuous source window at %d", win.From)
				}
				w.replayWindow(t, dir, manifest.ChainID, win, events)
			}
			w.flush(t)
			poolHash := sha256.New()
			pools := hashV4BenchmarkRows(t, conn, v4BenchmarkRowQuery(w.tables["pool"], "pool_id"), poolHash)
			actual := map[string]v4BenchmarkDigest{
				"pool": {Rows: pools, SHA256: fmt.Sprintf("%x", poolHash.Sum(nil))},
				"swap": {Rows: w.swaps, SHA256: fmt.Sprintf("%x", w.swapHash.Sum(nil))},
			}
			for name, result := range actual {
				want := reference.Uniswap[strconv.FormatUint(manifest.ChainID, 10)][name]
				if result != want {
					t.Errorf("%s: got %+v, want %+v", name, result, want)
				}
				t.Logf("%s: %d rows, SHA-256 %s", name, result.Rows, result.SHA256)
			}
		})
	}
}
