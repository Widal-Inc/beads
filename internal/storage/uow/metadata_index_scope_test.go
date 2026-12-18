package uow

import (
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/types"
)

func TestMetadataIndexScopeEndsWithUnitOfWork(t *testing.T) {
	p, m := newMockTxProvider(t)
	m.ExpectExec("START TRANSACTION").WillReturnResult(sqlmock.NewResult(0, 0))
	tx, err := p.BeginTx(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	runner := tx.Runner()
	filter := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root"}}
	indexed := func() bool {
		t.Helper()
		clauses, _, err := issueops.BuildIssueFilterClausesInTx(runner, "", filter, issueops.WispsFilterTables)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(strings.Join(clauses, " "), "metadata_root_bead_id")
	}

	const rootTestDDL = "CREATE TABLE `wisps` (\n" +
		"  `metadata` json DEFAULT (json_object()),\n" +
		"  `metadata_root_bead_id` varchar(255) COLLATE utf8mb4_bin GENERATED ALWAYS AS (LEFT(json_unquote(json_extract(`metadata`, '$.\"gc.root_bead_id\"')), 255)) STORED,\n" +
		"  KEY `idx_wisps_root_metadata` (`metadata_root_bead_id`)\n" +
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"

	const markerTestDDL = "CREATE TABLE `local_metadata` (\n  `key` varchar(255) NOT NULL,\n  `value` text\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin"

	m.ExpectQuery("SHOW FULL TABLES").WillReturnRows(sqlmock.NewRows([]string{"Table", "Table_type"}).AddRow("wisps", "BASE TABLE").AddRow("local_metadata", "BASE TABLE"))
	m.ExpectQuery("SHOW CREATE TABLE wisps").WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow("wisps", rootTestDDL))
	m.ExpectQuery("SHOW CREATE TABLE local_metadata").WillReturnRows(sqlmock.NewRows([]string{"Table", "Create Table"}).AddRow("local_metadata", markerTestDDL))
	m.ExpectQuery("SELECT value FROM local_metadata").WithArgs("schema.root_metadata.wisps." + issueops.RootMetadataWispsMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("1"))
	if !indexed() || !indexed() {
		t.Fatal("unit of work did not verify and reuse its index")
	}
	m.ExpectExec("ROLLBACK").WillReturnResult(sqlmock.NewResult(0, 0))
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if indexed() {
		t.Fatal("index capability outlived the pinned transaction")
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
