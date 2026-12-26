package dolt

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// statementRecorder keeps the text of every statement that goes to the server
// through the pools it wraps.
type statementRecorder struct {
	mu         sync.Mutex
	statements []string
}

func (r *statementRecorder) record(query string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, query)
}

func (r *statementRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.statements...)
}

// schemaQuestions counts the statements that ask the server about the layout
// of the database: those that read INFORMATION_SCHEMA (which Dolt scans whole
// for each one) and the SHOW forms.
func schemaQuestions(statements []string) (informationSchema, show int) {
	for _, q := range statements {
		lower := strings.ToLower(strings.TrimSpace(q))
		switch {
		case strings.Contains(lower, "information_schema"):
			informationSchema++
		case strings.HasPrefix(lower, "show tables"),
			strings.HasPrefix(lower, "show columns"),
			strings.HasPrefix(lower, "show create"),
			strings.HasPrefix(lower, "show full columns"):
			show++
		}
	}
	return informationSchema, show
}

type recordingConnector struct {
	inner driver.Connector
	rec   *statementRecorder
}

func (c recordingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &recordingConn{Conn: conn, rec: c.rec}, nil
}

func (c recordingConnector) Driver() driver.Driver { return c.inner.Driver() }

// recordingConn forwards everything the MySQL driver's connection supports and
// records each statement once, whichever way database/sql reaches it.
type recordingConn struct {
	driver.Conn
	rec *statementRecorder
}

func (c *recordingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.rec.record(query)
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		return p.PrepareContext(ctx, query)
	}
	return c.Conn.Prepare(query)
}

func (c *recordingConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if b, ok := c.Conn.(driver.ConnBeginTx); ok {
		return b.BeginTx(ctx, opts)
	}
	return c.Conn.Begin() //nolint:staticcheck // the inner driver may only offer the old form
}

func (c *recordingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	q, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	rows, err := q.QueryContext(ctx, query, args)
	if err != driver.ErrSkip { // ErrSkip means database/sql prepares it next, which records it
		c.rec.record(query)
	}
	return rows, err
}

func (c *recordingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	e, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	res, err := e.ExecContext(ctx, query, args)
	if err != driver.ErrSkip {
		c.rec.record(query)
	}
	return res, err
}

func (c *recordingConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *recordingConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *recordingConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

func (c *recordingConn) CheckNamedValue(nv *driver.NamedValue) error {
	if n, ok := c.Conn.(driver.NamedValueChecker); ok {
		return n.CheckNamedValue(nv)
	}
	return driver.ErrSkip
}

// recordStatements makes every pool the store opens count its statements until
// the test ends.
func recordStatements(t *testing.T) *statementRecorder {
	t.Helper()
	rec := &statementRecorder{}
	saved := openSQLDB
	openSQLDB = func(dsn string) (*sql.DB, error) {
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil {
			return nil, err
		}
		inner, err := mysql.NewConnector(cfg)
		if err != nil {
			return nil, err
		}
		return sql.OpenDB(recordingConnector{inner: inner, rec: rec}), nil
	}
	t.Cleanup(func() { openSQLDB = saved })
	return rec
}

// TestSecondOpenOfACurrentDatabaseAsksFewSchemaQuestions: opening a database
// whose schema is already current used to ask INFORMATION_SCHEMA about a dozen
// times whether tables and columns exist, each a scan of the whole catalog on
// Dolt, so a program that opens the database again and again to see whether
// anything changed paid for them on every look. This line's probes ask SHOW
// TABLES and SHOW COLUMNS instead; the test keeps it that way.
//
// It counts what a real second open sends to a real server. The first open
// creates and migrates the database, the second finds nothing to do.
func TestSecondOpenOfACurrentDatabaseAsksFewSchemaQuestions(t *testing.T) {
	skipIfNoDolt(t)
	ctx := context.Background()

	tmpDir, err := os.MkdirTemp("", "dolt-schema-questions-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	dbName := uniqueTestDBName(t)
	newConfig := func(create bool) *Config {
		return &Config{
			Path:            tmpDir,
			CommitterName:   "test",
			CommitterEmail:  "test@example.com",
			Database:        dbName,
			CreateIfMissing: create,
		}
	}

	first, err := New(ctx, newConfig(true))
	if err != nil {
		t.Fatalf("first open: %v", err)
	}
	if err := first.SetConfig(ctx, "issue_prefix", "test"); err != nil {
		first.Close()
		t.Fatalf("SetConfig: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("closing the first store: %v", err)
	}
	defer func() {
		if cleanup, cerr := New(ctx, newConfig(false)); cerr == nil {
			_, _ = cleanup.db.ExecContext(ctx, "DROP DATABASE IF EXISTS `"+dbName+"`")
			cleanup.Close()
		}
	}()

	rec := recordStatements(t)
	second, err := New(ctx, newConfig(false))
	if err != nil {
		t.Fatalf("second open: %v", err)
	}
	defer second.Close()

	statements := rec.snapshot()
	informationSchema, show := schemaQuestions(statements)
	t.Logf("second open sent %d statements: %d read INFORMATION_SCHEMA, %d are SHOW TABLES/COLUMNS", len(statements), informationSchema, show)
	for _, q := range statements {
		t.Logf("  %s", strings.Join(strings.Fields(q), " "))
	}

	// The questions that cost: Dolt scans its whole catalog to answer them.
	for _, q := range statements {
		lower := strings.ToLower(q)
		if strings.Contains(lower, "information_schema.tables") || strings.Contains(lower, "information_schema.columns") {
			t.Errorf("a second open of a current database read the catalog: %s", strings.Join(strings.Fields(q), " "))
		}
	}
	// The schemata read lists databases, not tables, and is cheap. This line
	// sends four of them (measured 2026-12-26); the bound keeps a future probe
	// from quietly adding more.
	if informationSchema > 4 {
		t.Errorf("a second open of a current database read INFORMATION_SCHEMA %d times, want at most 4", informationSchema)
	}
	// The SHOW forms are answered from one table each and are cheap. This line
	// sends 18 (measured 2026-12-26); same reason for the bound.
	if show > 20 {
		t.Errorf("a second open of a current database sent %d SHOW TABLES/COLUMNS statements, want at most 20", show)
	}

	// The database must still work through the second store.
	if got, err := second.GetConfig(ctx, "issue_prefix"); err != nil || got != "test" {
		t.Errorf("GetConfig(issue_prefix) = (%q, %v), want (\"test\", nil)", got, err)
	}
}
