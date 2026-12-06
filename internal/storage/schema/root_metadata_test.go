package schema

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func expectRootMetadataCurrent(mock sqlmock.Sqlmock) {
	for _, table := range []string{"issues", "wisps"} {
		mock.ExpectQuery(regexp.QuoteMeta("SELECT value FROM " + rootMetadataMarkerTable(table) + " WHERE `key` = ?")).
			WithArgs(rootMetadataMigrationKey(table)).
			WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("1"))
	}
}

func TestRootMetadataBackportDoesNotAllocateOrdinals(t *testing.T) {
	for _, source := range []migrationSource{mainSource, ignoredSource} {
		for _, f := range source.list() {
			if strings.Contains(f.name, "index_root_metadata") {
				t.Fatalf("backport allocated an upstream ordinal: %s", f.name)
			}
		}
	}
}

func TestRootMetadataCompletionIsIndependentAndContentAddressed(t *testing.T) {
	for _, recorded := range []string{"", "issues", "wisps", "both"} {
		t.Run(recorded, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			want := 0
			for _, table := range []string{"issues", "wisps"} {
				rows := sqlmock.NewRows([]string{"value"})
				if recorded == table || recorded == "both" {
					rows.AddRow("1")
				} else {
					want++
				}
				mock.ExpectQuery(regexp.QuoteMeta("SELECT value FROM " + rootMetadataMarkerTable(table) + " WHERE `key` = ?")).
					WithArgs(rootMetadataMigrationKey(table)).WillReturnRows(rows)
			}
			pending, err := pendingRootMetadataMigrations(t.Context(), db)
			if err != nil || len(pending) != want {
				t.Fatalf("pending %v, error %v, want %d tiers", pending, err, want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRootMetadataCursorReadFailureRefusesMigration(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).
		WithArgs(rootMetadataMigrationKey("issues")).WillReturnError(errors.New("connection lost"))
	if _, err := pendingRootMetadataMigrations(t.Context(), db); err == nil {
		t.Fatal("unreadable completion marker admitted a migration")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
