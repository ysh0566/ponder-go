package schema

import (
	"fmt"
	"strings"
)

// ParameterType returns the PostgreSQL type for a value bound by the ORM or
// query service. Length and precision apply on assignment to the column.
// Applying them in the parameter cast would truncate strings or round filters.
func (s Schema) ParameterType(c Column, namespace string) (string, error) {
	return s.columnSQLType(c, namespace, false)
}

func (s Schema) columnSQLType(c Column, namespace string, declaration bool) (string, error) {
	typ, err := s.SQLType(c.Type, namespace)
	if err != nil {
		return "", err
	}
	base, array := strings.CutSuffix(typ, "[]")
	if c.WithTimezone && base != "timestamp" && base != "time" {
		return "", fmt.Errorf("withTimezone requires a time or timestamp column: %s", c.Name)
	}
	if c.Scale != nil && (base != "numeric" || c.Precision == nil) {
		return "", fmt.Errorf("scale requires numeric precision: %s", c.Name)
	}
	if c.Length != nil {
		if (base != "char" && base != "varchar") || *c.Length < 1 || *c.Length > 10485760 {
			return "", fmt.Errorf("length requires a char or varchar column and a value from 1 through 10485760: %s", c.Name)
		}
		if declaration {
			base = fmt.Sprintf("%s(%d)", base, *c.Length)
		}
	}
	if c.Precision != nil {
		precision := *c.Precision
		switch base {
		case "numeric":
			if precision < 1 || precision > 1000 {
				return "", fmt.Errorf("numeric precision must be from 1 through 1000: %s", c.Name)
			}
			if c.Scale != nil && (*c.Scale < -1000 || *c.Scale > 1000) {
				return "", fmt.Errorf("numeric scale must be from -1000 through 1000: %s", c.Name)
			}
		case "timestamp", "time", "interval":
			if precision < 0 || precision > 6 {
				return "", fmt.Errorf("fractional seconds precision must be from 0 through 6: %s", c.Name)
			}
		default:
			return "", fmt.Errorf("precision requires numeric, timestamp, time or interval: %s", c.Name)
		}
		if declaration {
			if c.Scale != nil {
				base = fmt.Sprintf("%s(%d,%d)", base, precision, *c.Scale)
			} else {
				base = fmt.Sprintf("%s(%d)", base, precision)
			}
		}
	}
	// The SQL cast ::char silently truncates to one character, while
	// PostgreSQL's internal bpchar type accepts the whole bound value.
	if !declaration && base == "char" {
		base = "pg_catalog.bpchar"
	}
	if c.WithTimezone {
		base += " with time zone"
	}
	if array {
		base += "[]"
	}
	return base, nil
}
