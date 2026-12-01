package pgpool

import (
	"time"

	"github.com/jackc/pgx/v5"
)

// Connection supplies the pgx transport and SQL pool settings.
type Connection struct {
	*pgx.ConnConfig
	AcquireTimeout time.Duration
	// IdleTimeout keeps returned connections up to the pool capacity and expires
	// them after this interval. Zero disables expiry. Nil uses database/sql defaults.
	IdleTimeout *time.Duration
}
