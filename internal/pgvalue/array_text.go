package pgvalue

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"time"
)

var arrayEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

// ArrayText encodes an array as a PostgreSQL text parameter. Each leaf uses
// its declared SQL type, so slices of bytes or JSON remain scalar values.
func ArrayText(typ string, value any) (string, error) {
	dimensions := strings.Count(typ, "[]")
	if dimensions == 0 {
		return "", fmt.Errorf("expected an array type")
	}
	if err := CheckArrayShape(value, dimensions); err != nil {
		return "", err
	}
	return arrayLiteral(typ, reflect.ValueOf(value))
}

func arrayLiteral(typ string, list reflect.Value) (string, error) {
	for list.Kind() == reflect.Interface || list.Kind() == reflect.Pointer {
		list = list.Elem()
	}
	elementType := strings.TrimSuffix(typ, "[]")
	items := make([]string, list.Len())
	for i := range items {
		element := ArrayElement(list.Index(i), elementType)
		if element == nil {
			items[i] = "NULL"
			continue
		}
		if strings.HasSuffix(elementType, "[]") {
			nested, err := arrayLiteral(elementType, reflect.ValueOf(element))
			if err != nil {
				return "", err
			}
			items[i] = nested
			continue
		}
		text, err := arrayElementText(elementType, element)
		if err != nil {
			return "", fmt.Errorf("element %d: %w", i, err)
		}
		if strings.IndexByte(text, 0) >= 0 {
			return "", fmt.Errorf("element %d contains a null byte", i)
		}
		items[i] = `"` + arrayEscapes.Replace(text) + `"`
	}
	return "{" + strings.Join(items, ",") + "}", nil
}

func arrayElementText(typ string, value any) (string, error) {
	switch typ {
	case "json", "jsonb":
		b, err := json.Marshal(value)
		return string(b), err
	case "point", "line":
		return GeometryText(typ, value)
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
		return HexText(s), nil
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
