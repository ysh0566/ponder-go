// Package pgpool computes the PostgreSQL query-pool sizes used by Go deployments.
package pgpool

import "fmt"

const DefaultMax = 30

// QueryLimit reserves two internal connections. Writers divide the remaining
// budget between user, sync and read-only work. A standalone reader gets it all.
func QueryLimit(max int, serve bool) (int, error) {
	if max == 0 {
		max = DefaultMax
	}
	minimum := 5
	if serve {
		minimum = 3
	}
	if max < minimum {
		return 0, fmt.Errorf("PostgreSQL poolConfig.max must be at least %d for this mode", minimum)
	}
	if serve {
		return max - 2, nil
	}
	return (max - 2) / 3, nil
}
