package schema

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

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

func expectRootMarker(mock sqlmock.Sqlmock, table string) {
	expectCanonicalDDL(mock, table, rootMetadataMarkerTable(table))
	mock.ExpectQuery(regexp.QuoteMeta("SELECT value FROM " + rootMetadataMarkerTable(table) + " WHERE `key` = ?")).
		WithArgs(rootMetadataMigrationKey(table)).WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow("1"))
}

func expectRootMetadataCurrent(mock sqlmock.Sqlmock) {
	expectRootMarker(mock, "issues")
	expectRootMarker(mock, "wisps")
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
				expectCanonicalDDL(mock, table, rootMetadataMarkerTable(table))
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
	expectCanonicalDDL(mock, "issues", "metadata")
	mock.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).
		WithArgs(rootMetadataMigrationKey("issues")).WillReturnError(errors.New("connection lost"))
	if _, err := pendingRootMetadataMigrations(t.Context(), db); err == nil {
		t.Fatal("unreadable completion marker admitted a migration")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A marker-only repair still writes the durable metadata table. All three
// gates must refuse even if the generated column already exists.
func TestRootMetadataMissingMarkerNeedsConsent(t *testing.T) {
	resetConsentState(t)
	SetSharedMigrateConsent(false)
	for _, mode := range []string{"local", "shared", "remote"} {
		t.Run(mode, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			expectGateCurrentVersion(mock, LatestVersion())
			expectGateCurrentVersion(mock, LatestVersion())
			expectCanonicalDDL(mock, "issues", "metadata")
			mock.ExpectQuery(regexp.QuoteMeta("SELECT value FROM metadata WHERE `key` = ?")).WithArgs(rootMetadataMigrationKey("issues")).WillReturnRows(sqlmock.NewRows([]string{"value"}))
			if mode == "local" {
				if err := checkMigrateConsent(t.Context(), db); !IsMigrateConsentError(err) {
					t.Fatalf("local admission = %v", err)
				}
			} else {
				remotes := 0
				if mode == "remote" {
					remotes = 1
				}
				mock.ExpectQuery("SELECT COUNT.* FROM dolt_remotes").WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(remotes))
				if err := checkRemoteMigrateGate(t.Context(), db, "", nil, nil, mode == "shared"); !IsRemoteMigrateGateError(err) {
					t.Fatalf("%s admission = %v", mode, err)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRootMetadataRefusesIncompatibleShapeBeforeMarker(t *testing.T) {
	for _, table := range []string{"issues", "wisps"} {
		t.Run(table, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			body, err := RootMetadataMigrationSQL(table)
			if err != nil {
				t.Fatal(err)
			}
			mock.ExpectExec(regexp.QuoteMeta(body)).WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery("SELECT COUNT.* FROM INFORMATION_SCHEMA.COLUMNS").
				WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(false))
			n, err := migrateRootMetadataIndexes(t.Context(), db, []string{table})
			if n != 0 || err == nil || !strings.Contains(err.Error(), "incompatible shape") {
				t.Fatalf("migration = %d, %v, want refusal before recording marker", n, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A database ahead of this binary is refused by the forward-drift check that
// follows the gate; the gate must not read the root metadata index first.
func TestRootMetadataGateDoesNotProbeAnAheadDatabase(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	needed, err := durableRootMetadataPending(t.Context(), db, LatestVersion()+1)
	if err != nil || needed {
		t.Fatalf("ahead database: needed = %v, err = %v; want false, nil", needed, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
