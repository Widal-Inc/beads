package issueops

import (
	"errors"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/steveyegge/beads/internal/types"
)

func TestMetadataIndexesIndependentCursorsAndScopedFallback(t *testing.T) {
	for _, tc := range []struct {
		name          string
		main, ignored int
		want          MetadataIndexes
	}{
		{"old", 66, 26, 0}, {"issues only", 67, 26, IssuesRootMetadataIndex}, {"wisps only", 66, 27, WispsRootMetadataIndex}, {"both", 67, 27, IssuesRootMetadataIndex | WispsRootMetadataIndex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, m, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			m.ExpectQuery("SELECT MAX\\(version\\) FROM schema_migrations").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(tc.main))
			m.ExpectQuery("SELECT MAX\\(version\\) FROM ignored_schema_migrations").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(tc.ignored))
			caps := LoadMetadataIndexes(t.Context(), db)
			if caps != tc.want {
				t.Fatalf("caps=%v want %v", caps, tc.want)
			}
			f := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root"}}
			clear := ScopeMetadataIndexesTransaction(db, caps)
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
	m.ExpectQuery("SELECT MAX\\(version\\) FROM schema_migrations").WillReturnError(errors.New("old store"))
	m.ExpectQuery("SELECT MAX\\(version\\) FROM ignored_schema_migrations").WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(nil))
	if caps := LoadMetadataIndexes(t.Context(), db); caps != 0 {
		t.Fatalf("caps=%v", caps)
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
