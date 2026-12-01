package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/ysh0566/ponder-go/schema"
	"github.com/ysh0566/ponder-go/sqlquery"
	pgquery "github.com/ysh0566/ponder-go/third_party/pg_query_go"
)

// Keep each trusted SQL fragment inside its own parentheses. Use the PostgreSQL
// lexer so parentheses inside quoted text and comments do not affect nesting.
func indexExpression(text string) (string, error) {
	if strings.IndexByte(text, 0) >= 0 {
		return "", fmt.Errorf("expression contains a null byte")
	}
	scan, err := pgquery.Scan(text)
	if err != nil {
		return "", err
	}
	depth := 0
	for _, token := range scan.Tokens {
		switch text[token.Start:token.End] {
		case "(":
			depth++
		case ")":
			depth--
			if depth < 0 {
				return "", fmt.Errorf("unbalanced expression parentheses")
			}
		case ";":
			return "", fmt.Errorf("unexpected statement separator in expression")
		}
	}
	if depth != 0 {
		return "", fmt.Errorf("unbalanced expression parentheses")
	}
	return "(" + text + "\n)", nil
}

func (s *Store) createIndex(ctx context.Context, tx Transaction, table string, idx schema.Index, ifNotExists bool) error {
	name := idx.NameFor(table)
	keys := idx.OrderedKeys()
	parts := make([]string, len(keys))
	parseDDL := idx.Where != ""
	for j, k := range keys {
		part := schema.Quote(k.Column)
		if k.Expression != "" {
			expr, err := indexExpression(k.Expression)
			if err != nil {
				return fmt.Errorf("index %s key %d: %w", name, j+1, err)
			}
			part = expr
			parseDDL = true
		}
		descending, nullsFirst := k.Ordering()
		if k.Order != "" {
			if descending {
				part += " DESC"
			} else {
				part += " ASC"
			}
		}
		if k.Nulls != "" {
			if nullsFirst {
				part += " NULLS FIRST"
			} else {
				part += " NULLS LAST"
			}
		}
		parts[j] = part
	}
	var unique, guard string
	if idx.Unique {
		unique = "UNIQUE "
	}
	if ifNotExists {
		guard = "IF NOT EXISTS "
	}
	stmt := "CREATE " + unique + "INDEX " + guard + schema.Quote(name) + " ON " + s.table(table) + " USING " + schema.Quote(idx.AccessMethod()) + " (" + strings.Join(parts, ",") + ")"
	if len(idx.With) > 0 {
		params := make([]string, 0, len(idx.With))
		for _, key := range slices.Sorted(maps.Keys(idx.With)) {
			value := strings.ReplaceAll(strings.ReplaceAll(idx.With[key], `\`, `\\`), "'", "''")
			params = append(params, schema.Quote(key)+"=E'"+value+"'")
		}
		stmt += " WITH (" + strings.Join(params, ",") + ")"
	}
	if idx.Where != "" {
		where, err := indexExpression(idx.Where)
		if err != nil {
			return fmt.Errorf("index %s predicate: %w", name, err)
		}
		stmt += " WHERE " + where
	}
	if parseDDL {
		if _, err := sqlquery.ParseStatement(stmt); err != nil {
			if idx.Where != "" {
				return fmt.Errorf("index %s predicate or index definition: %w", name, err)
			}
			return fmt.Errorf("index %s definition: %w", name, err)
		}
	}
	return tx.Exec(ctx, stmt)
}
