package schema

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/ysh0566/ponder-go/internal/pgvalue"
)

var sqlEscapes = strings.NewReplacer(`\`, `\\`, "'", "''")

// MarshalJSON keeps native slice defaults readable by a reopened deployment.
// encoding/json normally encodes []uint8 as base64, including for integer columns.
func (c Column) MarshalJSON() ([]byte, error) {
	type plain Column
	_, dimensions := ArrayType(c.Type)
	if dimensions > 0 && c.Default != nil {
		list := reflect.ValueOf(c.Default)
		if list.Kind() == reflect.Slice && list.IsNil() {
			c.Default = nil
			c.HasDefault = true
		} else if list.Kind() == reflect.Slice || list.Kind() == reflect.Array {
			c.Default = arrayJSON(list, dimensions)
		}
	}
	return json.Marshal(plain(c))
}

func arrayJSON(v reflect.Value, dimensions int) any {
	for v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil
	}
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return v.Interface()
	}
	if v.Kind() == reflect.Slice && v.IsNil() {
		return nil
	}
	if dimensions == 1 {
		if v.Kind() != reflect.Slice || v.Type().Elem().Kind() != reflect.Uint8 {
			return v.Interface()
		}
		numbers := make([]int, v.Len())
		for i := range numbers {
			numbers[i] = int(v.Index(i).Uint())
		}
		return numbers
	}
	items := make([]any, v.Len())
	for i := range items {
		items[i] = arrayJSON(v.Index(i), dimensions-1)
	}
	return items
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
	literal, err := pgvalue.ArrayText(c.Type, c.Default)
	if err != nil {
		return "", err
	}
	return "E'" + sqlEscapes.Replace(literal) + "'", nil
}
