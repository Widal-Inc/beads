package issueops

import (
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
			m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.issues." + RootMetadataIssuesMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(markerValue(tc.main)))
			m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM local_metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.wisps." + RootMetadataWispsMigrationHash).WillReturnRows(sqlmock.NewRows([]string{"v"}).AddRow(markerValue(tc.ignored)))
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
	m.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).WithArgs("schema.root_metadata.issues." + RootMetadataIssuesMigrationHash).WillReturnError(errors.New("old store"))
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
