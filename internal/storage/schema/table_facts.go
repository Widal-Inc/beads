package schema

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
)

// TableFacts is one read of which of the tables the open-time probes care
// about exist in the current database.
//
// Why it exists: a writable open asks "does this table exist?" about the two
// cursor tables, the five ignored-series sentinel tables and the interrupted
// untrack's scratch table, and each question was its own INFORMATION_SCHEMA
// query. Some were asked more than once (the version gate, the forward-drift
// guard and the converged probe each read the main cursor), so opening a
// database whose schema was already current still cost about a dozen of them.
// A program that opens the database again and again, to see whether anything
// changed, paid that on every look. One query over the same tables answers all
// of them.
//
// Facts only ever stand in for a question about table presence. They never
// decide a version, a column, or whether a repair is owed: those are still read
// from the database, by the same code as before. A table the facts do not name
// is not answered from them at all.
//
// They are a snapshot, so they are only good for the read-only part of an
// open: the forward-drift guard, the migration gate and the lock-free
// converged probe. The first statement that can change the layout (taking the
// migration lock) invalidates them, and MigrateUp never consults them. A
// stale "present" cannot send a pass past a repair, because the probes that
// matter answer "converged" only when the table is there and its rows read
// fine, and a stale "absent" only sends the open down the locked path it
// would take anyway.
type TableFacts struct {
	present map[string]bool // lower-cased table name -> exists; holds every probed name
	stale   atomic.Bool
}

type tableFactsKey struct{}

// factTables lists the tables whose presence the open-time probes ask about,
// taken from the same definitions the probes themselves use so the list cannot
// drift from them.
func factTables() []string {
	seen := map[string]struct{}{}
	var tables []string
	add := func(t string) {
		key := strings.ToLower(t)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		tables = append(tables, t)
	}
	for _, src := range []migrationSource{mainSource, ignoredSource} {
		add(src.cursorTable)
		for _, t := range src.sentinelTables {
			add(t)
		}
		for _, st := range src.sentinelFlooredTables {
			add(st.table)
		}
		for _, sc := range src.sentinelColumns {
			add(sc.table)
		}
	}
	add(ignoredCursorUntrackTempTable)
	return tables
}

// LoadTableFacts reads which of the tables the open-time probes care about
// exist, in one INFORMATION_SCHEMA query against the session's current
// database. Like every other probe it always succeeds on a database that
// exists, whatever tables it has.
func LoadTableFacts(ctx context.Context, db DBConn) (*TableFacts, error) {
	tables := factTables()
	placeholders := make([]string, len(tables))
	args := make([]any, len(tables))
	for i, t := range tables {
		placeholders[i] = "?"
		args[i] = t
	}
	//nolint:gosec // G201: the placeholder list is built from the length of a constant table list.
	query := "SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN (" +
		strings.Join(placeholders, ", ") + ")"
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("reading table facts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	facts := &TableFacts{present: make(map[string]bool, len(tables))}
	for _, t := range tables {
		facts.present[strings.ToLower(t)] = false
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("reading table facts: %w", err)
		}
		// The probes compare names under the column's own collation (a plain
		// TABLE_NAME = ?), so a name comes back as stored; fold both sides.
		key := strings.ToLower(name)
		if _, probed := facts.present[key]; probed {
			facts.present[key] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading table facts: %w", err)
	}
	return facts, nil
}

// WithTableFacts returns a context that carries facts for the read-only probes
// of an open. A nil facts value returns ctx unchanged.
func WithTableFacts(ctx context.Context, facts *TableFacts) context.Context {
	if facts == nil {
		return ctx
	}
	return context.WithValue(ctx, tableFactsKey{}, facts)
}

// InvalidateTableFacts stops every probe that shares ctx's facts from using
// them. Call it before anything that can change the layout.
func InvalidateTableFacts(ctx context.Context) {
	if f, ok := ctx.Value(tableFactsKey{}).(*TableFacts); ok && f != nil {
		f.stale.Store(true)
	}
}

// withoutTableFacts hides any facts from the probes below ctx. MigrateUp uses
// it so a migration pass always reads the live layout.
func withoutTableFacts(ctx context.Context) context.Context {
	if _, ok := ctx.Value(tableFactsKey{}).(*TableFacts); !ok {
		return ctx
	}
	return context.WithValue(ctx, tableFactsKey{}, (*TableFacts)(nil))
}

// tableFactsFrom returns the live facts carried by ctx, or nil.
func tableFactsFrom(ctx context.Context) *TableFacts {
	f, ok := ctx.Value(tableFactsKey{}).(*TableFacts)
	if !ok || f == nil || f.stale.Load() {
		return nil
	}
	return f
}

// tableKnown reports whether the facts name table and, if so, whether it
// exists. known is false for a table the facts never asked about.
func (f *TableFacts) tableKnown(table string) (exists, known bool) {
	exists, known = f.present[strings.ToLower(table)]
	return exists, known
}

// factsTableExists answers a table-presence question from the facts in ctx,
// when there are live ones that cover the table.
func factsTableExists(ctx context.Context, table string) (exists, known bool) {
	f := tableFactsFrom(ctx)
	if f == nil {
		return false, false
	}
	return f.tableKnown(table)
}
