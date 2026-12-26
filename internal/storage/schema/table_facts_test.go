package schema

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// factsQueryPattern matches the one statement LoadTableFacts issues.
var factsQueryPattern = regexp.QuoteMeta("SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME IN (")

// healthyTableFacts is the layout of a current database: every table the
// probes ask about exists, except the interrupted untrack's scratch table,
// which exists only while a repair is half done.
func healthyTableFacts() map[string]bool {
	present := map[string]bool{}
	for _, t := range factTables() {
		present[t] = t != ignoredCursorUntrackTempTable
	}
	return present
}

// expectTableFacts mocks LoadTableFacts on a database with the given tables
// (nil: a healthy one).
func expectTableFacts(mock sqlmock.Sqlmock, present map[string]bool) {
	if present == nil {
		present = healthyTableFacts()
	}
	rows := sqlmock.NewRows([]string{"TABLE_NAME"})
	for _, t := range factTables() {
		if present[t] {
			rows.AddRow(t)
		}
	}
	mock.ExpectQuery(factsQueryPattern).WillReturnRows(rows)
}

func TestFactTablesCoverEveryTableTheOpenProbesAsk(t *testing.T) {
	got := map[string]bool{}
	for _, table := range factTables() {
		got[table] = true
	}
	want := []string{mainSource.cursorTable, ignoredSource.cursorTable, ignoredCursorUntrackTempTable}
	want = append(want, ignoredSource.sentinelTables...)
	for _, st := range ignoredSource.sentinelFlooredTables {
		want = append(want, st.table)
	}
	for _, sc := range ignoredSource.sentinelColumns {
		want = append(want, sc.table)
	}
	for _, table := range want {
		if !got[table] {
			t.Errorf("factTables() is missing %q, which a probe asks about", table)
		}
	}
	if len(got) != len(factTables()) {
		t.Errorf("factTables() lists a table twice: %v", factTables())
	}
}

func TestLoadTableFactsAnswersFromOneQuery(t *testing.T) {
	db, mock := newMockDB(t)
	present := healthyTableFacts()
	present["wisp_dependencies"] = false
	expectTableFacts(mock, present)

	facts, err := LoadTableFacts(context.Background(), db)
	if err != nil {
		t.Fatalf("LoadTableFacts: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet SQL expectations: %v", err)
	}

	for table, want := range map[string]bool{
		"schema_migrations":           true,
		"WISPS":                       true, // names are compared without case, as the probes' collation does
		"wisp_dependencies":           false,
		ignoredCursorUntrackTempTable: false,
	} {
		exists, known := facts.tableKnown(table)
		if !known || exists != want {
			t.Errorf("tableKnown(%q) = (%v, %v), want (%v, true)", table, exists, known, want)
		}
	}
	if _, known := facts.tableKnown("issues"); known {
		t.Errorf("tableKnown(issues) is known, but no probe asks about it: the facts must not answer for it")
	}
}

func TestLoadTableFactsReportsAReadFailure(t *testing.T) {
	db, mock := newMockDB(t)
	mock.ExpectQuery(factsQueryPattern).WillReturnError(errors.New("boom"))
	if _, err := LoadTableFacts(context.Background(), db); err == nil {
		t.Fatal("LoadTableFacts succeeded although the read failed")
	}
}

// expectConvergedProbeWithFacts mocks the converged probe on a current
// database when the layout is already known from table facts: no existence
// question of any kind, just the reads that decide.
func expectConvergedProbeWithFacts(mock sqlmock.Sqlmock, database string) {
	expectCurrentDatabase(mock, database)
	expectConvergedProbeWithFactsUpToTheGate(mock)
	expectMigrationLockProbe(mock, database, 1)
}

// TestConvergedProbeWithTableFactsAsksNoExistenceQuestion is the proof that a
// current database costs one INFORMATION_SCHEMA read, not a dozen. The mock
// holds the facts read and the reads that decide, and nothing else: an
// existence probe the facts should have answered would be an unexpected
// statement and fail the run.
func TestConvergedProbeWithTableFactsAsksNoExistenceQuestion(t *testing.T) {
	conn, mock, cleanup := newMockConn(t)
	defer cleanup()

	expectTableFacts(mock, nil)
	expectConvergedProbeWithFacts(mock, "testdb")

	ctx := context.Background()
	facts, err := LoadTableFacts(ctx, conn)
	if err != nil {
		t.Fatalf("LoadTableFacts: %v", err)
	}
	ctx = WithTableFacts(ctx, facts)

	applied, err := MigrateUpWithLock(ctx, conn, "testdb")
	if err != nil {
		t.Fatalf("MigrateUpWithLock() error = %v, want nil (a converged database must short-circuit before GET_LOCK)", err)
	}
	if applied != 0 {
		t.Fatalf("MigrateUpWithLock() applied = %d, want 0", applied)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet SQL expectations: %v", err)
	}
}

// TestTableFactsDecideLikeTheProbesTheyReplace walks every table the probes ask
// about and breaks it in the facts: a table that must be there is missing, or
// the scratch table of an interrupted repair is there. The verdict must be the
// one the per-table probes give, "not converged", and the call must end in the
// locked path. A facts shortcut that read a missing table as present would
// hand a half-materialized database its fast path.
func TestTableFactsDecideLikeTheProbesTheyReplace(t *testing.T) {
	for _, broken := range factTables() {
		t.Run(broken, func(t *testing.T) {
			conn, mock, cleanup := newMockConn(t)
			defer cleanup()

			present := healthyTableFacts()
			present[broken] = broken == ignoredCursorUntrackTempTable
			expectTableFacts(mock, present)

			// The reads that still happen before the verdict. Each is the
			// scalar read of a cursor, which the facts never replace; what the
			// facts replace is the existence question in front of it.
			expectCurrentDatabase(mock, "testdb")
			switch broken {
			case mainSource.cursorTable:
				// No cursor, so version 0 and work needed, with no read at all.
			case ignoredSource.cursorTable:
				expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations", "version", LatestVersion())
			case ignoredCursorUntrackTempTable:
				expectConvergedProbeWithFactsUpToTheGate(mock)
			default:
				expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations", "version", LatestVersion())
				expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM ignored_schema_migrations", "version", LatestIgnoredVersion())
			}
			// Every verdict short of the converged one ends in the locked
			// path, whose first statement is the lock: make it unavailable so
			// the call ends there and needs no full pass behind it.
			mock.ExpectQuery(regexp.QuoteMeta("SELECT GET_LOCK")).WillReturnError(errors.New("stop"))

			ctx := context.Background()
			facts, err := LoadTableFacts(ctx, conn)
			if err != nil {
				t.Fatalf("LoadTableFacts: %v", err)
			}
			_, err = MigrateUpWithLock(WithTableFacts(ctx, facts), conn, "testdb")
			if err == nil || !strings.Contains(err.Error(), "stop") {
				t.Fatalf("MigrateUpWithLock() error = %v, want the locked path's GET_LOCK failure (%q breaks the layout, so it is not converged)", err, broken)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("unmet SQL expectations: %v", err)
			}
		})
	}
}

// expectConvergedProbeWithFactsUpToTheGate mocks the converged probe from
// after DATABASE() through the untrack gate's HEAD read, where a scratch table
// the facts report turns the verdict.
func expectConvergedProbeWithFactsUpToTheGate(mock sqlmock.Sqlmock) {
	expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations", "version", LatestVersion())
	expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM ignored_schema_migrations", "version", LatestIgnoredVersion())
	for range ignoredSource.sentinelColumns {
		mock.ExpectQuery(regexp.QuoteMeta("SHOW COLUMNS FROM leases LIKE 'granted_node'")).
			WillReturnRows(showColumnsRows("granted_node"))
	}
	expectContentHashColumnExists(mock)
	expectContentHashColumnExists(mock)
	expectScalar(mock, "SELECT COUNT(*) FROM custom_types", "count", 1)
	expectScalar(mock, "SELECT COUNT(*) FROM custom_statuses", "count", 1)
	expectRootMetadataCurrent(mock)
	expectDoltIgnoreRead(mock, unqualifiedDoltIgnore, seededIgnorePatterns(LatestVersion()))
	expectHeadTableProbe(mock, "", ignoredSource.cursorTable, false)
}

func TestMigrateUpWithLockInvalidatesTableFactsBeforeTheLock(t *testing.T) {
	conn, mock, cleanup := newMockConn(t)
	defer cleanup()

	expectTableFacts(mock, nil)
	expectCurrentDatabase(mock, "testdb")
	expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations", "version", LatestVersion()-1)
	mock.ExpectQuery(regexp.QuoteMeta("SELECT GET_LOCK")).WillReturnError(errors.New("stop"))

	ctx := context.Background()
	facts, err := LoadTableFacts(ctx, conn)
	if err != nil {
		t.Fatalf("LoadTableFacts: %v", err)
	}
	ctx = WithTableFacts(ctx, facts)
	if tableFactsFrom(ctx) == nil {
		t.Fatal("facts are not live right after they were loaded")
	}
	if _, err := MigrateUpWithLock(ctx, conn, "testdb"); err == nil {
		t.Fatal("MigrateUpWithLock() succeeded although the lock failed")
	}
	if tableFactsFrom(ctx) != nil {
		t.Fatal("the facts are still live after the open went on to the migration lock: a migration pass would read a stale layout")
	}
}

// TestStaleTableFactsFallBackToTheProbes pins that invalidated facts stop
// answering: the probe asks the database again, as it did before facts existed.
func TestStaleTableFactsFallBackToTheProbes(t *testing.T) {
	db, mock := newMockDB(t)
	present := healthyTableFacts()
	present[mainSource.cursorTable] = false // the facts claim there is no cursor table
	expectTableFacts(mock, present)

	ctx := context.Background()
	facts, err := LoadTableFacts(ctx, db)
	if err != nil {
		t.Fatalf("LoadTableFacts: %v", err)
	}
	ctx = WithTableFacts(ctx, facts)

	if v, err := mainSource.currentVersion(ctx, db); err != nil || v != 0 {
		t.Fatalf("currentVersion with facts = (%d, %v), want (0, nil) from the facts alone", v, err)
	}

	InvalidateTableFacts(ctx)
	expectCursorProbe(mock, "schema_migrations", true)
	expectScalar(mock, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations", "version", 7)
	if v, err := mainSource.currentVersion(ctx, db); err != nil || v != 7 {
		t.Fatalf("currentVersion after invalidation = (%d, %v), want (7, nil) read from the database", v, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("unmet SQL expectations: %v", err)
	}
}

// TestMigrateUpNeverReadsFromTableFacts: a migration pass changes the layout it
// reads, so even facts the caller left live must not answer for it.
func TestMigrateUpNeverReadsFromTableFacts(t *testing.T) {
	db, mock := newMockDB(t)
	expectTableFacts(mock, nil)

	ctx := context.Background()
	facts, err := LoadTableFacts(ctx, db)
	if err != nil {
		t.Fatalf("LoadTableFacts: %v", err)
	}
	ctx = WithTableFacts(ctx, facts)

	// MigrateUp's first read is the seed's cursor probe. With facts in play it
	// would be answered from them and this expectation would go unmet.
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM information_schema\.tables`).
		WithArgs("schema_migrations").
		WillReturnError(errors.New("stop"))

	_, _ = MigrateUp(ctx, db) // fails on the statements after the stop; only the first one matters here
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("MigrateUp answered from table facts instead of asking the database: %v", err)
	}
}
