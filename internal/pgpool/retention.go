package pgpool

import (
	"container/list"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// OpenDB uses database/sql for capacity, cancellation and transaction ownership.
func (c *Connection) OpenDB(config *pgx.ConnConfig, limit int) *sql.DB {
	var db *sql.DB
	if c.Min > 0 && c.Min < limit && c.IdleTimeout != nil && *c.IdleTimeout > 0 {
		// database/sql applies its idle timeout to every idle connection. For
		// this policy the connector owns idle sessions and their individual timers.
		db = sql.OpenDB(&retainingConnector{
			Connector: stdlib.GetConnector(*config), minimum: c.Min,
			idleTimeout: *c.IdleTimeout, lifetime: c.MaxLifetime,
		})
		db.SetMaxIdleConns(0)
	} else {
		db = stdlib.OpenDB(*config)
		if c.IdleTimeout != nil || c.Min > 0 {
			db.SetMaxIdleConns(limit)
		}
		if c.Min == 0 && c.IdleTimeout != nil {
			db.SetConnMaxIdleTime(*c.IdleTimeout)
		}
		db.SetConnMaxLifetime(c.MaxLifetime)
	}
	db.SetMaxOpenConns(limit)
	return db
}

type retainingConnector struct {
	driver.Connector
	minimum     int
	idleTimeout time.Duration
	lifetime    time.Duration

	mu     sync.Mutex
	idle   list.List
	total  int
	closed bool
}

type retainedConn struct {
	*stdlib.Conn
	pool     *retainingConnector
	deadline time.Time
	reusable bool

	idle  *list.Element
	timer *time.Timer
}

// removeIdle runs under the pool lock. Its caller owns the detached session.
func (p *retainingConnector) removeIdle(c *retainedConn) {
	p.idle.Remove(c.idle)
	c.idle = nil
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

func (p *retainingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	for {
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, sql.ErrConnDone
		}
		last := p.idle.Back()
		if last == nil {
			p.total++
			p.mu.Unlock()
			return p.dial(ctx)
		}
		c := last.Value.(*retainedConn)
		p.removeIdle(c)
		p.mu.Unlock()
		if err := c.ResetSession(ctx); err == nil {
			return c, nil
		}
		c.Close()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

func (p *retainingConnector) dial(ctx context.Context) (driver.Conn, error) {
	conn, err := p.Connector.Connect(ctx)
	p.mu.Lock()
	if err != nil || p.closed {
		p.total--
		p.mu.Unlock()
		if err != nil {
			return nil, err
		}
		conn.Close()
		return nil, sql.ErrConnDone
	}
	p.mu.Unlock()
	c := &retainedConn{Conn: conn.(*stdlib.Conn), pool: p}
	if p.lifetime > 0 {
		c.deadline = time.Now().Add(p.lifetime)
	}
	return c, nil
}

func (c *retainedConn) expired() bool {
	return !c.deadline.IsZero() && !time.Now().Before(c.deadline)
}

func (c *retainedConn) ResetSession(ctx context.Context) error {
	c.reusable = false
	if c.expired() {
		return driver.ErrBadConn
	}
	return c.Conn.ResetSession(ctx)
}

// database/sql validates each normal return. It bypasses this hook when a
// driver reports ErrBadConn, in which case Close must discard that session.
func (c *retainedConn) IsValid() bool {
	c.reusable = !c.Conn.Conn().IsClosed() && !c.expired()
	return c.reusable
}

func (c *retainedConn) Close() error {
	p := c.pool
	p.mu.Lock()
	if p.closed || !c.reusable || c.expired() {
		p.total--
		p.mu.Unlock()
		return c.Conn.Close()
	}
	entry := p.idle.PushBack(c)
	c.idle = entry
	expires := c.deadline
	if p.total > p.minimum {
		if idle := time.Now().Add(p.idleTimeout); expires.IsZero() || idle.Before(expires) {
			expires = idle
		}
	}
	if !expires.IsZero() {
		c.timer = time.AfterFunc(time.Until(expires), func() {
			p.mu.Lock()
			// A checkout, a later return, or shutdown invalidates this timer.
			if c.idle != entry {
				p.mu.Unlock()
				return
			}
			p.removeIdle(c)
			p.total--
			p.mu.Unlock()
			c.Conn.Close()
		})
	}
	p.mu.Unlock()
	return nil
}

// database/sql closes its connector on shutdown. Checked-out sessions close
// on their own return, including a transaction still held by its caller.
func (p *retainingConnector) Close() error {
	p.mu.Lock()
	p.closed = true
	var idle []*stdlib.Conn
	for e := p.idle.Back(); e != nil; e = p.idle.Back() {
		c := e.Value.(*retainedConn)
		p.removeIdle(c)
		p.total--
		idle = append(idle, c.Conn)
	}
	p.mu.Unlock()
	var err error
	for _, conn := range idle {
		err = errors.Join(err, conn.Close())
	}
	return err
}
