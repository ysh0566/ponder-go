package store

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/ysh0566/ponder-go/bridge"
	"github.com/ysh0566/ponder-go/internal/pgpool"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/schema"
)

type Result struct {
	Rows         []map[string]any `json:"rows"`
	Fields       []map[string]any `json:"fields,omitempty"`
	AffectedRows int64            `json:"affectedRows,omitempty"`
}
type Querier interface {
	Query(context.Context, string, ...any) (Result, error)
	Exec(context.Context, string, ...any) error
}
type Transaction interface {
	Querier
	Commit(context.Context) error
	Rollback(context.Context) error
}
type Backend interface {
	Querier
	Begin(context.Context) (Transaction, error)
	Close() error
	Dialect() string
}
type pgBackend struct {
	pool                 string
	db                   *sql.DB
	connection           *pgx.ConnConfig
	acquireTimeout       time.Duration
	readOnlySettingsSQL  string
	applicationNamespace string // Set when physical sessions use automatic project names.
	notifyMu             sync.Mutex
	listeners            map[*pgNotifications]struct{}
	closed               bool
	pinConnection        *pgx.Conn
	pinSession           *deploymentSession
	pinned               map[string]bool
}
type pgTx struct {
	tx      *sql.Tx
	pool    string
	release func()
}

// PostgresPoolOptions selects the query capacity for a deployment budget.
// Max defaults to 30. Serve sizes the pool for a standalone query service.
type PostgresPoolOptions struct {
	Max   int
	Serve bool
	// Namespace identifies project sessions in pg_stat_activity. An explicit application_name wins.
	Namespace string
}

func OpenPostgres(ctx context.Context, url string) (Backend, error) {
	return OpenPostgresWithPool(ctx, url, PostgresPoolOptions{})
}

func OpenPostgresWithPool(ctx context.Context, url string, options PostgresPoolOptions) (Backend, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, errors.New("invalid PostgreSQL connection settings")
	}
	return OpenPostgresConfig(ctx, &PostgresConnectionSettings{ConnConfig: cfg}, options)
}

// PostgresConnectionSettings configures the transport, pool wait and idle connection retention.
type PostgresConnectionSettings = pgpool.Connection

// OpenPostgresConfig uses a configuration prepared by pgx.ParseConfig or the
// Go project configuration builder for SQL, deployment locks and listeners.
func OpenPostgresConfig(ctx context.Context, cfg *PostgresConnectionSettings, options PostgresPoolOptions) (Backend, error) {
	if cfg == nil || cfg.ConnConfig == nil {
		return nil, errors.New("PostgreSQL connection configuration required")
	}
	limit, err := pgpool.QueryLimit(options.Max, options.Serve)
	if err != nil {
		return nil, err
	}
	role := "user"
	if options.Serve {
		role = "readonly"
	}
	return openPostgres(ctx, cfg, "default", limit, options.Namespace, role)
}

func openPostgres(ctx context.Context, settings *PostgresConnectionSettings, pool string, limit int, namespace, role string) (Backend, error) {
	if settings.ConnConfig == nil || settings.AcquireTimeout < 0 || (settings.IdleTimeout != nil && *settings.IdleTimeout < 0) || settings.Min < 0 || settings.MaxUses < 0 || settings.MaxLifetime < 0 {
		return nil, errors.New("invalid PostgreSQL connection settings")
	}
	cfg := settings.ConnConfig.Copy()
	if _, explicit := cfg.RuntimeParams["application_name"]; explicit || settings.StatementTimeoutPolicy == pgpool.DriverStatementTimeout {
		namespace = ""
	}
	readOnlySQL := configurePostgresSessions(cfg, settings.StatementTimeoutPolicy, namespace, role)
	db := settings.OpenDB(cfg, limit)
	if e := db.PingContext(ctx); e != nil {
		db.Close()
		return nil, e
	}
	return &pgBackend{
		db: db, pool: pool, connection: cfg, acquireTimeout: settings.AcquireTimeout,
		readOnlySettingsSQL: readOnlySQL, applicationNamespace: namespace,
		listeners: map[*pgNotifications]struct{}{},
	}, nil
}

// configurePostgresSessions sets physical session defaults and returns the local
// settings needed when the HTTP reader borrows a writer transaction.
func configurePostgresSessions(cfg *pgx.ConnConfig, policy pgpool.StatementTimeoutPolicy, namespace, role string) string {
	if policy == pgpool.DriverStatementTimeout {
		return directReadSettingsSQL
	}
	if cfg.RuntimeParams == nil {
		cfg.RuntimeParams = make(map[string]string)
	}
	serve := role == "readonly"
	var local []string
	if namespace != "" {
		name := namespace + "_" + role
		if role == "sync" {
			name = "ponder_sync"
		}
		cfg.RuntimeParams["application_name"] = name
		if !serve {
			local = append(local, "SET LOCAL application_name = "+schema.Quote(namespace+"_readonly"))
		}
	}
	if _, set := cfg.RuntimeParams["statement_timeout"]; !set && policy == pgpool.RoleStatementTimeout {
		if serve {
			cfg.RuntimeParams["statement_timeout"] = "30000"
		} else {
			cfg.RuntimeParams["statement_timeout"] = "120000"
			local = append(local, "SET LOCAL statement_timeout = '30s'")
		}
	}
	// Named connection-string parameters take precedence for both reader paths.
	if _, set := cfg.RuntimeParams["lock_timeout"]; !set {
		if serve {
			cfg.RuntimeParams["lock_timeout"] = "500ms"
		} else {
			local = append(local, "SET LOCAL lock_timeout = '500ms'")
		}
	}
	if _, set := cfg.RuntimeParams["work_mem"]; !set {
		if serve {
			cfg.RuntimeParams["work_mem"] = "512MB"
		} else {
			local = append(local, "SET LOCAL work_mem = '512MB'")
		}
	}
	if _, set := cfg.RuntimeParams["idle_in_transaction_session_timeout"]; !serve && !set {
		// A session SET keeps the startup value available to SET LOCAL ... TO
		// DEFAULT in a borrowed reader. PostgreSQL restores the writer value at
		// transaction end, including after cancellation or a failed query.
		afterConnect := cfg.AfterConnect
		cfg.AfterConnect = func(ctx context.Context, conn *pgconn.PgConn) error {
			if _, err := conn.Exec(ctx, "SET idle_in_transaction_session_timeout = '1h'").ReadAll(); err != nil {
				return err
			}
			if afterConnect != nil {
				return afterConnect(ctx, conn)
			}
			return nil
		}
		local = append(local, "SET LOCAL idle_in_transaction_session_timeout TO DEFAULT")
	}
	return strings.Join(local, "; ")
}

// Dedicated deployment pins and notification listeners have different roles
// from the query pool that owns them.
func (p *pgBackend) connectAs(ctx context.Context, role string) (*pgx.Conn, error) {
	cfg := p.connection
	if p.applicationNamespace != "" {
		cfg = cfg.Copy()
		cfg.RuntimeParams["application_name"] = p.applicationNamespace + "_" + role
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func (p *pgBackend) Dialect() string { return "postgres" }
func (p *pgBackend) Close() error {
	p.notifyMu.Lock()
	p.closed = true
	conn := p.pinConnection
	p.pinConnection = nil
	listeners := make([]*pgNotifications, 0, len(p.listeners))
	for listener := range p.listeners {
		listeners = append(listeners, listener)
	}
	p.notifyMu.Unlock()
	for _, listener := range listeners {
		listener.Close()
	}
	if conn != nil {
		_ = conn.Close(context.Background())
	}
	return p.db.Close()
}
func (p *pgBackend) acquire(ctx context.Context) (*sql.Conn, error) {
	if p.acquireTimeout == 0 {
		return p.db.Conn(ctx)
	}
	wait, cancel := context.WithTimeout(ctx, p.acquireTimeout)
	defer cancel()
	return p.db.Conn(wait)
}

func (p *pgBackend) Begin(ctx context.Context) (Transaction, error) {
	if p.acquireTimeout == 0 {
		tx, err := p.db.BeginTx(ctx, nil)
		if err != nil {
			return nil, err
		}
		return &pgTx{tx: tx, pool: p.pool}, nil
	}
	conn, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	// database/sql rolls a transaction back when ctx ends. Return our
	// checked-out connection even if the caller then abandons its handle.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	return &pgTx{tx: tx, pool: p.pool, release: func() {
		if stop() {
			conn.Close()
		}
	}}, nil
}

func (p *pgBackend) Query(ctx context.Context, statement string, args ...any) (Result, error) {
	if p.acquireTimeout == 0 {
		return pgQuery(ctx, p.db, p.pool, statement, args...)
	}
	conn, err := p.acquire(ctx)
	if err != nil {
		return Result{}, err
	}
	defer conn.Close()
	return pgQuery(ctx, conn, p.pool, statement, args...)
}
func (p *pgBackend) Exec(ctx context.Context, statement string, args ...any) error {
	if p.acquireTimeout == 0 {
		return pgExec(ctx, p.db, p.pool, statement, args...)
	}
	conn, err := p.acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return pgExec(ctx, conn, p.pool, statement, args...)
}
func (p *pgTx) Query(c context.Context, s string, a ...any) (Result, error) {
	return pgQuery(c, p.tx, p.pool, s, a...)
}
func (p *pgTx) Exec(c context.Context, s string, a ...any) error {
	return pgExec(c, p.tx, p.pool, s, a...)
}
func (p *pgTx) Commit(context.Context) error {
	if p.release != nil {
		defer p.release()
	}
	return p.tx.Commit()
}
func (p *pgTx) Rollback(context.Context) error {
	if p.release != nil {
		defer p.release()
	}
	return p.tx.Rollback()
}

type sqlQuerier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func pgExec(ctx context.Context, db sqlExecutor, pool, statement string, args ...any) error {
	metrics.SubmitPostgresQuery(ctx, pool)
	_, err := db.ExecContext(ctx, statement, databaseArgs(args)...)
	return err
}

func pgQuery(ctx context.Context, q sqlQuerier, pool, s string, args ...any) (Result, error) {
	metrics.SubmitPostgresQuery(ctx, pool)
	out := Result{Rows: []map[string]any{}}
	rows, e := q.QueryContext(ctx, s, databaseArgs(args)...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	columns, e := rows.Columns()
	if e != nil {
		return out, e
	}
	types, e := rows.ColumnTypes()
	if e != nil {
		return out, e
	}
	for _, name := range columns {
		out.Fields = append(out.Fields, map[string]any{"name": name})
	}
	for rows.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range dest {
			dest[i] = &values[i]
		}
		if e = rows.Scan(dest...); e != nil {
			return out, e
		}
		row := map[string]any{}
		for i, col := range columns {
			v := values[i]
			if b, ok := v.([]byte); ok {
				v = string(b)
			}
			if v != nil && (types[i].DatabaseTypeName() == "INT8" || types[i].DatabaseTypeName() == "NUMERIC") {
				v = fmt.Sprint(v)
			}
			row[col] = v
		}
		out.Rows = append(out.Rows, row)
	}
	return out, rows.Err()
}

type pgliteBackend struct {
	// A transaction owns session from BEGIN through its final response.
	// The session also protects the deployment pins and the closed flag.
	pinned    map[string]bool
	session   pgliteSlot
	cmd       *exec.Cmd
	in        io.WriteCloser
	closed    bool
	responses chan []byte
	scanDone  chan struct{}
	scanError error
	notifyMu  sync.Mutex
	listeners map[string]map[*notificationQueue]struct{}
}
type pgliteTx struct {
	p      *pgliteBackend
	wire   pgliteSlot
	done   bool
	failed bool

	// A canceled submitted statement owns the backend session until its reply
	// is drained and ROLLBACK finishes. Closing abortDone publishes rollbackErr.
	abortCause  error
	abortDone   chan struct{}
	rollbackErr error
}

func openPGlite(ctx context.Context, directory string, inheritedLocks []*os.File) (Backend, error) {
	_, file, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(file), "../bridge/pglite.mjs")
	if directory == "" {
		directory = "memory://"
	}
	cmd := exec.CommandContext(ctx, "node", "--input-type=module", "--eval", bridge.PGlite, "--", script, directory)
	cmd.ExtraFiles = inheritedLocks
	cmd.Stderr = os.Stderr
	in, e := cmd.StdinPipe()
	if e != nil {
		return nil, e
	}
	out, e := cmd.StdoutPipe()
	if e != nil {
		return nil, e
	}
	if e = cmd.Start(); e != nil {
		return nil, e
	}
	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64*1024), 32*1024*1024)
	if !lines.Scan() {
		in.Close()
		processError := cmd.Wait()
		return nil, fmt.Errorf("PGlite did not become ready (process: %v, stdout: %v)", processError, lines.Err())
	}
	var ready struct{ Ready bool }
	if e = json.Unmarshal(lines.Bytes(), &ready); e != nil || !ready.Ready {
		in.Close()
		cmd.Wait()
		return nil, fmt.Errorf("invalid PGlite handshake")
	}
	p := &pgliteBackend{
		session: make(pgliteSlot, 1), pinned: make(map[string]bool),
		cmd: cmd, in: in, responses: make(chan []byte, 1), scanDone: make(chan struct{}),
		listeners: map[string]map[*notificationQueue]struct{}{},
	}
	go p.readResponses(lines)
	return p, nil
}
func (p *pgliteBackend) Dialect() string { return "pglite" }

// Each slot has capacity one. A transaction holds the backend slot and takes
// its own wire slot for each statement, including the final commit or rollback.
type pgliteSlot chan struct{}

func (s pgliteSlot) lockContext(ctx context.Context) error {
	// An uncontended caller checks cancellation again before sending SQL.
	select {
	case s <- struct{}{}:
		return nil
	default:
	}
	select {
	case s <- struct{}{}:
		if err := ctx.Err(); err != nil {
			s.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s pgliteSlot) lock()   { s <- struct{}{} }
func (s pgliteSlot) unlock() { <-s }

func (p *pgliteBackend) Close() error {
	p.session.lock()
	defer p.session.unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	p.in.Close()
	e := p.cmd.Wait()
	<-p.scanDone
	return e
}

type pgliteError struct{ Message, Code string }

func (e *pgliteError) Error() string    { return fmt.Sprintf("%s (%s)", e.Message, e.Code) }
func (e *pgliteError) SQLState() string { return e.Code }

func (p *pgliteBackend) submit(ctx context.Context, action, sql string, args ...any) error {
	if p.closed {
		return fmt.Errorf("PGlite is closed")
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	binaryParams := []int{}
	for i, arg := range args {
		if _, ok := arg.([]byte); ok {
			binaryParams = append(binaryParams, i)
		}
	}
	request, e := json.Marshal(map[string]any{"action": action, "sql": sql, "params": databaseArgs(args), "binaryParams": binaryParams})
	if e != nil {
		return e
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	if _, e = p.in.Write(append(request, '\n')); e != nil {
		return e
	}
	return nil
}

func (p *pgliteBackend) decodeResponse(responseData []byte, ok bool) (Result, error) {
	out := Result{Rows: []map[string]any{}}
	if !ok {
		return out, fmt.Errorf("PGlite transport ended: %v", p.scanError)
	}
	var response struct {
		Result
		Error *pgliteError
	}
	d := json.NewDecoder(strings.NewReader(string(responseData)))
	d.UseNumber()
	if e := d.Decode(&response); e != nil {
		return out, e
	}
	if response.Error != nil {
		return out, response.Error
	}
	return response.Result, nil
}

func (p *pgliteBackend) roundtrip(ctx context.Context, action, sql string, args ...any) (Result, error) {
	if err := p.submit(ctx, action, sql, args...); err != nil {
		return Result{Rows: []map[string]any{}}, err
	}
	data, ok := <-p.responses
	return p.decodeResponse(data, ok)
}

func (p *pgliteBackend) Query(c context.Context, s string, a ...any) (Result, error) {
	if err := p.session.lockContext(c); err != nil {
		return Result{Rows: []map[string]any{}}, err
	}
	defer p.session.unlock()
	return p.roundtrip(c, "query", s, a...)
}
func (p *pgliteBackend) Exec(c context.Context, s string, a ...any) error {
	if err := p.session.lockContext(c); err != nil {
		return err
	}
	defer p.session.unlock()
	action := "query"
	if len(a) == 0 {
		action = "exec"
	}
	_, e := p.roundtrip(c, action, s, a...)
	return e
}
func (p *pgliteBackend) Begin(c context.Context) (Transaction, error) {
	if err := p.session.lockContext(c); err != nil {
		return nil, err
	}
	if _, e := p.roundtrip(c, "query", "BEGIN"); e != nil {
		p.session.unlock()
		return nil, e
	}
	return &pgliteTx{p: p, wire: make(pgliteSlot, 1)}, nil
}
func (t *pgliteTx) Query(c context.Context, s string, a ...any) (Result, error) {
	if err := t.wire.lockContext(c); err != nil {
		return Result{}, err
	}
	defer t.wire.unlock()
	if t.done {
		return Result{}, fmt.Errorf("transaction is closed")
	}
	if err := t.p.submit(c, "query", s, a...); err != nil {
		t.failed = true
		return Result{Rows: []map[string]any{}}, err
	}
	var data []byte
	var ok, pendingReply bool
	select {
	case data, ok = <-t.p.responses:
	case <-c.Done():
		pendingReply = true
	}
	if err := c.Err(); err != nil {
		t.done = true
		t.abortCause = err
		t.abortDone = make(chan struct{})
		go t.rollbackSubmitted(pendingReply)
		return Result{}, t.abortCause
	}
	r, e := t.p.decodeResponse(data, ok)
	if e != nil {
		t.failed = true
	}
	if e == nil && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(s)), "ROLLBACK TO ") {
		t.failed = false
	}
	return r, e
}

// The engine can still be computing when the caller leaves. Keep the sole
// connection until both the statement and its rollback have answered.
func (t *pgliteTx) rollbackSubmitted(pendingReply bool) {
	defer close(t.abortDone)
	defer t.p.session.unlock()
	if pendingReply {
		if _, ok := <-t.p.responses; !ok {
			t.rollbackErr = fmt.Errorf("PGlite transport ended during canceled statement: %w", t.p.scanError)
			t.p.in.Close()
			return
		}
	}
	_, t.rollbackErr = t.p.roundtrip(context.Background(), "query", "ROLLBACK")
	if t.rollbackErr != nil {
		// An unconfirmed rollback cannot hand its session to another caller.
		t.p.in.Close()
	}
}

func (t *pgliteTx) Exec(c context.Context, s string, a ...any) error {
	_, e := t.Query(c, s, a...)
	return e
}
func (t *pgliteTx) finish(c context.Context, command string) error {
	t.wire.lock()
	defer t.wire.unlock()
	if t.abortDone != nil {
		<-t.abortDone
		if command == "COMMIT" {
			return errors.Join(t.abortCause, t.rollbackErr)
		}
		return t.rollbackErr
	}
	if t.done {
		return nil
	}
	defer t.p.session.unlock()
	t.done = true
	if command == "COMMIT" && (t.failed || c.Err() != nil) {
		_, rollbackErr := t.p.roundtrip(context.Background(), "query", "ROLLBACK")
		if c.Err() != nil {
			return c.Err()
		}
		if rollbackErr != nil {
			return rollbackErr
		}
		return fmt.Errorf("cannot commit failed transaction")
	}
	// After deciding to commit or roll back, receive the database outcome
	// before releasing the connection, even if c is canceled in between.
	_, e := t.p.roundtrip(context.Background(), "query", command)
	return e
}
func (t *pgliteTx) Commit(c context.Context) error   { return t.finish(c, "COMMIT") }
func (t *pgliteTx) Rollback(c context.Context) error { return t.finish(c, "ROLLBACK") }
