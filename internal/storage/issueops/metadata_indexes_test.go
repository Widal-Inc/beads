package issueops

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/steveyegge/beads/internal/types"
)

func TestMetadataIndexesIndependentCursorsAndScopedFallback(t *testing.T) {
	for _, tc := range []struct {
		name          string
		main, ignored string
		want          MetadataIndexes
	}{
		{"old", "", "", 0}, {"issues only", RootMetadataIssuesMigrationHash, "", IssuesRootMetadataIndex}, {"wisps only", "", RootMetadataWispsMigrationHash, WispsRootMetadataIndex}, {"both", RootMetadataIssuesMigrationHash, RootMetadataWispsMigrationHash, IssuesRootMetadataIndex | WispsRootMetadataIndex}, {"unrelated lineage", "different-main-migration", "different-ignored-migration", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			m.ExpectQuery("SHOW FULL TABLES").WillReturnError(errors.New("unrecognized listing"))
			m.ExpectQuery("SELECT COUNT.* FROM INFORMATION_SCHEMA.COLUMNS").WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(true))
			m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.issues." + RootMetadataIssuesMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(markerValue(tc.main)))
			m.ExpectQuery("SHOW FULL TABLES").WillReturnError(errors.New("unrecognized listing"))
			m.ExpectQuery("SELECT COUNT.* FROM INFORMATION_SCHEMA.COLUMNS").WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(true))
			m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM local_metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.wisps." + RootMetadataWispsMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(markerValue(tc.ignored)))
			caps := LoadMetadataIndexes(t.Context(), db)
			if caps != tc.want {
				t.Fatalf("caps=%v want %v", caps, tc.want)
			}
			f := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root"}}
			expectCanonicalDDL(m, "issues", "metadata")
			m.ExpectQuery("SELECT value FROM metadata").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(markerValue(tc.main)))
			expectCanonicalDDL(m, "wisps", "local_metadata")
			m.ExpectQuery("SELECT value FROM local_metadata").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(markerValue(tc.ignored)))
			clear := ScopeMetadataIndexesTransaction(t.Context(), db)
			for _, tables := range []FilterTables{IssuesFilterTables, WispsFilterTables} {
				clauses, _, err := BuildIssueFilterClausesInTx(db, "", f, tables)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(strings.Join(clauses, " "), "metadata_root_bead_id"); got != caps.Tables(tables).RootMetadataIndex {
					t.Fatalf("wrong tier capability: %v", clauses)
				}
			}
			clear()
			clauses, _, err := BuildIssueFilterClausesInTx(db, "", f, IssuesFilterTables)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(strings.Join(clauses, " "), "metadata_root_bead_id") {
				t.Fatal("capability leaked after cleanup")
			}
			if err := m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMetadataIndexesUnavailableCursorsUseJSON(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m.ExpectQuery("SHOW FULL TABLES").WillReturnError(errors.New("unrecognized listing"))
	m.ExpectQuery("SELECT COUNT.* FROM INFORMATION_SCHEMA.COLUMNS").WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(true))
	m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.issues." + RootMetadataIssuesMigrationHash).WillReturnError(errors.New("old store"))
	m.ExpectQuery("SHOW FULL TABLES").WillReturnError(errors.New("unrecognized listing"))
	m.ExpectQuery("SELECT COUNT.* FROM INFORMATION_SCHEMA.COLUMNS").WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(true))
	m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM local_metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.wisps." + RootMetadataWispsMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(nil))
	if caps := LoadMetadataIndexes(t.Context(), db); caps != 0 {
		t.Fatalf("caps=%v", caps)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func markerValue(hash string) string {
	if hash == RootMetadataIssuesMigrationHash || hash == RootMetadataWispsMigrationHash {
		return "1"
	}
	return hash
}

const rootTestDDL = "CREATE TABLE `issues` (\n" +
	"  `metadata` json DEFAULT (json_object()),\n" +
	"  `metadata_root_bead_id` varchar(255) COLLATE utf8mb4_bin GENERATED ALWAYS AS (LEFT(json_unquote(json_extract(`metadata`, '$.\"gc.root_bead_id\"')), 255)) STORED,\n" +
	"  KEY `idx_issues_root_metadata` (`metadata_root_bead_id`)\n" +
	") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"

const markerTestDDL = "CREATE TABLE `metadata` (\n  `key` varchar(255) NOT NULL,\n  `value` text\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"

func expectRootDDL(m sqlmock.Sqlmock, table, marker, ddl string) {
	m.ExpectQuery("^SHOW FULL TABLES$").WillReturnRows(sqlmock.NewRows([]string{"Table", "Table_type"}).AddRow(table, "BASE TABLE").AddRow(marker, "BASE TABLE"))
	m.ExpectQuery("^SHOW CREATE TABLE " + table + "$").WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(table, strings.ReplaceAll(ddl, "issues", table)))
}

func expectCanonicalDDL(m sqlmock.Sqlmock, table, marker string) {
	expectRootDDL(m, table, marker, rootTestDDL)
	m.ExpectQuery("^SHOW CREATE TABLE " + marker + "$").WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow(marker, strings.ReplaceAll(markerTestDDL, "metadata", marker)))
}

// sqlmock alone won't catch unexpected calls whose errors become JSON fallback.
type countingRootDB struct {
	DBTX
	queries []string
}

func (c *countingRootDB) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	c.queries = append(c.queries, q)
	return c.DBTX.QueryContext(ctx, q, args...)
}

func (c *countingRootDB) QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row {
	c.queries = append(c.queries, q)
	return c.DBTX.QueryRowContext(ctx, q, args...)
}

func TestMetadataIndexesLazyTier(t *testing.T) {
	db, m, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx := &countingRootDB{DBTX: db}
	clear := ScopeMetadataIndexesTransaction(t.Context(), tx)
	defer clear()
	f := types.IssueFilter{MetadataFields: map[string]string{"other": "root"}, HasMetadataKey: "gc.root_bead_id"}
	check := func(tables FilterTables, want bool, calls int) {
		t.Helper()
		clauses, _, err := BuildIssueFilterClausesInTx(tx, "", f, tables)
		if err != nil || strings.Contains(strings.Join(clauses, " "), "metadata_root_bead_id") != want || len(tx.queries) != calls {
			t.Fatalf("want index %t with %d calls, got %v, %v, %v", want, calls, clauses, err, tx.queries)
		}
	}
	check(IssuesFilterTables, false, 0)
	check(WispsFilterTables, false, 0)
	expectCanonicalDDL(m, "issues", "metadata")
	m.ExpectQuery("SELECT value FROM metadata").WithArgs("schema.root_metadata.issues." + RootMetadataIssuesMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("1"))
	f.MetadataFields["gc.root_bead_id"] = "root"
	check(IssuesFilterTables, true, 4)
	check(IssuesFilterTables, true, 4)
	// The local marker survived a dropped table. Don't try a failing SHOW CREATE.
	m.ExpectQuery("SHOW FULL TABLES").WillReturnRows(sqlmock.NewRows([]string{"Table", "Table_type"}).AddRow("local_metadata", "BASE TABLE"))
	check(WispsFilterTables, false, 5)
	check(WispsFilterTables, false, 5)
	InvalidateMetadataIndexesTransaction(tx)
	check(IssuesFilterTables, false, 5)
	clear()
	// The same runner can have a different schema on its next transaction.
	defer ScopeMetadataIndexesTransaction(t.Context(), tx)()
	expectCanonicalDDL(m, "wisps", "local_metadata")
	m.ExpectQuery("SELECT value FROM local_metadata").WithArgs("schema.root_metadata.wisps." + RootMetadataWispsMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("1"))
	check(WispsFilterTables, true, 9)
	expectRootDDL(m, "issues", "metadata", strings.ReplaceAll(rootTestDDL, "gc.root_bead_id", "other"))
	check(IssuesFilterTables, false, 11)
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestMetadataIndexesRejectAmbiguousDDL(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"case", "gc.root_bead_id", "gc.root_bead_Id"},
		{"wrong path", "gc.root_bead_id", "other"},
		{"wrong source", "`metadata` json", "`metadata` text"},
		{"prefix", "255)) STORED", "254)) STORED"},
		{"width", "varchar(255)", "varchar(254)"},
		{"collation", "utf8mb4_bin", "utf8mb4_general_ci"},
		{"virtual", "STORED", "VIRTUAL"},
		{"unique", "  KEY", "  UNIQUE KEY"},
		{"partial", "(`metadata_root_bead_id`)", "(`metadata_root_bead_id`(32))"},
		{"hidden", "(`metadata_root_bead_id`)", "(`metadata_root_bead_id`) INVISIBLE"},
		{"temporary", "CREATE TABLE", "CREATE TEMPORARY TABLE"},
		{"comment", "  `metadata` json", "  `note` text COMMENT 'fake\n  `metadata` json"},
		{"identifier", "  `metadata` json", "  `fake\n  `metadata` json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			tx := &countingRootDB{DBTX: db}
			expectRootDDL(m, "issues", "metadata", strings.ReplaceAll(rootTestDDL, tc.from, tc.to))
			defer ScopeMetadataIndexesTransaction(t.Context(), tx)()
			clauses, _, err := BuildIssueFilterClausesInTx(tx, "", types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root"}}, IssuesFilterTables)
			if err != nil || len(tx.queries) != 2 || len(clauses) != 1 || !strings.Contains(clauses[0], "JSON_EXTRACT") {
				t.Fatalf("got %v, %v, %v", clauses, err, tx.queries)
			}
			if err := m.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
