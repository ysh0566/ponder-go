package pgvalue

import (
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
