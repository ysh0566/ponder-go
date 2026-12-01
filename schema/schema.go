// Package schema describes native Go onchain tables and validates Ponder restrictions.
package schema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"
)

type Ordering string

const (
	Multichain Ordering = "multichain"
	Omnichain  Ordering = "omnichain"
	Isolated   Ordering = "experimental_isolated"
)

// GoColumnCodec names a domain type and its orm.ColumnCodec in the generated
// model package. Column.Type continues to select the database storage type.
type GoColumnCodec struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type Column struct {
	Name                string                 `json:"name"`
	Property            string                 `json:"property,omitempty"`
	Type                string                 `json:"type"`
	Mode                string                 `json:"mode,omitempty"`
	Length              *int                   `json:"length,omitempty"`
	Precision           *int                   `json:"precision,omitempty"`
	Scale               *int                   `json:"scale,omitempty"`
	Fields              string                 `json:"fields,omitempty"` // PostgreSQL interval field range.
	WithTimezone        bool                   `json:"withTimezone,omitempty"`
	GoCodec             *GoColumnCodec         `json:"goCodec,omitempty"`
	Primary             bool                   `json:"primary,omitempty"`
	NotNull             bool                   `json:"notNull,omitempty"`
	Unique              bool                   `json:"unique,omitempty"`
	Generated           bool                   `json:"generated,omitempty"`
	GeneratedExpression any                    `json:"generatedExpression,omitempty"`
	Identity            bool                   `json:"identity,omitempty"`
	IdentityOptions     *IdentityOptions       `json:"identityOptions,omitempty"`
	References          string                 `json:"references,omitempty"`
	Default             any                    `json:"default,omitempty"`
	HasDefault          bool                   `json:"hasDefault,omitempty"`
	RawDefault          bool                   `json:"rawDefault,omitempty"`
	DefaultFn           func() any             `json:"-"`
	OnUpdateFn          func() any             `json:"-"`
	MapToDriverValue    func(any) (any, error) `json:"-"`
	MapFromDriverValue  func(any) (any, error) `json:"-"`
}

// UsesBigInt reports whether the built-in scalar or array element is represented by *big.Int.
func (c Column) UsesBigInt() bool {
	base, _ := ArrayType(c.Type)
	return base == "bigint" || (base == "int8" && c.Mode == "bigint")
}

func (c *Column) UnmarshalJSON(data []byte) error {
	type plain Column
	var value plain
	wire := struct {
		*plain
		Default json.RawMessage `json:"default"`
	}{plain: &value}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*c = Column(value)
	raw := wire.Default
	if len(raw) == 0 {
		return nil
	}
	if string(raw) == "null" {
		c.HasDefault = true
		return nil
	}
	if raw[0] == '[' {
		base, dimensions := ArrayType(c.Type)
		var element reflect.Type
		switch base {
		case "timestamp":
			element = reflect.TypeFor[*time.Time]()
		case "bytes":
			element = reflect.TypeFor[[]byte]()
		}
		if dimensions > 0 && dimensions <= maxArrayDimensions && element != nil {
			for range dimensions {
				element = reflect.SliceOf(element)
			}
			result := reflect.New(element)
			if err := json.Unmarshal(raw, result.Interface()); err != nil {
				return err
			}
			c.Default = result.Elem().Interface()
			return nil
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if c.UsesBigInt() || strings.HasSuffix(c.Type, "[]") {
		decoder.UseNumber()
	}
	return decoder.Decode(&c.Default)
}

type Table struct {
	Name             string            `json:"name"`
	ExportName       string            `json:"exportName,omitempty"`
	Columns          []Column          `json:"columns"`
	PrimaryKey       []string          `json:"primaryKey,omitempty"`
	Indexes          []Index           `json:"indexes,omitempty"`
	ForeignKeys      bool              `json:"foreignKeys,omitempty"`
	Checks           bool              `json:"checks,omitempty"`
	CheckConstraints []CheckConstraint `json:"checkConstraints,omitempty"`
	Unique           bool              `json:"unique,omitempty"`
}
type Schema struct {
	Tables    []Table    `json:"tables"`
	Enums     []Enum     `json:"enums,omitempty"`
	Views     []View     `json:"views,omitempty"`
	Sequences []Sequence `json:"sequences,omitempty"`
}

type RawSQL struct{ Text string }
type IdentityOptions struct {
	StartWith int64 `json:"startWith"`
}
type CheckConstraint struct {
	Name       string `json:"name"`
	Expression string `json:"expression"`
}
type Sequence struct {
	Name string `json:"name"`
}
type Enum struct {
	ExportName string   `json:"exportName,omitempty"`
	Name       string   `json:"name"`
	Values     []string `json:"values"`
}
type ViewField struct {
	Property   string  `json:"property,omitempty"`
	Name       string  `json:"name"`
	Column     *Column `json:"column,omitempty"`
	Expression string  `json:"expression,omitempty"`
	Aliased    bool    `json:"aliased,omitempty"`
}
type View struct {
	ExportName string      `json:"exportName,omitempty"`
	Name       string      `json:"name"`
	Fields     []ViewField `json:"fields"`
	Query      string      `json:"query"`
	Existing   bool        `json:"existing,omitempty"`
}

var identifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]*$`)

func Identifier(s string) bool { return identifier.MatchString(s) }
func Quote(s string) string    { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func (t Table) Keys() []string {
	if len(t.PrimaryKey) > 0 {
		return t.PrimaryKey
	}
	for _, c := range t.Columns {
		if c.Primary {
			return []string{c.Name}
		}
	}
	return nil
}

const maxArrayDimensions = 6 // PostgreSQL MAXDIM.

// ArrayType splits a column type into its scalar name and declared array rank.
func ArrayType(typ string) (base string, dimensions int) {
	base = typ
	for strings.HasSuffix(base, "[]") {
		base = strings.TrimSuffix(base, "[]")
		dimensions++
	}
	return base, dimensions
}

func SQLType(t string) (string, error) {
	return (Schema{}).SQLType(t, "")
}
func (s Schema) Validate(order Ordering) error {
	if order != Multichain && order != Omnichain && order != Isolated {
		return fmt.Errorf("invalid ordering %q", order)
	}
	names, indexes := map[string]bool{}, map[string]bool{}
	enums := map[string]bool{}
	for _, enum := range s.Enums {
		if !Identifier(enum.Name) || len(enum.Values) == 0 || enums[enum.Name] {
			return fmt.Errorf("invalid or duplicate enum %q", enum.Name)
		}
		enums[enum.Name] = true
		seen := map[string]bool{}
		for _, v := range enum.Values {
			if seen[v] {
				return fmt.Errorf("duplicate enum value %q", v)
			}
			seen[v] = true
		}
	}
	for _, t := range s.Tables {
		fail := func(msg string) error { return fmt.Errorf("Schema validation failed: '%s' %s", t.Name, msg) }
		if !Identifier(t.Name) || len(t.Name) > 45 {
			return fail("invalid table name (maximum 45 characters).")
		}
		exportName := t.ExportName
		if exportName == "" {
			exportName = t.Name
		}
		if len(exportName) > 45 {
			return fail("table name cannot be longer than 45 characters.")
		}
		if exportName == "_ponder_meta" || exportName == "_ponder_checkpoint" || strings.HasPrefix(t.Name, "_ponder_go_") {
			return fail("is a reserved table name.")
		}
		if names[t.Name] {
			return fail("table name is used multiple times.")
		}
		names[t.Name] = true
		cols := map[string]Column{}
		primary := 0
		for _, c := range t.Columns {
			if !Identifier(c.Name) {
				return fail("invalid column name.")
			}
			if _, ok := cols[c.Name]; ok {
				return fail("column name is used multiple times.")
			}
			cols[c.Name] = c
			if c.Name == "operation_id" || c.Name == "operation" || c.Name == "checkpoint" {
				return fail("has a reserved column name.")
			}
			if c.Primary {
				primary++
			}
			if strings.Contains(strings.ToLower(c.Type), "serial") {
				return fail("serial columns are unsupported.")
			}
			if c.Unique {
				return fail("unique constraints are unsupported.")
			}
			if c.Generated || c.Identity {
				return fail("generated columns are unsupported.")
			}
			if c.RawDefault {
				return fail("default columns with raw sql are unsupported.")
			}
			if _, ok := c.Default.(RawSQL); ok {
				return fail("default columns with raw sql are unsupported.")
			}
			for _, fn := range []func() any{c.DefaultFn, c.OnUpdateFn} {
				if fn != nil {
					if _, ok := fn().(RawSQL); ok {
						return fail("default columns with raw sql are unsupported.")
					}
				}
			}
			if c.Default != nil && strings.HasSuffix(c.Type, "[]") {
				if _, err := arrayDefaultSQL(c); err != nil {
					return fail(fmt.Sprintf("column %s default: %v", c.Name, err))
				}
			}
			if _, e := s.columnSQLType(c, "", true); e != nil {
				return e
			}
		}
		if primary > 1 || primary > 0 && len(t.PrimaryKey) > 0 {
			return fail("has multiple primary keys.")
		}
		if len(t.Keys()) == 0 {
			return fail("has no primary key. Declare one with .Primary.")
		}
		for _, key := range t.Keys() {
			if _, ok := cols[key]; !ok {
				return fail("primary key references missing column.")
			}
		}
		hasReferences := t.ForeignKeys
		for _, c := range t.Columns {
			hasReferences = hasReferences || c.References != ""
		}
		if hasReferences {
			return fail("foreign key constraints are unsupported.")
		}
		if t.Checks || len(t.CheckConstraints) > 0 {
			return fail("check constraints are unsupported.")
		}
		if t.Unique {
			return fail("unique constraints are unsupported.")
		}
		if order == Isolated {
			c, ok := cols["chain_id"]
			if !ok || c.Property != "chainId" {
				return fail("does not have required 'chainId' column.")
			}
			if c.Type != "integer" && c.Type != "bigint" && c.Type != "int8" && c.Type != "numeric" {
				return fail("chainId column must be an integer or numeric.")
			}
			found := false
			for _, key := range t.Keys() {
				found = found || key == "chain_id"
			}
			if !found {
				return fail("chain_id column is required to be in the primary key when ordering is 'isolated'.")
			}
		}
		for _, i := range t.Indexes {
			if err := i.validate(cols); err != nil {
				return fail(err.Error())
			}
			name := i.NameFor(t.Name)
			// Identifiers accepted by this schema are ASCII. PostgreSQL stores
			// the first 63 bytes, so longer distinct declarations can collide.
			catalogName := name[:min(63, len(name))]
			if !Identifier(name) {
				return fail(fmt.Sprintf("invalid index name %q.", name))
			}
			if indexes[catalogName] {
				return fail(fmt.Sprintf("index name %q is used multiple times.", catalogName))
			}
			indexes[catalogName] = true
		}
	}
	for _, table := range s.Tables {
		if indexes[table.Name] || indexes[table.Name+"_pkey"] {
			return fmt.Errorf("Schema validation failed: index name conflicts with table %q or its primary key", table.Name)
		}
	}
	for _, seq := range s.Sequences {
		return fmt.Errorf("Schema validation failed: '%s' is a sequence and sequences are unsupported.", seq.Name)
	}
	viewNames := map[string]bool{}
	for _, v := range s.Views {
		if !Identifier(v.Name) || viewNames[v.Name] {
			return fmt.Errorf("Schema validation failed: view name '%s' is invalid or used multiple times.", v.Name)
		}
		if indexes[v.Name] {
			return fmt.Errorf("Schema validation failed: index name conflicts with view %q", v.Name)
		}
		viewNames[v.Name] = true
		if len(v.Fields) == 0 {
			return fmt.Errorf("Schema validation failed: view '%s' has no selected fields.", v.Name)
		}
		if v.Existing {
			return fmt.Errorf("Schema validation failed: view '%s' is an existing view and existing views are unsupported.", v.Name)
		}
		if v.Query == "" {
			return fmt.Errorf("Schema validation failed: view '%s' has no underlying query.", v.Name)
		}
		seen := map[string]bool{}
		for _, field := range v.Fields {
			if !Identifier(field.Name) || seen[field.Name] {
				return fmt.Errorf("invalid or duplicate view column %s.%s", v.Name, field.Name)
			}
			seen[field.Name] = true
			if field.Column == nil && !field.Aliased {
				return fmt.Errorf("Schema validation failed: view '%s.%s' is a non-column selected field.", v.Name, field.Name)
			}
			if c := field.Column; c != nil {
				if c.Unique || c.Generated || c.Identity || c.RawDefault || strings.Contains(strings.ToLower(c.Type), "serial") {
					return fmt.Errorf("unsupported view column %s.%s", v.Name, field.Name)
				}
				if _, e := s.columnSQLType(*c, "", true); e != nil {
					return e
				}
			}
		}
	}
	return nil
}

func (s Schema) SQLType(t, namespace string) (string, error) {
	base, dimensions := ArrayType(t)
	if dimensions > maxArrayDimensions {
		return "", fmt.Errorf("PostgreSQL supports at most %d array dimensions", maxArrayDimensions)
	}
	for _, enum := range s.Enums {
		if base == enum.Name {
			typ := Quote(enum.Name)
			if namespace != "" {
				typ = Quote(namespace) + "." + typ
			}
			return typ + strings.Repeat("[]", dimensions), nil
		}
	}
	sql := base
	switch base {
	case "text", "varchar", "char", "integer", "smallint", "boolean", "json", "jsonb", "timestamp", "date", "numeric", "real", "uuid", "point", "line",
		"cidr", "inet", "interval", "macaddr", "macaddr8", "time":
	case "hex", "address":
		sql = "text"
	case "bigint":
		sql = "numeric(78,0)"
	case "int8":
		sql = "bigint"
	case "bytes":
		sql = "bytea"
	case "doublePrecision":
		sql = "double precision"
	default:
		return "", fmt.Errorf("unsupported column type %q", t)
	}
	return sql + strings.Repeat("[]", dimensions), nil
}
func (s Schema) TableDDL(t Table, namespace string) string {
	parts := []string{}
	for _, c := range t.Columns {
		typ, _ := s.columnSQLType(c, namespace, true)
		col := Quote(c.Name) + " " + typ
		if c.NotNull {
			col += " NOT NULL"
		}
		if c.HasDefault && c.Default == nil {
			col += " DEFAULT NULL"
		} else if c.Default != nil && strings.HasSuffix(c.Type, "[]") {
			literal, _ := arrayDefaultSQL(c) // Validate checks the declared default.
			col += " DEFAULT " + literal
		} else if c.Default != nil {
			value := fmt.Sprint(c.Default)
			if c.Type == "json" || c.Type == "jsonb" {
				raw, _ := json.Marshal(c.Default)
				value = string(raw)
			}
			col += " DEFAULT '" + strings.ReplaceAll(value, "'", "''") + "'"
		}
		parts = append(parts, col)
	}
	keys := []string{}
	for _, k := range t.Keys() {
		keys = append(keys, Quote(k))
	}
	parts = append(parts, "PRIMARY KEY ("+strings.Join(keys, ",")+")")
	return "CREATE TABLE IF NOT EXISTS " + Quote(namespace) + "." + Quote(t.Name) + " (" + strings.Join(parts, ",") + ")"
}
func (t Table) DDL(namespace string) string {
	return (Schema{}).TableDDL(t, namespace)
}
