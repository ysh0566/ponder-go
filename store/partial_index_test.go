package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ysh0566/ponder-go/schema"
)

func TestPartialUniqueIndex(t *testing.T) {
	const modelJSON = `{"tables":[{"name":"reading","columns":[{"name":"id","type":"integer","primary":true},{"name":"label","type":"text"}],"indexes":[{"name":"reading_positive","columns":["label"],"unique":true,"where":"id > 10"}]}]}`
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			backend := sourceBackend(t, ctx, dialect)
			var model schema.Schema
			if err := json.Unmarshal([]byte(modelJSON), &model); err != nil {
				t.Fatal(err)
			}
			ns := fmt.Sprintf("ponder_go_partial_%x", time.Now().UnixNano())
			s, err := New(ctx, backend, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			insert := func(id int) error {
				return s.Apply(ctx, event(fmt.Sprint(id), 1, uint64(id)), func(w *Writer) error {
					_, err := w.Indexing().InsertOne(ctx, "reading", Row{"id": id, "label": "same"}, Conflict{})
					return err
				})
			}
			for _, id := range []int{2, 3, 11} {
				if err := insert(id); err != nil {
					t.Fatalf("insert %d: %v", id, err)
				}
			}
			if err := insert(12); err == nil || !strings.Contains(err.Error(), "duplicate key") {
				t.Fatalf("expected unique violation for row 12, got %v", err)
			}
			if err := s.Revert(ctx, event("3", 1, 3).Checkpoint); err != nil {
				t.Fatal(err)
			}
			s, err = New(ctx, backend, model, ns, schema.Multichain)
			if err != nil {
				t.Fatal(err)
			}
			if err := insert(12); err != nil {
				t.Fatalf("rollback must free the in-predicate label: %v", err)
			}
			var changed schema.Schema
			if err := json.Unmarshal([]byte(strings.Replace(modelJSON, "id > 10", "id > 20", 1)), &changed); err != nil {
				t.Fatal(err)
			}
			var mismatch *MigrationError
			if _, err := OpenExisting(ctx, backend, changed, ns, schema.Multichain); !errors.As(err, &mismatch) {
				t.Fatalf("reopen with a different index predicate: %v", err)
			}
		})
	}
}

func TestPartialIndexInvalidPredicate(t *testing.T) {
	ctx := t.Context()
	s := &Store{Namespace: "ponder_go_partial"}
	for _, predicate := range []string{" ", "label IS", "true); SELECT (true", "true\x00"} {
		idx := schema.Index{Name: "partial_idx", Columns: []string{"label"}, Where: predicate}
		// A malformed predicate must fail before a transaction is used.
		if err := s.createIndex(ctx, nil, "reading", idx, true); err == nil || !strings.Contains(err.Error(), "partial_idx predicate") {
			t.Errorf("predicate %q: %v", predicate, err)
		}
	}
}

func TestManagedPartialIndex(t *testing.T) {
	for _, dialect := range []string{"postgres", "pglite"} {
		t.Run(dialect, func(t *testing.T) {
			ctx := t.Context()
			o, _, open := managedFixture(t, dialect, func(o *IndependentStorageOptions, _ *ManagedFiniteOptions) {
				o.Schema.Tables[0].Indexes = []schema.Index{{Name: "managed_note_idx", Columns: []string{"note"}, Unique: true, Where: "balance > 10"}}
			})
			s, err := open()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { managedTestClose(t, s) }()
			states := multichainInitialStates()
			if err := s.business.InitializeMultichain(ctx, states, func(w *Writer, attribute func(uint64) error) error {
				if err := attribute(1); err != nil {
					return err
				}
				for _, amount := range []string{"2", "3", "11"} {
					if err := w.Write(ctx, "account", Row{"id": amount, "balance": amount, "note": "same"}, Insert); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			activate := func() {
				t.Helper()
				if err := s.managed.Activate(ctx, states); err != nil {
					t.Fatal(err)
				}
				if ready, err := s.managed.Ready(ctx); err != nil || !ready {
					t.Fatalf("ready=%v err=%v", ready, err)
				}
			}
			activate()
			if err := s.Close(ctx); err != nil {
				t.Fatal(err)
			}
			reopened, err := open()
			if err != nil {
				t.Fatal(err)
			}
			s = reopened
			activate()
			// Replace the index with another partial index with the same name
			// and keys. The recorded catalog definition includes the predicate.
			b := s.businessBackend
			if err := b.Exec(ctx, "DROP INDEX "+schema.Quote(o.BusinessNamespace)+".managed_note_idx"); err != nil {
				t.Fatal(err)
			}
			if err := b.Exec(ctx, "CREATE UNIQUE INDEX managed_note_idx ON "+schema.Quote(o.BusinessNamespace)+".account(note) WHERE balance > 20"); err != nil {
				t.Fatal(err)
			}
			if ready, err := s.managed.Ready(ctx); err == nil || ready {
				t.Fatalf("accepted a changed predicate: ready=%v err=%v", ready, err)
			}
		})
	}
}
