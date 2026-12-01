package pgvalue

import (
	"fmt"
	"reflect"
	"strings"
)

// ArrayElement unwraps nullable elements while preserving custom JSON marshalers.
func ArrayElement(v reflect.Value, elementType string) any {
	if v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		if elementType == "json" || elementType == "jsonb" {
			return v.Interface()
		}
		v = v.Elem()
	}
	if !v.IsValid() || ((v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.IsNil()) {
		return nil
	}
	return v.Interface()
}

// HexText uses the onchain text representation for addresses and hex strings.
func HexText(s string) string {
	if len(s)%2 != 0 && strings.HasPrefix(s, "0x") {
		s = "0x0" + s[2:]
	}
	return strings.ToLower(s)
}

// CheckArrayShape checks only the declared array levels. Values such as JSON,
// bytea and points can themselves be slices at the scalar level.
func CheckArrayShape(value any, dimensions int) error {
	sizes := make([]int, dimensions)
	var visit func(reflect.Value, int) error
	visit = func(v reflect.Value, level int) error {
		for v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
			v = v.Elem()
		}
		if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
			return fmt.Errorf("expected a subarray at dimension %d", level+1)
		}
		if level > 0 && v.Len() == 0 {
			return fmt.Errorf("empty subarray at dimension %d", level+1)
		}
		if sizes[level] != 0 && sizes[level] != v.Len() {
			return fmt.Errorf("multidimensional arrays must be rectangular at dimension %d", level+1)
		}
		sizes[level] = v.Len()
		if level+1 < dimensions {
			for i := 0; i < v.Len(); i++ {
				if err := visit(v.Index(i), level+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return visit(reflect.ValueOf(value), 0)
}
