package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
)

func advancedIndexModel(t *testing.T) schema.Schema {
	t.Helper()
	const declaration = `{"tables":[{"name":"reading","columns":[
		{"name":"id","type":"integer","primary":true},{"name":"label","type":"text"},{"name":"amount","type":"integer"}
	],"indexes":[
		{"name":"reading_hash","columns":["label"],"method":"hash"},
		{"keys":[{"column":"amount","order":"desc","nulls":"last"},{"column":"label","order":"asc","nulls":"first"}],"with":{"fillfactor":75,"deduplicate_items":"off"}},
		{"name":"reading_lower","keys":[{"expression":"lower(label)"}],"unique":true,"where":"id>10"},
		{"keys":[{"expression":"(amount + 1)"},{"column":"id"}]}
	]}]}`
	var model schema.Schema
	if err := json.Unmarshal([]byte(declaration), &model); err != nil {
		t.Fatal(err)
	}
	return model
}

func checkAdvancedIndexCatalog(t *testing.T, ctx context.Context, b Querier, ns string) {
	t.Helper()
	rows, err := b.Query(ctx, "SELECT indexname,indexdef FROM pg_indexes WHERE schemaname=$1 AND tablename='reading' AND indexname<>'reading_pkey'", ns)
	if err != nil || len(rows.Rows) != 4 {
		t.Fatalf("index catalog: %v, %v", rows.Rows, err)
	}
	want := map[string][]string{
		"reading_amount_label_index": {"amount DESC NULLS LAST, label NULLS FIRST", "fillfactor='75'", "deduplicate_items=off"},
		"reading_hash":               {"USING hash (label)"},
		"reading_lower":              {"CREATE UNIQUE INDEX", "lower(label)", "WHERE (id > 10)"},
		"reading__id_index":          {"(amount + 1)", ", id)"},
	}
	for _, row := range rows.Rows {
		name, def := fmt.Sprint(row["indexname"]), fmt.Sprint(row["indexdef"])
		parts, ok := want[name]
		if !ok {
			t.Fatalf("unexpected index: %s", def)
		}
		for _, part := range parts {
			if !strings.Contains(def, part) {
				t.Errorf("catalog definition %q is missing %q", def, part)
			}
		}
	}
}

func TestAdvancedIndexDefinitions(t *testing.T) {
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			b := sourceBackend(t, ctx, dialect)
			model := advancedIndexModel(t)
			ns := fmt.Sprintf("ponder_go_idxopt_%x", time.Now().UnixNano())
			db, err := New(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			checkAdvancedIndexCatalog(t, ctx, b, ns)
			insert := func(id int, label string) error {
				return db.Apply(ctx, event(fmt.Sprint(id), 1, uint64(id)), func(w *Writer) error {
					_, err := w.Indexing().InsertOne(ctx, "reading", Row{"id": id, "label": label}, Conflict{})
					return err
				})
			}
			if err := insert(1, "ALPHA"); err != nil {
				t.Fatal(err)
			}
			if err := insert(11, "alpha"); err != nil {
				t.Fatal(err)
			}
			if err := insert(12, "ALPHA"); err == nil || !strings.Contains(err.Error(), "reading_lower") {
				t.Fatalf("unique expression: %v", err)
			}
			if err := db.Revert(ctx, event("1", 1, 1).Checkpoint); err != nil {
				t.Fatal(err)
			}
			db, err = OpenExisting(ctx, b, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			if err := insert(12, "ALPHA"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedAdvancedIndexes(t *testing.T) {
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			o, _, open := managedFixture(t, dialect, func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) { o.Schema = advancedIndexModel(t) })
			states := multichainInitialStates()
			for attempt := range 2 {
				s, err := open()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { managedTestClose(t, s) })
				if attempt == 0 {
					err = s.business.InitializeMultichain(ctx, states, func(*Writer, func(uint64) error) error { return nil })
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := s.managed.Activate(ctx, states); err != nil {
					t.Fatal(err)
				}
				if ready, err := s.managed.Ready(ctx); err != nil || !ready {
					t.Fatalf("ready=%v err=%v", ready, err)
				}
				checkAdvancedIndexCatalog(t, ctx, s.businessBackend, o.BusinessNamespace)
				if attempt == 1 {
					replaceExpression := func(function string) {
						t.Helper()
						ns := schema.Quote(o.BusinessNamespace)
						if err := s.businessBackend.Exec(ctx, "DROP INDEX "+ns+".reading_lower"); err != nil {
							t.Fatal(err)
						}
						if err := s.businessBackend.Exec(ctx, "CREATE UNIQUE INDEX reading_lower ON "+ns+".reading ("+function+"(label)) WHERE id > 10"); err != nil {
							t.Fatal(err)
						}
					}
					replaceExpression("upper")
					if ready, err := s.managed.Ready(ctx); err == nil || ready {
						t.Fatalf("accepted different expression: ready=%v err=%v", ready, err)
					}
					replaceExpression("lower")
					if ready, err := s.managed.Ready(ctx); err != nil || !ready {
						t.Fatalf("restored expression: ready=%v err=%v", ready, err)
					}
					if err := s.businessBackend.Exec(ctx, "ALTER INDEX "+schema.Quote(o.BusinessNamespace)+".reading_amount_label_index SET (fillfactor=80)"); err != nil {
						t.Fatal(err)
					}
					if ready, err := s.managed.Ready(ctx); err == nil || ready {
						t.Fatalf("accepted different storage options: ready=%v err=%v", ready, err)
					}
				}
				if err := s.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestIndexExpressionFragments(t *testing.T) {
	for _, text := range []string{"lower(label", "amount)", "label;amount", "x\x00y"} {
		if _, err := indexExpression(text); err == nil {
			t.Errorf("accepted malformed expression %q", text)
		}
	}
	for _, text := range []string{"lower((label))", "lower('(;);')", "coalesce(label, $$)$$) /* ) */", "amount + 1 -- )"} {
		if _, err := indexExpression(text); err != nil {
			t.Errorf("expression %q: %v", text, err)
		}
	}
}
