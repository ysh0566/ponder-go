package store

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/ysh0566/ponder-go/internal/pgvalue"
	"github.com/ysh0566/ponder-go/schema"
)

func copyTimestampText(column schema.Column, value any) (string, error) {
	var date time.Time
	switch v := value.(type) {
	case time.Time:
		date = v
	case *time.Time:
		if v == nil {
			return "", fmt.Errorf("timestamp requires a non-nil time")
		}
		date = *v
	default:
		return "", fmt.Errorf("timestamp requires time.Time")
	}
	if column.Precision != nil || column.WithTimezone {
		return date.UTC().Format(time.RFC3339Nano), nil
	}
	return date.UTC().Format("2006-01-02T15:04:05.000Z"), nil
}

func pgArrayText(column schema.Column, value any) (string, error) {
	v := reflect.ValueOf(value)
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return "", fmt.Errorf("expected PostgreSQL array")
	}
	if strings.HasSuffix(column.Type, "[][]") {
		return pgvalue.ArrayText(column.Type, value)
	}
	items := make([]string, v.Len())
	for i := range items {
		element := v.Index(i).Interface()
		if element == nil {
			items[i] = "NULL"
			continue
		}
		if column.Type == "timestamp[]" {
			if stamp, ok := element.(*time.Time); ok && stamp == nil {
				items[i] = "NULL"
				continue
			}
			// Keep string elements already formatted by a column mapper.
			if _, text := element.(string); !text {
				var err error
				element, err = copyTimestampText(column, element)
				if err != nil {
					return "", err
				}
			}
		}
		if text, ok := element.(string); ok {
			items[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text) + `"`
		} else {
			items[i] = fmt.Sprint(element)
		}
	}
	return "{" + strings.Join(items, ",") + "}", nil
}

// GetCopyText preserves the pinned COPY-text byte and control-character format.
// The native flush path uses PostgreSQL JSON recordsets; this utility remains a
// separately tested format adapter rather than substituting for a database test.
func GetCopyText(table schema.Table, rows []Row) (string, error) {
	lines := make([]string, len(rows))
	for i, row := range rows {
		fields := make([]string, len(table.Columns))
		for j, column := range table.Columns {
			value := row[property(column)]
			if value == nil || isUndefined(value) {
				fields[j] = `\N`
				continue
			}
			if column.MapToDriverValue != nil {
				var e error
				value, e = column.MapToDriverValue(value)
				if e != nil {
					return "", e
				}
			}
			if value == nil {
				fields[j] = `\N`
				continue
			}
			if data, ok := value.([]byte); ok {
				fields[j] = `\\x` + hex.EncodeToString(data)
				continue
			}
			text := fmt.Sprint(value)
			if strings.HasSuffix(column.Type, "[]") {
				var e error
				text, e = pgArrayText(column, value)
				if e != nil {
					return "", e
				}
			}
			if column.Type == "json" || column.Type == "jsonb" {
				if containsBigInt(value, map[uintptr]bool{}) {
					return "", &BigIntSerializationError{NonRetryableUserError{"Do not know how to serialize a BigInt"}}
				}
				raw, e := json.Marshal(value)
				if e != nil {
					return "", e
				}
				text = string(raw)
			}
			if column.Type == "timestamp" {
				var err error
				text, err = copyTimestampText(column, value)
				if err != nil {
					return "", err
				}
			}
			var escaped strings.Builder
			for _, ch := range text {
				if strings.ContainsRune("\\\b\f\n\r\t\v", ch) {
					escaped.WriteByte('\\')
				}
				escaped.WriteRune(ch)
			}
			fields[j] = escaped.String()
		}
		lines[i] = strings.Join(fields, "\t")
	}
	return strings.Join(lines, "\n"), nil
}
