package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

type Index struct {
	Name    string       `json:"name,omitempty"`
	Columns []string     `json:"columns,omitempty"`
	Unique  bool         `json:"unique,omitempty"`
	Where   string       `json:"where,omitempty"`
	Keys    []IndexKey   `json:"keys,omitempty"`
	Method  string       `json:"method,omitempty"`
	With    IndexStorage `json:"with,omitempty"`
}

// IndexKey describes one column or SQL expression in index order.
type IndexKey struct {
	Column     string `json:"column,omitempty"`
	Expression string `json:"expression,omitempty"`
	Order      string `json:"order,omitempty"`
	Nulls      string `json:"nulls,omitempty"`
}

// IndexStorage holds PostgreSQL storage options as text. JSON declarations
// may also supply numeric and boolean option values.
type IndexStorage map[string]string

func (s *IndexStorage) UnmarshalJSON(data []byte) error {
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return err
	}
	if raw == nil {
		*s = nil
		return nil
	}
	result := make(IndexStorage, len(raw))
	for name, value := range raw {
		switch value.(type) {
		case string, bool, json.Number:
			result[name] = fmt.Sprint(value)
		default:
			return fmt.Errorf("index storage option %q requires a string, number or boolean", name)
		}
	}
	*s = result
	return nil
}

func (i Index) OrderedKeys() []IndexKey {
	if len(i.Keys) != 0 {
		return i.Keys
	}
	keys := make([]IndexKey, len(i.Columns))
	for n, column := range i.Columns {
		keys[n].Column = column
	}
	return keys
}

// NameFor returns the SQL identifier before PostgreSQL applies its 63-byte limit.
// The pinned builder contributes an empty component for an expression.
func (i Index) NameFor(table string) string {
	if i.Name != "" {
		return i.Name
	}
	columns := i.Columns
	if len(i.Keys) != 0 {
		columns = make([]string, len(i.Keys))
		for n, k := range i.Keys {
			columns[n] = k.Column
		}
	}
	return table + "_" + strings.Join(columns, "_") + "_index"
}

func (i Index) AccessMethod() string {
	if i.Method == "" {
		return "btree"
	}
	return strings.ToLower(i.Method)
}

// Ordering returns the effective PostgreSQL sort direction and null placement.
func (k IndexKey) Ordering() (descending, nullsFirst bool) {
	descending = strings.EqualFold(k.Order, "desc")
	return descending, strings.EqualFold(k.Nulls, "first") || (k.Nulls == "" && descending)
}

func (i Index) validate(cols map[string]Column) error {
	if len(i.Keys) != 0 && len(i.Columns) != 0 {
		return fmt.Errorf("index must use either keys or columns")
	}
	keys := i.OrderedKeys()
	if len(keys) == 0 {
		return fmt.Errorf("index requires at least one column or expression")
	}
	if !Identifier(i.AccessMethod()) {
		return fmt.Errorf("invalid index access method %q", i.Method)
	}
	for _, key := range keys {
		if (key.Column == "" && strings.TrimSpace(key.Expression) == "") || (key.Column != "" && key.Expression != "") {
			return fmt.Errorf("index key requires exactly one column or expression")
		}
		if key.Column != "" {
			if _, ok := cols[key.Column]; !ok {
				return fmt.Errorf("index references missing column.")
			}
		}
		switch strings.ToLower(key.Order) {
		case "", "asc", "desc":
		default:
			return fmt.Errorf("invalid index sort order %q", key.Order)
		}
		switch strings.ToLower(key.Nulls) {
		case "", "first", "last":
		default:
			return fmt.Errorf("invalid index null placement %q", key.Nulls)
		}
	}
	for k, v := range i.With {
		if !Identifier(k) || strings.IndexByte(v, 0) >= 0 {
			return fmt.Errorf("invalid index storage option %q", k)
		}
	}
	return nil
}
