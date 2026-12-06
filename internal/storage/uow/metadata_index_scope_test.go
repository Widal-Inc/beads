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
	p.metadataIndexes = issueops.IssuesRootMetadataIndex | issueops.WispsRootMetadataIndex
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
	if !indexed() {
		t.Fatal("unit of work did not receive the provider's index capability")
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
