package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"

	"modernc.org/sqlite"
)

const (
	maxCachedStmts    = 256  // Bounded prepared statements per physical SQLite connection.
	maxSeenStmts      = 512  // Bounded 2-hit admission ring so one-off dynamic SQL is never cached.
	maxCachedQueryLen = 4096 // Upper bound on a single cached SQL string.
)

func openCached(dsn string, maxStmts int) (*sql.DB, error) {
	base, err := sqlite.NewConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(&stmtConnector{Connector: base, maxStmts: maxStmts}), nil
}

type stmtConnector struct {
	driver.Connector
	maxStmts int
}

func (c *stmtConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	maxStmts := c.maxStmts
	if maxStmts <= 0 {
		maxStmts = maxCachedStmts
	}
	return newCachedConn(conn, maxStmts), nil
}

type cachedStmt struct {
	query      string
	stmt       driver.Stmt
	exec       driver.StmtExecContext
	queryer    driver.StmtQueryContext
	inUse      bool
	prev, next *cachedStmt
}

// cachedConn wraps one SQLite driver.Conn with a bounded per-connection LRU
// cache of prepared statements. database/sql serializes all calls on a single
// driver.Conn, so no mutex is needed here.
type cachedConn struct {
	inner    driver.Conn
	maxStmts int

	stmts      map[string]*cachedStmt
	head, tail *cachedStmt // Most-recently used at head; least-recently used at tail.

	// Bounded ring for 2-hit admission: a query is only prepared and cached once
	// the exact same SQL string runs at least twice on this connection.
	seen     map[string]struct{}
	seenRing []string
	seenPos  int
}

func newCachedConn(inner driver.Conn, maxStmts int) *cachedConn {
	return &cachedConn{
		inner:    inner,
		maxStmts: maxStmts,
		stmts:    make(map[string]*cachedStmt),
		seen:     make(map[string]struct{}),
		seenRing: make([]string, maxSeenStmts),
	}
}

var (
	_ driver.Conn               = (*cachedConn)(nil)
	_ driver.ConnBeginTx        = (*cachedConn)(nil)
	_ driver.ConnPrepareContext = (*cachedConn)(nil)
	_ driver.ExecerContext      = (*cachedConn)(nil)
	_ driver.QueryerContext     = (*cachedConn)(nil)
	_ driver.Pinger             = (*cachedConn)(nil)
	_ driver.SessionResetter    = (*cachedConn)(nil)
	_ driver.Validator          = (*cachedConn)(nil)
)

// Unwrap exposes the underlying SQLite driver connection (e.g. for sqlite.Limit).
func (c *cachedConn) Unwrap() driver.Conn { return c.inner }

func (c *cachedConn) Prepare(query string) (driver.Stmt, error) {
	return c.inner.Prepare(query)
}

func (c *cachedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	return c.inner.(driver.ConnPrepareContext).PrepareContext(ctx, query)
}

func (c *cachedConn) Begin() (driver.Tx, error) {
	return c.inner.Begin()
}

func (c *cachedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.inner.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c *cachedConn) Ping(ctx context.Context) error {
	return c.inner.(driver.Pinger).Ping(ctx)
}

func (c *cachedConn) ResetSession(ctx context.Context) error {
	return c.inner.(driver.SessionResetter).ResetSession(ctx)
}

func (c *cachedConn) IsValid() bool {
	return c.inner.(driver.Validator).IsValid()
}

func (c *cachedConn) Close() error {
	var errs []error
	for e := c.head; e != nil; e = e.next {
		if err := e.stmt.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	c.stmts = nil
	c.head, c.tail = nil, nil
	c.seen = nil
	c.seenRing = nil
	if err := c.inner.Close(); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (c *cachedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	entry, ok, err := c.acquire(ctx, query)
	if err != nil {
		return nil, err
	}
	if !ok {
		return c.inner.(driver.ExecerContext).ExecContext(ctx, query, args)
	}
	defer func() { entry.inUse = false }()
	return entry.exec.ExecContext(ctx, args)
}

func (c *cachedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	entry, ok, err := c.acquire(ctx, query)
	if err != nil {
		return nil, err
	}
	if !ok {
		return c.inner.(driver.QueryerContext).QueryContext(ctx, query, args)
	}
	r, err := entry.queryer.QueryContext(ctx, args)
	if err != nil {
		entry.inUse = false
		return nil, err
	}
	return wrapRows(r, entry), nil
}

// acquire returns an exclusive cached statement for query, or ok=false to run
// uncached (for uncacheable SQL, first-seen queries, or nested reuse of an open
// query on the same connection).
func (c *cachedConn) acquire(ctx context.Context, query string) (*cachedStmt, bool, error) {
	if e, ok := c.stmts[query]; ok {
		c.moveFront(e)
		if e.inUse {
			return nil, false, nil
		}
		e.inUse = true
		return e, true, nil
	}
	if !cacheableSQL(query) {
		return nil, false, nil
	}
	if _, seen := c.seen[query]; !seen {
		c.recordSeen(query)
		return nil, false, nil
	}
	if len(c.stmts) >= c.maxStmts && !c.evictOne() {
		return nil, false, nil
	}
	stmt, err := c.inner.(driver.ConnPrepareContext).PrepareContext(ctx, query)
	if err != nil {
		return nil, false, err
	}
	exec, okExec := stmt.(driver.StmtExecContext)
	queryer, okQuery := stmt.(driver.StmtQueryContext)
	if !okExec || !okQuery {
		_ = stmt.Close()
		return nil, false, nil
	}
	delete(c.seen, query)
	e := &cachedStmt{query: query, stmt: stmt, exec: exec, queryer: queryer, inUse: true}
	c.stmts[query] = e
	c.pushFront(e)
	return e, true, nil
}

func (c *cachedConn) recordSeen(query string) {
	if old := c.seenRing[c.seenPos]; old != "" {
		delete(c.seen, old)
	}
	c.seenRing[c.seenPos] = query
	c.seenPos = (c.seenPos + 1) % len(c.seenRing)
	c.seen[query] = struct{}{}
}

func (c *cachedConn) pushFront(e *cachedStmt) {
	e.prev = nil
	e.next = c.head
	if c.head != nil {
		c.head.prev = e
	} else {
		c.tail = e
	}
	c.head = e
}

func (c *cachedConn) remove(e *cachedStmt) {
	if e.prev != nil {
		e.prev.next = e.next
	} else {
		c.head = e.next
	}
	if e.next != nil {
		e.next.prev = e.prev
	} else {
		c.tail = e.prev
	}
	e.prev, e.next = nil, nil
}

func (c *cachedConn) moveFront(e *cachedStmt) {
	if e == c.head {
		return
	}
	c.remove(e)
	c.pushFront(e)
}

func (c *cachedConn) evictOne() bool {
	for e := c.tail; e != nil; e = e.prev {
		if e.inUse {
			continue
		}
		c.remove(e)
		delete(c.stmts, e.query)
		_ = e.stmt.Close()
		return true
	}
	return false
}

// cacheableSQL allows only single-statement DML, queries, and savepoint control.
// Multi-statement scripts, DDL, PRAGMA, and transaction boundaries are never cached.
func cacheableSQL(query string) bool {
	if len(query) == 0 || len(query) > maxCachedQueryLen || strings.ContainsRune(query, ';') {
		return false
	}
	word, rest := firstSQLWord(query)
	switch {
	case strings.EqualFold(word, "SELECT"),
		strings.EqualFold(word, "WITH"),
		strings.EqualFold(word, "INSERT"),
		strings.EqualFold(word, "UPDATE"),
		strings.EqualFold(word, "DELETE"),
		strings.EqualFold(word, "REPLACE"),
		strings.EqualFold(word, "SAVEPOINT"),
		strings.EqualFold(word, "RELEASE"):
		return true
	case strings.EqualFold(word, "ROLLBACK"):
		next, _ := firstSQLWord(rest)
		return strings.EqualFold(next, "TO")
	default:
		return false
	}
}

func firstSQLWord(s string) (word, rest string) {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		if strings.HasPrefix(s, "--") {
			if i := strings.IndexByte(s, '\n'); i >= 0 {
				s = s[i+1:]
				continue
			}
			return "", ""
		}
		break
	}
	i := 0
	for i < len(s) && ((s[i] >= 'a' && s[i] <= 'z') || (s[i] >= 'A' && s[i] <= 'Z')) {
		i++
	}
	return s[:i], s[i:]
}

func wrapRows(r driver.Rows, entry *cachedStmt) driver.Rows {
	if cs, ok := r.(driver.RowsColumnScanner); ok {
		return &cachedColumnRows{RowsColumnScanner: cs, entry: entry}
	}
	return &cachedRows{Rows: r, entry: entry}
}

type cachedRows struct {
	driver.Rows
	entry  *cachedStmt
	closed bool
}

func (r *cachedRows) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	err := r.Rows.Close()
	r.entry.inUse = false
	return err
}

// cachedColumnRows preserves Go 1.27's zero-boxing driver.RowsColumnScanner path.
type cachedColumnRows struct {
	driver.RowsColumnScanner
	entry  *cachedStmt
	closed bool
}

func (r *cachedColumnRows) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	err := r.RowsColumnScanner.Close()
	r.entry.inUse = false
	return err
}
