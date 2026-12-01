package schema

import (
	"strings"
	"testing"
)

func TestAutomaticIndexNameValidation(t *testing.T) {
	long := strings.Repeat("x", 55)
	for _, tc := range []struct {
		name    string
		indexes []Index
	}{
		{"duplicate generated name", []Index{{Columns: []string{"balance"}}, {Columns: []string{"balance"}, Unique: true}}},
		{"explicit and generated", []Index{{Name: "account_balance_index", Columns: []string{"address"}}, {Columns: []string{"balance"}}}},
		{"same 63-byte identifier", []Index{{Columns: []string{long + "a"}}, {Columns: []string{long + "b"}}}},
		{"primary key relation", []Index{{Name: "account_pkey", Columns: []string{"balance"}}}},
		{"table relation", []Index{{Name: "account", Columns: []string{"balance"}}}},
		{"empty column list", []Index{{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := account()
			table.Columns = append(table.Columns, Column{Name: long + "a", Type: "text"}, Column{Name: long + "b", Type: "text"})
			table.Indexes = tc.indexes
			if err := (Schema{Tables: []Table{table}}).Validate(Multichain); err == nil {
				t.Fatal("accepted conflicting or empty index declaration")
			}
		})
	}

	table := account()
	table.Indexes = []Index{{Columns: []string{"balance"}}}
	other := account()
	other.Name = "account_balance_index"
	for _, model := range []Schema{
		{Tables: []Table{table, other}},
		{Tables: []Table{other, table}},
		{Tables: []Table{table}, Views: []View{{Name: other.Name, Fields: fields(table), Query: "SELECT * FROM account"}}},
	} {
		if err := model.Validate(Multichain); err == nil || !strings.Contains(err.Error(), "conflicts") {
			t.Fatalf("expected an index and relation name conflict, got %v", err)
		}
	}
}
