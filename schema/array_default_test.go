package schema

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestArrayDefaultDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name, typ string
		value     any
	}{
		{"scalar", "integer[]", 1},
		{"nested list", "integer[]", [][]int{{1, 2}}},
		{"null text byte", "text[]", []string{"a\x00b"}},
		{"null literal byte", "text[]", "{a\x00b}"},
		{"invalid byte element", "bytes[]", []string{"AP8="}},
		{"invalid point", "point[]", [][]int{{1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			table := account()
			table.Columns = append(table.Columns, Column{Name: "samples", Type: tc.typ, Default: tc.value})
			if err := (Schema{Tables: []Table{table}}).Validate(Multichain); err == nil || !strings.Contains(err.Error(), "samples default") {
				t.Fatalf("expected array default validation error, got %v", err)
			}
		})
	}
	for _, input := range []string{
		`{"type":"timestamp[]","default":["unparseable"]}`,
		`{"type":"bytes[]","default":["not base64"]}`,
	} {
		var c Column
		if err := json.Unmarshal([]byte(input), &c); err == nil {
			t.Fatalf("accepted invalid element in %s", input)
		}
	}
}

func TestTableDDLArrayDefault(t *testing.T) {
	table := account()
	table.Columns = append(table.Columns, Column{Name: "samples", Type: "integer[]", Default: []int{1, 2}})
	fromSchema := (Schema{Tables: []Table{table}}).TableDDL(table, "example")
	if fromTable := table.DDL("example"); fromTable != fromSchema || !strings.Contains(fromTable, `"samples" integer[] DEFAULT E'{"1","2"}'`) {
		t.Fatalf("table DDL: %s; schema DDL: %s", fromTable, fromSchema)
	}
}

func TestMultidimensionalDeclarations(t *testing.T) {
	for _, tc := range []struct {
		typ   string
		value any
	}{
		{"integer[][]", [][]int{{1}, {2, 3}}},
		{"integer[][]", []any{nil, []int{2}}},
		{"integer[][][]", [][][]int{{{1}}, {{2, 3}}}},
		{"integer[][]", [][]int{{}, {}}},
	} {
		table := account()
		table.Columns = append(table.Columns, Column{Name: "samples", Type: tc.typ, Default: tc.value})
		if err := (Schema{Tables: []Table{table}}).Validate(Multichain); err == nil {
			t.Fatalf("accepted invalid default %v", tc.value)
		}
	}
	model := Schema{Enums: []Enum{{Name: "color", Values: []string{"red"}}}}
	for _, typ := range []string{"integer", "color"} {
		if _, err := model.SQLType(typ+strings.Repeat("[]", 7), "test"); err == nil {
			t.Fatalf("accepted seven dimensions for %s", typ)
		}
		if sql, err := model.SQLType(typ+strings.Repeat("[]", 6), "test"); err != nil || !strings.HasSuffix(sql, strings.Repeat("[]", 6)) {
			t.Fatal(sql, err)
		}
	}
}
