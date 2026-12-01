// Package store keeps durable sync data separate from journaled indexing data.
package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ysh0566/ponder-go/checkpoint"
	"github.com/ysh0566/ponder-go/internal/pgvalue"
	"github.com/ysh0566/ponder-go/metrics"
	"github.com/ysh0566/ponder-go/schema"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

type Store struct {
	staged                   bool
	deploymentSession        *deploymentSession
	leaseToken               string
	leaseTimeout             int64
	managedFinite            *ManagedFinite
	managedLive              *ManagedLive
	viewsSchema              string
	profileState             *CacheProfile
	protocol                 atomic.Pointer[ProtocolCache]
	Backend                  Backend
	Namespace, SyncNamespace string
	Schema                   schema.Schema
	Ordering                 schema.Ordering
	mu                       sync.Mutex
	changes                  QueryChanges
}
type Change struct{ Tables []string }
type Event struct {
	ID         string                `json:"id"`
	Checkpoint checkpoint.Checkpoint `json:"checkpoint"`
	Name       string                `json:"name"`
	Payload    json.RawMessage       `json:"payload"`
}
type Writer struct {
	metrics  *metrics.Registry
	advanced bool
	s        *Store
	tx       Transaction
	event    Event
	encoded  string
	changed  map[string]bool
	err      error
	ormMu    sync.Mutex
	orm      *IndexingStore
	closed   atomic.Bool
}

// Bind measurements to the transaction so callbacks can supply their own context.
func (s *Store) newWriter(ctx context.Context, tx Transaction, event Event, encoded string) *Writer {
	return &Writer{s: s, tx: tx, event: event, encoded: encoded, changed: map[string]bool{}, metrics: metrics.Handlers(ctx)}
}

type Row map[string]any
type WriteMode int

// Storage changes use a fresh default shadow. Explicit older namespaces are
// rejected by the fingerprint instead of silently rewriting an undo journal.
func journalVersion(ordering schema.Ordering, staged bool) string {
	if ordering == schema.Multichain && !staged {
		return "v4"
	}
	return "v3"
}

const (
	Insert WriteMode = iota
	Upsert
	Update
	Delete
)

func New(ctx context.Context, backend Backend, model schema.Schema, namespace string, ordering schema.Ordering) (*Store, error) {
	return newStore(ctx, backend, model, namespace, ordering, false)
}

// DefaultNamespace returns the schema that New and OpenExisting use when no
// namespace is supplied. Projects can use it before opening their database.
func DefaultNamespace(model schema.Schema, ordering schema.Ordering) string {
	return defaultNamespace(model, ordering, false)
}

func defaultNamespace(model schema.Schema, ordering schema.Ordering, staged bool) string {
	if ordering == "" {
		ordering = schema.Multichain
	}
	prefix := "shadow"
	if staged {
		prefix = "actions"
	}
	encoded, _ := json.Marshal(model)
	hash := sha256.Sum256(encoded)
	return fmt.Sprintf("ponder_go_%s_%s_%x", prefix, journalVersion(ordering, staged), hash[:6])
}

func describeStore(backend Backend, model schema.Schema, namespace string, ordering schema.Ordering, staged bool) (*Store, error) {
	if ordering == "" {
		ordering = schema.Multichain
	}
	if e := model.Validate(ordering); e != nil {
		return nil, e
	}
	if namespace == "" {
		namespace = defaultNamespace(model, ordering, staged)
	}
	if err := schema.ValidateNamespaces(namespace, ""); err != nil {
		return nil, err
	}
	if !schema.Identifier(namespace) || len(namespace) > 45 || !strings.HasPrefix(namespace, "ponder_go_") {
		return nil, fmt.Errorf("task schemas must start with ponder_go_ and contain at most 45 identifier characters")
	}
	return &Store{Backend: backend, Namespace: namespace, SyncNamespace: namespace + "_sync", Schema: model, Ordering: ordering, profileState: NewCacheProfile(), staged: staged}, nil
}

func newStore(ctx context.Context, backend Backend, model schema.Schema, namespace string, ordering schema.Ordering, staged bool) (*Store, error) {
	s, e := describeStore(backend, model, namespace, ordering, staged)
	if e != nil {
		return nil, e
	}
	tx, e := backend.Begin(ctx)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(context.Background())
	if e = s.lock(ctx, tx); e != nil {
		return nil, e
	}
	if e = s.initializeInternal(ctx, tx); e != nil {
		return nil, e
	}
	if e = s.checkUnmanaged(ctx, tx); e != nil {
		return nil, e
	}
	if e = s.createUserObjects(ctx, tx, true); e != nil {
		return nil, e
	}
	if e = s.recordDeployment(ctx, tx); e != nil {
		return nil, e
	}
	// The namespace transaction lock serializes registration with publication and prune.
	if pg, ok := backend.(*pgBackend); ok {
		if s.deploymentSession, e = pg.pinDeployment(ctx, s.Namespace); e != nil {
			return nil, e
		}
	}
	if e = tx.Commit(ctx); e != nil {
		return nil, e
	}
	return s, nil
}

func (s *Store) checkUnmanaged(ctx context.Context, tx Transaction) error {
	managed, e := tx.Query(ctx, "SELECT to_regclass($1)::text AS name", s.internal("_ponder_go_app"))
	if e != nil {
		return e
	}
	if len(managed.Rows) > 0 && managed.Rows[0]["name"] != nil {
		return fmt.Errorf("managed namespace requires the database lifecycle")
	}
	return nil
}

func (s *Store) storageFingerprint() (string, error) {
	encoded, err := json.Marshal(s.Schema)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("json-%s:%x:%s:staged=%t", journalVersion(s.Ordering, s.staged), sha256.Sum256(encoded), s.Ordering, s.staged), nil
}

func (s *Store) verifyStorageMarkers(ctx context.Context, tx Transaction, fingerprint string) error {
	markers, err := tx.Query(ctx, "SELECT (SELECT value FROM "+s.internal("_ponder_go_meta")+" WHERE key='fingerprint') AS fingerprint, "+
		"(SELECT value FROM "+s.syncTable("_ponder_go_meta")+" WHERE key='owner') AS owner")
	if err != nil {
		return err
	}
	if len(markers.Rows) != 1 || markers.Rows[0]["fingerprint"] != fingerprint {
		return &MigrationError{Message: "schema, ordering, or storage format changed; rebuild into a new shadow schema"}
	}
	if markers.Rows[0]["owner"] != s.Namespace {
		return &MigrationError{Message: "sync schema owner is missing or differs; rebuild into a new shadow schema"}
	}
	return nil
}

func (s *Store) initializeInternal(ctx context.Context, tx Transaction) error {
	namespace := s.Namespace
	fingerprint, e := s.storageFingerprint()
	if e != nil {
		return e
	}
	// Both namespaces and their identifying rows are committed together on first open.
	found, e := tx.Query(ctx, `SELECT n.nspname, c.relkind = 'r' AND c.relpersistence = 'p' AS has_meta
		FROM pg_namespace n LEFT JOIN pg_class c ON c.relnamespace = n.oid AND c.relname = '_ponder_go_meta'
		WHERE n.nspname IN ($1,$2)`, namespace, s.SyncNamespace)
	if e != nil {
		return e
	}
	fresh := len(found.Rows) == 0
	if !fresh {
		for _, row := range found.Rows {
			if row["has_meta"] != true {
				return &MigrationError{Message: fmt.Sprintf("refusing to adopt an existing unowned schema %s", row["nspname"])}
			}
		}
		if len(found.Rows) != 2 {
			return &MigrationError{Message: "incomplete storage namespace pair; rebuild into a new shadow schema"}
		}
		if e = s.verifyStorageMarkers(ctx, tx, fingerprint); e != nil {
			return e
		}
	}
	if fresh {
		if e = tx.Exec(ctx, "CREATE SCHEMA "+schema.Quote(namespace)); e != nil {
			return e
		}
		if e = tx.Exec(ctx, "CREATE SCHEMA "+schema.Quote(s.SyncNamespace)); e != nil {
			return e
		}
	}
	statements := []string{
		"CREATE TABLE IF NOT EXISTS " + s.syncTable("_ponder_go_meta") + " (key text PRIMARY KEY,value text NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_meta") + " (key text PRIMARY KEY,value text NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_journal") + " (operation_id bigserial PRIMARY KEY, table_name text NOT NULL, row_key jsonb NOT NULL, before_row json, row_data json NOT NULL, operation smallint NOT NULL, checkpoint char(75) NOT NULL, chain_id numeric NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_chains") + " (chain_id numeric PRIMARY KEY,chain_name text NOT NULL UNIQUE)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_events") + " (event_id text PRIMARY KEY, checkpoint char(75) NOT NULL, chain_id numeric NOT NULL, operation_boundary bigint NOT NULL, operation_end bigint NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_progress") + " (chain_id numeric PRIMARY KEY, checkpoint char(75) NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_runtime_cursor") + " (chain_id numeric PRIMARY KEY, checkpoint char(75) NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.internal("_ponder_go_finalized") + " (chain_id numeric PRIMARY KEY, checkpoint char(75) NOT NULL, safe_checkpoint char(75) NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.syncTable("blocks") + " (chain_id numeric NOT NULL,number numeric NOT NULL,hash text NOT NULL,parent_hash text NOT NULL,timestamp numeric NOT NULL,payload jsonb NOT NULL,PRIMARY KEY(chain_id,number))",
		"CREATE TABLE IF NOT EXISTS " + s.syncTable("intervals") + " (chain_id numeric NOT NULL,filter text NOT NULL,start_block numeric NOT NULL,end_block numeric NOT NULL,PRIMARY KEY(chain_id,filter,start_block,end_block))",
		"CREATE TABLE IF NOT EXISTS " + s.syncTable("rpc_cache") + " (key text PRIMARY KEY,value jsonb NOT NULL)",
		"CREATE TABLE IF NOT EXISTS " + s.syncTable("factory_addresses") + " (factory_id text NOT NULL,chain_id numeric NOT NULL,address text NOT NULL,block_number numeric NOT NULL,block_hash text NOT NULL,log_index numeric NOT NULL,PRIMARY KEY(factory_id,chain_id,block_number,log_index,address))",
	}
	if !s.staged && s.Ordering == schema.Multichain {
		statements = append(statements, "CREATE INDEX IF NOT EXISTS _ponder_go_events_chain_checkpoint ON "+s.internal("_ponder_go_events")+" (chain_id, checkpoint, operation_boundary)")
	}
	for _, sql := range statements {
		if e = tx.Exec(ctx, sql); e != nil {
			return e
		}
	}
	if !fresh {
		return nil
	}
	if e = tx.Exec(ctx, "INSERT INTO "+s.syncTable("_ponder_go_meta")+" VALUES ('owner',$1)", namespace); e != nil {
		return e
	}
	return tx.Exec(ctx, "INSERT INTO "+s.internal("_ponder_go_meta")+" VALUES ('fingerprint',$1)", fingerprint)
}

func (s *Store) createUserObjects(ctx context.Context, tx Transaction, indexes bool) error {
	if e := s.createSchemaObjects(ctx, tx); e != nil {
		return e
	}
	for _, t := range s.Schema.Tables {
		if e := tx.Exec(ctx, s.Schema.TableDDL(t, s.Namespace)); e != nil {
			return e
		}
	}
	if indexes {
		if e := s.createIndexes(ctx, tx); e != nil {
			return e
		}
	}
	if e := s.createViews(ctx, tx); e != nil {
		return e
	}
	if e := s.createWriteGuards(ctx, tx); e != nil {
		return e
	}
	if !s.staged {
		if e := s.createJournalTriggers(ctx, tx); e != nil {
			return e
		}
	}
	return nil
}

func (s *Store) createIndexes(ctx context.Context, tx Transaction) error {
	for _, t := range s.Schema.Tables {
		for _, idx := range t.Indexes {
			if err := s.createIndex(ctx, tx, t.Name, idx, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) internal(name string) string {
	return schema.Quote(s.Namespace) + "." + schema.Quote(name)
}
func (s *Store) table(name string) string { return s.internal(name) }
func (s *Store) syncTable(name string) string {
	return schema.Quote(s.SyncNamespace) + "." + schema.Quote(name)
}
func (s *Store) model(name string) (schema.Table, error) {
	for _, t := range s.Schema.Tables {
		if t.Name == name {
			return t, nil
		}
	}
	return schema.Table{}, fmt.Errorf("unknown table %q", name)
}
func (s *Store) lock(ctx context.Context, tx Transaction) error {
	if pin := s.deploymentSession; pin != nil {
		// A pooled connection may survive the loss of the dedicated session. Fence
		// this handle before it can write into a pruned and re-created namespace.
		r, err := tx.Query(ctx, `WITH locked AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended($1,0)))
   SELECT EXISTS(SELECT FROM pg_stat_get_activity($2) WHERE backend_start=$3) AS active FROM locked`, s.Namespace, pin.pid, pin.started)
		if err != nil {
			return err
		}
		if len(r.Rows) != 1 || r.Rows[0]["active"] != true {
			return errDeploymentDisconnected
		}
		return nil
	}
	if s.Backend.Dialect() == "postgres" {
		return tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", s.Namespace)
	}
	return nil
}
func (s *Store) Apply(ctx context.Context, event Event, handler func(*Writer) error) error {
	if s.managedLive != nil {
		return s.managedLive.rejectLegacy(ctx)
	}
	if handler == nil {
		return fmt.Errorf("event handler is required")
	}
	return s.apply(ctx, event, handler)
}

// RecordBlockCompletion records progress even when no callback matched. A fork
// through an empty block does not invalidate callbacks on another chain.
func (s *Store) RecordBlockCompletion(ctx context.Context, b SyncBlock) error {
	if s.managedLive != nil {
		return s.managedLive.rejectLegacy(ctx)
	}
	event := Event{ID: b.CompletionID(), Checkpoint: checkpoint.Block(b.Timestamp, b.ChainID, b.Number, true)}
	return s.apply(ctx, event, nil)
}

func (s *Store) apply(ctx context.Context, event Event, handler func(*Writer) error) error {
	if s.staged {
		return fmt.Errorf("staged actions store cannot use atomic Apply")
	}
	encoded, e := checkpoint.Encode(event.Checkpoint)
	if e != nil {
		return e
	}
	if event.ID == "" {
		return fmt.Errorf("event ID is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := metrics.Historical(ctx)
	begin := r.StartTransform("begin")
	tx, e := s.Backend.Begin(ctx)
	if e != nil {
		return e
	}
	begin()
	defer tx.Rollback(context.Background())
	if e = s.lock(ctx, tx); e != nil {
		return e
	}
	if e = s.eventContext(ctx, tx, encoded, event.Checkpoint.ChainID, false); e != nil {
		return e
	}
	existing, e := tx.Query(ctx, "SELECT event_id FROM "+s.internal("_ponder_go_events")+" WHERE event_id=$1", event.ID)
	if e != nil {
		return e
	}
	if len(existing.Rows) > 0 {
		return nil
	}
	final, e := tx.Query(ctx, "SELECT safe_checkpoint AS checkpoint FROM "+s.internal("_ponder_go_finalized")+" WHERE chain_id=$1", event.Checkpoint.ChainID)
	if e != nil {
		return e
	}
	if len(final.Rows) > 0 && encoded <= fmt.Sprint(final.Rows[0]["checkpoint"]) {
		return fmt.Errorf("event is at or before finalized checkpoint")
	}
	progressQuery := "SELECT checkpoint FROM " + s.internal("_ponder_go_progress") + " WHERE chain_id=$1"
	progressArgs := []any{event.Checkpoint.ChainID}
	if s.Ordering == schema.Omnichain {
		progressQuery = "SELECT checkpoint FROM " + s.internal("_ponder_go_progress") + " ORDER BY checkpoint DESC LIMIT 1"
		progressArgs = nil
	}
	progress, e := tx.Query(ctx, progressQuery, progressArgs...)
	if e != nil {
		return e
	}
	if len(progress.Rows) > 0 && encoded < fmt.Sprint(progress.Rows[0]["checkpoint"]) {
		return fmt.Errorf("event checkpoint regressed; rollback first")
	}
	position := "SELECT COALESCE(MAX(operation_id),0)::text AS id FROM " + s.internal("_ponder_go_journal")
	var positionArgs []any
	if s.Ordering == schema.Multichain {
		// The journal and receipts share one sequence under the namespace lock.
		// A callback owns an interval even when it produces no business writes.
		position = "SELECT nextval(pg_get_serial_sequence($1,'operation_id'))::text AS id"
		positionArgs = []any{s.internal("_ponder_go_journal")}
	}
	boundary, e := tx.Query(ctx, position, positionArgs...)
	if e != nil {
		return e
	}
	w := s.newWriter(ctx, tx, event, encoded)
	defer w.closed.Store(true)
	if handler != nil {
		e = handler(w)
	}
	w.closed.Store(true)
	if e != nil {
		return e
	}
	if orm := w.indexingSession(); orm != nil {
		load := r.StartTransform("load")
		if e = orm.Cache.flush(ctx, false); e != nil {
			return e
		}
		load()
	}
	if w.err != nil {
		return w.err
	}
	end := boundary
	if handler != nil {
		end, e = tx.Query(ctx, position, positionArgs...)
		if e != nil {
			return e
		}
	}
	mutations, e := tx.Query(ctx, "SELECT DISTINCT table_name FROM "+s.internal("_ponder_go_journal")+" WHERE operation_id>$1", boundary.Rows[0]["id"])
	if e != nil {
		return e
	}
	for _, row := range mutations.Rows {
		w.changed[fmt.Sprint(row["table_name"])] = true
	}
	if e = tx.Exec(ctx, "INSERT INTO "+s.internal("_ponder_go_events")+" VALUES ($1,$2,$3,$4,$5)", event.ID, encoded, event.Checkpoint.ChainID, boundary.Rows[0]["id"], end.Rows[0]["id"]); e != nil {
		return e
	}
	if e = tx.Exec(ctx, "INSERT INTO "+s.internal("_ponder_go_progress")+" VALUES ($1,$2) ON CONFLICT(chain_id) DO UPDATE SET checkpoint=excluded.checkpoint", event.Checkpoint.ChainID, encoded); e != nil {
		return e
	}
	commit := r.StartTransform("commit")
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	commit()
	tables := []string{}
	for name := range w.changed {
		tables = append(tables, name)
	}
	s.notify(tables)
	return nil
}
func keyWhere(t schema.Table, row Row, start int) (string, []any, error) {
	clauses := []string{}
	values := []any{}
	for _, k := range t.Keys() {
		v, ok := row[k]
		if !ok || v == nil {
			return "", nil, fmt.Errorf("missing primary key %s", k)
		}
		// A text parameter keeps nested keys identical on both drivers, including
		// when a key is read back from the undo journal as slices of interfaces.
		kind := reflect.ValueOf(v).Kind()
		if kind == reflect.Slice || kind == reflect.Array {
			for _, column := range t.Columns {
				if column.Name != k {
					continue
				}
				if strings.HasSuffix(column.Type, "[][]") {
					text, err := pgvalue.ArrayText(column.Type, v)
					if err != nil {
						return "", nil, err
					}
					v = text
				}
				break
			}
		}
		clauses = append(clauses, fmt.Sprintf("%s=$%d", schema.Quote(k), start+len(values)))
		values = append(values, v)
	}
	return strings.Join(clauses, " AND "), values, nil
}
func snapshot(ctx context.Context, q Querier, table string, t schema.Table, key Row) (*string, error) {
	where, values, e := keyWhere(t, key, 1)
	if e != nil {
		return nil, e
	}
	r, e := q.Query(ctx, "SELECT row_to_json(t)::text AS snapshot FROM "+table+" AS t WHERE "+where, values...)
	if e != nil {
		return nil, e
	}
	if len(r.Rows) == 0 {
		return nil, nil
	}
	s := fmt.Sprint(r.Rows[0]["snapshot"])
	return &s, nil
}
func (w *Writer) Find(ctx context.Context, name string, key Row) (Row, error) {
	if w.closed.Load() {
		return nil, &NonRetryableUserError{Message: "A store API method was called after the indexing function returned."}
	}
	chain, present := key["chain_id"]
	if err := w.checkChainKey(name, "find", chain, present); err != nil {
		return nil, err
	}
	if orm := w.indexingSession(); orm != nil {
		if e := orm.Cache.Flush(ctx, name); e != nil {
			return nil, e
		}
	}
	return w.findPhysical(ctx, name, key)
}

// findPhysical is used for cache misses while the cache lock is held. The
// public Find boundary first makes pending writes visible to direct callers.
func (w *Writer) findPhysical(ctx context.Context, name string, key Row) (Row, error) {
	t, e := w.s.model(name)
	if e != nil {
		return nil, e
	}
	before, e := snapshot(ctx, w.tx, w.s.table(name), t, key)
	if before == nil || e != nil {
		return nil, e
	}
	return decodeSnapshot(t, *before)
}
func (w *Writer) Write(ctx context.Context, name string, row Row, mode WriteMode) (err error) {
	if w.closed.Load() {
		return &NonRetryableUserError{Message: "A store API method was called after the indexing function returned."}
	}
	defer func() {
		if err != nil {
			w.err = errors.Join(w.err, err)
		}
	}()
	if orm := w.indexingSession(); orm != nil {
		if e := orm.Cache.Flush(ctx); e != nil {
			return e
		}
		orm.Cache.Invalidate()
		orm.Cache.Clear()
	}
	t, e := w.s.model(name)
	if e != nil {
		return e
	}
	allowed := map[string]schema.Column{}
	for _, c := range t.Columns {
		allowed[c.Name] = c
	}
	for c := range row {
		if _, ok := allowed[c]; !ok {
			return fmt.Errorf("unknown column %s.%s", name, c)
		}
	}
	if w.s.Ordering == schema.Isolated && fmt.Sprint(row["chain_id"]) != strconv.FormatUint(w.event.Checkpoint.ChainID, 10) {
		return fmt.Errorf("isolated write must match event chain")
	}
	where, keyValues, e := keyWhere(t, row, 1)
	if e != nil {
		return e
	}
	before, e := snapshot(ctx, w.tx, w.s.table(name), t, row)
	if e != nil {
		return e
	}
	if mode == Update && before == nil {
		return fmt.Errorf("cannot update missing row")
	}
	if mode == Insert && before != nil {
		return fmt.Errorf("duplicate primary key")
	}
	if mode == Delete && before == nil {
		return nil
	}
	if before != nil && mode != Insert && mode != Delete {
		columns := []string{}
		for c := range row {
			isKey := false
			for _, k := range t.Keys() {
				isKey = isKey || c == k
			}
			if !isKey {
				columns = append(columns, c)
			}
		}
		sort.Strings(columns)
		if len(columns) > 0 {
			sets := []string{}
			args := []any{}
			for _, c := range columns {
				parameter, err := w.s.directParameter(allowed[c], row[c], &args)
				if err != nil {
					return err
				}
				sets = append(sets, schema.Quote(c)+"="+parameter)
			}
			where, keys, err := keyWhere(t, row, len(args)+1)
			if err != nil {
				return err
			}
			args = append(args, keys...)
			e = w.tx.Exec(ctx, "UPDATE "+w.s.table(name)+" SET "+strings.Join(sets, ",")+" WHERE "+where, args...)
		}
	} else if mode == Delete {
		e = w.tx.Exec(ctx, "DELETE FROM "+w.s.table(name)+" WHERE "+where, keyValues...)
	} else {
		values := Row{}
		for k, v := range row {
			values[k] = v
		}
		if before == nil {
			for _, c := range t.Columns {
				if _, ok := values[c.Name]; !ok && c.Default != nil {
					values[c.Name] = c.Default
				}
			}
		}
		columns := []string{}
		for col := range values {
			columns = append(columns, col)
		}
		sort.Strings(columns)
		names, params, updates := []string{}, []string{}, []string{}
		args := []any{}
		pk := map[string]bool{}
		for _, k := range t.Keys() {
			pk[k] = true
		}
		for _, c := range columns {
			parameter, err := w.s.directParameter(allowed[c], values[c], &args)
			if err != nil {
				return err
			}
			names = append(names, schema.Quote(c))
			params = append(params, parameter)
			if !pk[c] {
				updates = append(updates, schema.Quote(c)+"=excluded."+schema.Quote(c))
			}
		}
		sql := "INSERT INTO " + w.s.table(name) + " (" + strings.Join(names, ",") + ") VALUES (" + strings.Join(params, ",") + ")"
		if mode == Upsert || mode == Update {
			keys := []string{}
			for _, k := range t.Keys() {
				keys = append(keys, schema.Quote(k))
			}
			sql += " ON CONFLICT (" + strings.Join(keys, ",") + ") "
			if len(updates) == 0 {
				sql += "DO NOTHING"
			} else {
				sql += "DO UPDATE SET " + strings.Join(updates, ",")
			}
		}
		e = w.tx.Exec(ctx, sql, args...)
	}
	if e != nil {
		return e
	}
	w.changed[name] = true
	return nil
}

// DeleteRow returns whether a row existed, matching the indexing-store delete
// result. It uses the same transaction and trigger journal as all other writes.
func (w *Writer) DeleteRow(ctx context.Context, name string, key Row) (bool, error) {
	row, e := w.Find(ctx, name, key)
	if e != nil || row == nil {
		return false, e
	}
	if e = w.Write(ctx, name, key, Delete); e != nil {
		return false, e
	}
	return true, nil
}
func (s *Store) Read(ctx context.Context, name string) (Result, error) {
	if _, e := s.model(name); e != nil {
		return Result{}, e
	}
	return s.Backend.Query(ctx, "SELECT * FROM "+s.table(name))
}
func (s *Store) Progress(ctx context.Context) (map[string]string, error) {
	return s.readProgress(ctx, s.Backend, false)
}

// ChainProgress returns the latest committed event or block checkpoint for a chain.
func (s *Store) ChainProgress(ctx context.Context, chain uint64) (string, error) {
	rows, err := databaseQuery(ctx, s.Backend, "select_checkpoints", "SELECT checkpoint FROM "+s.internal("_ponder_go_progress")+" WHERE chain_id=$1", chain)
	if err != nil || len(rows.Rows) == 0 {
		return "", err
	}
	return fmt.Sprint(rows.Rows[0]["checkpoint"]), nil
}

func (s *Store) readProgress(ctx context.Context, q Querier, named bool) (map[string]string, error) {
	table := s.internal("_ponder_go_progress")
	sql := "SELECT chain_id::text AS chain,checkpoint FROM " + table
	if named {
		sql = "SELECT c.chain_name AS chain,p.checkpoint FROM " + table + " p JOIN " + s.internal("_ponder_go_chains") + " c USING(chain_id)"
	}
	r, e := databaseQuery(ctx, q, "select_checkpoints", sql)
	if e != nil {
		return nil, e
	}
	m := map[string]string{}
	for _, row := range r.Rows {
		m[fmt.Sprint(row["chain"])] = fmt.Sprint(row["checkpoint"])
	}
	return m, nil
}
func (s *Store) Subscribe() (chan Change, func()) { return s.changes.Subscribe() }
func (s *Store) notify(tables []string)           { s.changes.notify(tables) }
func (s *Store) QueryChanges() *QueryChanges      { return &s.changes }
