package schema

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"time"

	"github.com/ysh0566/ponder-go/internal/pgvalue"
)

var arrayEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
var sqlEscapes = strings.NewReplacer(`\`, `\\`, "'", "''")

// MarshalJSON keeps native slice defaults readable by a reopened deployment.
// encoding/json normally encodes []uint8 as base64, including for integer columns.
func (c Column) MarshalJSON() ([]byte, error) {
	type plain Column
	if strings.HasSuffix(c.Type, "[]") {
		list := reflect.ValueOf(c.Default)
		if list.Kind() == reflect.Slice {
			switch {
			case list.IsNil():
				c.Default = nil
				c.HasDefault = true
			case list.Type().Elem().Kind() == reflect.Uint8:
				numbers := make([]int, list.Len())
				for i := range numbers {
					numbers[i] = int(list.Index(i).Uint())
				}
				c.Default = numbers
			}
		}
	}
	return json.Marshal(plain(c))
}

// An untyped string literal takes its type from the destination column, including
// its element length, precision, and namespace-qualified enum type.
func arrayDefaultSQL(c Column) (string, error) {
	if literal, ok := c.Default.(string); ok {
		if strings.IndexByte(literal, 0) >= 0 {
			return "", fmt.Errorf("literal contains a null byte")
		}
		return "E'" + sqlEscapes.Replace(literal) + "'", nil
	}
	list := reflect.ValueOf(c.Default)
	if list.Kind() != reflect.Slice && list.Kind() != reflect.Array {
		return "", fmt.Errorf("expected an array")
	}
	if list.Kind() == reflect.Slice && list.IsNil() {
		return "NULL", nil
	}
	elementType := strings.TrimSuffix(c.Type, "[]")
	items := make([]string, list.Len())
	for i := range items {
		element := pgvalue.ArrayElement(list.Index(i), elementType)
		if element == nil {
			items[i] = "NULL"
			continue
		}
		text, err := arrayDefaultElement(elementType, element)
		if err != nil {
			return "", fmt.Errorf("element %d: %w", i, err)
		}
		if strings.IndexByte(text, 0) >= 0 {
			return "", fmt.Errorf("element %d contains a null byte", i)
		}
		items[i] = `"` + arrayEscapes.Replace(text) + `"`
	}
	return "E'{" + sqlEscapes.Replace(strings.Join(items, ",")) + "}'", nil
}

func arrayDefaultElement(typ string, value any) (string, error) {
	switch typ {
	case "json", "jsonb":
		b, err := json.Marshal(value)
		return string(b), err
	case "point", "line":
		return pgvalue.GeometryText(typ, value)
	case "bytes":
		b, ok := value.([]byte)
		if !ok {
			return "", fmt.Errorf("expected []byte, got %T", value)
		}
		return `\x` + hex.EncodeToString(b), nil
	case "timestamp":
		t, ok := value.(time.Time)
		if !ok {
			return "", fmt.Errorf("expected time.Time, got %T", value)
		}
		return t.UTC().Format(time.RFC3339Nano), nil
	case "hex", "address":
		s, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("expected hex text, got %T", value)
		}
		return pgvalue.HexText(s), nil
	case "bigint", "int8":
		if n, ok := value.(big.Int); ok {
			return n.String(), nil
		}
	}
	switch reflect.TypeOf(value).Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return fmt.Sprint(value), nil
	}
	return "", fmt.Errorf("expected a scalar, got %T", value)
}
