// Package pgvalue formats Go values shared by schema declarations and row writes.
package pgvalue

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

func Coordinates(kind string, value any) ([]float64, error) {
	v := reflect.ValueOf(value)
	size := 2
	if kind == "line" {
		size = 3
	}
	if (v.Kind() != reflect.Slice && v.Kind() != reflect.Array) || v.Len() != size {
		return nil, fmt.Errorf("%s requires %d coordinates", kind, size)
	}
	values := make([]float64, size)
	for i := range values {
		number, e := strconv.ParseFloat(fmt.Sprint(v.Index(i).Interface()), 64)
		if e != nil {
			return nil, e
		}
		values[i] = number
	}
	return values, nil
}

func GeometryText(kind string, value any) (string, error) {
	values, e := Coordinates(kind, value)
	if e != nil {
		return "", e
	}
	parts := make([]string, len(values))
	for i, value := range values {
		parts[i] = strconv.FormatFloat(value, 'g', -1, 64)
	}
	if kind == "point" {
		return "(" + strings.Join(parts, ",") + ")", nil
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}
