package store

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
)

func TestAutomaticIndexNames(t *testing.T) {
	const declaration = `{"tables":[{"name":"reading","columns":[{"name":"id","type":"integer","primary":true},{"name":"market_code","property":"marketCode","type":"text"},{"name":"observed_at_height","type":"integer"},{"name":"market_transaction_contract_balance_snapshot","type":"text"}],"indexes":[{"columns":["market_code"]},{"columns":["observed_at_height","market_code"],"unique":true},{"columns":["market_transaction_contract_balance_snapshot","observed_at_height"]}]}]}`
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := sourceBackend(t, ctx, dialect)
			var model schema.Schema
			if err := json.Unmarshal([]byte(declaration), &model); err != nil {
				t.Fatal(err)
			}
			ns := fmt.Sprintf("ponder_go_names_%x", time.Now().UnixNano())
			db, err := New(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = OpenExisting(ctx, b, model, ns, schema.Multichain); err != nil {
				t.Fatal(err)
			}
			longName := "reading_market_transaction_contract_balance_snapshot_observed_at_height_index"
			expected := map[string]string{
				"reading_market_code_index":                    "(market_code)",
				"reading_observed_at_height_market_code_index": "(observed_at_height, market_code)",
				longName[:63]: "(market_transaction_contract_balance_snapshot, observed_at_height)",
			}
			rows, err := b.Query(ctx, "SELECT indexname,indexdef FROM pg_indexes WHERE schemaname=$1 AND tablename='reading' AND indexname<>'reading_pkey'", ns)
			if err != nil || len(rows.Rows) != len(expected) {
				t.Fatalf("catalog: %v, %v", rows.Rows, err)
			}
			for _, row := range rows.Rows {
				name := fmt.Sprint(row["indexname"])
				keys, ok := expected[name]
				if !ok || !strings.HasSuffix(fmt.Sprint(row["indexdef"]), keys) {
					t.Fatalf("unexpected index: %v", row)
				}
			}
			insert := func(id int) error {
				return db.Apply(ctx, event(fmt.Sprint(id), 1, uint64(id)), func(w *Writer) error {
					_, err := w.Indexing().InsertOne(ctx, "reading", Row{"id": id, "marketCode": "ETH", "observed_at_height": 10}, Conflict{})
					return err
				})
			}
			if err := insert(1); err != nil {
				t.Fatal(err)
			}
			if err := insert(2); err == nil || !strings.Contains(err.Error(), "reading_observed_at_height_market_code_index") {
				t.Fatalf("expected the derived unique index in the violation, got %v", err)
			}
		})
	}
}

func TestLifecycleAutomaticIndexName(t *testing.T) {
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := sourceBackend(t, ctx, dialect)
			model := lifecycleSourceModel(false)
			model.Tables[0].Indexes = []schema.Index{{Columns: []string{"balance"}}}
			ns := fmt.Sprintf("ponder_go_life_names_%x", time.Now().UnixNano())
			for range 2 {
				d, err := NewLifecycle(b, model, ns, schema.Multichain, LifecycleOptions{})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = d.Close() })
				if _, err := d.Migrate(ctx, Migration{BuildID: "index-names"}); err != nil {
					t.Fatal(err)
				}
				check := func(want int) {
					t.Helper()
					rows, err := b.Query(ctx, "SELECT 1 FROM pg_indexes WHERE schemaname=$1 AND indexname='account_balance_index'", ns)
					if err != nil || len(rows.Rows) != want {
						t.Fatalf("index count after migration or creation: %v, %v", rows.Rows, err)
					}
				}
				check(0)
				if err := d.Actions().CreateIndexes(ctx); err != nil {
					t.Fatal(err)
				}
				check(1)
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestManagedAutomaticIndexNames(t *testing.T) {
	const col = "market_transaction_contract_balance_snapshot"
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			o, _, open := managedFixture(t, dialect, func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) {
				table := &o.Schema.Tables[0]
				table.Columns = append(table.Columns, schema.Column{Name: col, Type: "text"})
				table.Indexes = []schema.Index{{Columns: []string{"note"}}, {Columns: []string{col, "balance", "note"}}}
			})
			states := multichainInitialStates()
			for attempt := range 2 {
				s, err := open()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { managedTestClose(t, s) })
				check := func(want int) {
					t.Helper()
					long := "account_" + col + "_balance_note_index"
					rows, err := s.businessBackend.Query(ctx, "SELECT indexname FROM pg_indexes WHERE schemaname=$1 AND indexname IN ($2,$3)", o.BusinessNamespace, "account_note_index", long[:63])
					if err != nil || len(rows.Rows) != want {
						t.Fatalf("activation index count: %v, %v", rows.Rows, err)
					}
				}
				check(0)
				if attempt == 0 {
					if err := s.business.InitializeMultichain(ctx, states, func(*Writer, func(uint64) error) error { return nil }); err != nil {
						t.Fatal(err)
					}
				}
				if err := s.managed.Activate(ctx, states); err != nil {
					t.Fatal(err)
				}
				if ready, err := s.managed.Ready(ctx); err != nil || !ready {
					t.Fatalf("ready=%v err=%v", ready, err)
				}
				check(2)
				if err := s.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
