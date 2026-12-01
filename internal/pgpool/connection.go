package pgpool

import (
	"time"

	"github.com/jackc/pgx/v5"
)

// StatementTimeoutPolicy selects how project pools handle a missing startup setting.
type StatementTimeoutPolicy uint8

const (
	DriverStatementTimeout StatementTimeoutPolicy = iota
	RoleStatementTimeout
	SessionStatementTimeout
)

// Connection supplies the pgx transport and SQL pool settings.
type Connection struct {
	*pgx.ConnConfig
	AcquireTimeout time.Duration
	// IdleTimeout keeps returned connections up to the pool capacity and expires
	// them after this interval. Zero disables expiry. Nil uses database/sql defaults.
	IdleTimeout *time.Duration
	// Min disables idle expiry for sessions returned while the pool is at or
	// below this size.
	Min int
	// MaxUses limits checkouts per physical connection. Zero allows unlimited use.
	MaxUses int
	// MaxLifetime retires an aged session after use.
	MaxLifetime time.Duration
	// StatementTimeoutPolicy is set when opening a Go project. The zero value
	// preserves the direct storage API's five-second read-only query timeout.
	StatementTimeoutPolicy StatementTimeoutPolicy
}
