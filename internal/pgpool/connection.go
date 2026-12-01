package pgpool

import (
	"time"

	"github.com/jackc/pgx/v5"
)

// Connection supplies pgx transports and a separate deadline for waiting for a
// pool slot. A connected query keeps the caller's original context.
type Connection struct {
	*pgx.ConnConfig
	AcquireTimeout time.Duration
}
