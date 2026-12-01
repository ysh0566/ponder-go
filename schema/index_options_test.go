package schema

import (
	"encoding/json"
	"maps"
	"testing"
)

func TestIndexOptions(t *testing.T) {
	table := account()
	invalid := []Index{
		{Columns: []string{"balance"}, Keys: []IndexKey{{Column: "balance"}}},
		{Keys: []IndexKey{{}}},
		{Keys: []IndexKey{{Column: "balance", Expression: "balance+1"}}},
		{Keys: []IndexKey{{Column: "missing"}}},
		{Keys: []IndexKey{{Column: "balance", Order: "sideways"}}},
		{Keys: []IndexKey{{Column: "balance", Nulls: "middle"}}},
		{Keys: []IndexKey{{Column: "balance"}}, Method: "bad method"},
		{Columns: []string{"balance"}, With: IndexStorage{"bad option": "1"}},
		{Columns: []string{"balance"}, With: IndexStorage{"fillfactor": "x\x00"}},
	}
	for _, idx := range invalid {
		table.Indexes = []Index{idx}
		if err := (Schema{Tables: []Table{table}}).Validate(Multichain); err == nil {
			t.Errorf("accepted %+v", idx)
		}
	}
	var i Index
	if err := json.Unmarshal([]byte(`{"with":{"fillfactor":75,"autosummarize":true,"buffering":"auto"}}`), &i); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(i.With, IndexStorage{"fillfactor": "75", "autosummarize": "true", "buffering": "auto"}) {
		t.Fatalf("decoded storage: %v", i.With)
	}
	for _, raw := range []string{`{"with":{"fillfactor":null}}`, `{"with":{"fillfactor":[75]}}`} {
		if err := json.Unmarshal([]byte(raw), &i); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
