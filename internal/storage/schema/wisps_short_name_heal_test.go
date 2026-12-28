package schema

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-sql-driver/mysql"
)

const wispsColumnCountSQL = "SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'wisps' AND COLUMN_NAME = 'metadata_root_bead_id'"

func count(n int) *sqlmock.Rows { return sqlmock.NewRows([]string{"n"}).AddRow(n) }

// A store without the computed column cannot have the fault, and a table that
// answers the probe is left exactly as it is: no write at all.
func TestHealWispsShortNameWritesNothingWhenTheTableIsRight(t *testing.T) {
	t.Run("no computed column", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectQuery(regexp.QuoteMeta(wispsColumnCountSQL)).WillReturnRows(count(0))
		healed, err := healWispsShortName(t.Context(), db)
		if err != nil || healed {
			t.Fatalf("healed = %v, %v", healed, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("probe answers", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectQuery(regexp.QuoteMeta(wispsColumnCountSQL)).WillReturnRows(count(1))
		mock.ExpectExec(regexp.QuoteMeta(wispsShortNameProbeSQL)).WillReturnResult(sqlmock.NewResult(0, 0))
		healed, err := healWispsShortName(t.Context(), db)
		if err != nil || healed {
			t.Fatalf("healed = %v, %v", healed, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

// Another failure of the probe is not this fault. It must neither rebuild
// anything nor stop the migration.
func TestHealWispsShortNameIgnoresOtherProbeFailures(t *testing.T) {
	for _, probeErr := range []error{
		&mysql.MySQLError{Number: 1054, Message: "Unknown column 'w.is_blocked' in 'field list'"},
		errors.New("driver: bad connection"),
	} {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		mock.ExpectQuery(regexp.QuoteMeta(wispsColumnCountSQL)).WillReturnRows(count(1))
		mock.ExpectExec(regexp.QuoteMeta(wispsShortNameProbeSQL)).WillReturnError(probeErr)
		healed, err := healWispsShortName(t.Context(), db)
		if err != nil || healed {
			t.Fatalf("%v: healed = %v, %v", probeErr, healed, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
}

// Error 1146 on the probe drops the index and the column in one statement,
// runs our own step again and asks again.
func TestHealWispsShortNameMakesTheColumnAnew(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	body, err := RootMetadataMigrationSQL("wisps")
	if err != nil {
		t.Fatal(err)
	}
	fault := &mysql.MySQLError{Number: 1146, Message: "table not found: wisps"}
	mock.ExpectQuery(regexp.QuoteMeta(wispsColumnCountSQL)).WillReturnRows(count(1))
	mock.ExpectExec(regexp.QuoteMeta(wispsShortNameProbeSQL)).WillReturnError(fault)
	mock.ExpectQuery("INFORMATION_SCHEMA.STATISTICS").WillReturnRows(count(1))
	mock.ExpectQuery("INFORMATION_SCHEMA.COLUMNS").WillReturnRows(count(1))
	mock.ExpectExec(regexp.QuoteMeta("ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata, DROP COLUMN metadata_root_bead_id")).
		WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta(strings.TrimSpace(body))).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectQuery("").WillReturnRows(sqlmock.NewRows([]string{"matches"}).AddRow(true))
	mock.ExpectExec(regexp.QuoteMeta("REPLACE INTO local_metadata (`key`, value) VALUES (?, '1')")).
		WithArgs(rootMetadataMigrationKey("wisps")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta(wispsShortNameProbeSQL)).WillReturnResult(sqlmock.NewResult(0, 0))

	healed, err := healWispsShortName(t.Context(), db)
	if err != nil || !healed {
		t.Fatalf("healed = %v, %v", healed, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A run killed after one of the two drops leaves only one of them to drop.
func TestDropRootMetadataColumnDropsOnlyWhatIsLeft(t *testing.T) {
	for _, tc := range []struct {
		name             string
		hasIndex, hasCol int
		want             string
	}{
		{"both", 1, 1, "ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata, DROP COLUMN metadata_root_bead_id"},
		{"index only", 1, 0, "ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata"},
		{"column only", 0, 1, "ALTER TABLE wisps DROP COLUMN metadata_root_bead_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			mock.ExpectQuery("INFORMATION_SCHEMA.STATISTICS").WillReturnRows(count(tc.hasIndex))
			mock.ExpectQuery("INFORMATION_SCHEMA.COLUMNS").WillReturnRows(count(tc.hasCol))
			mock.ExpectExec(regexp.QuoteMeta(tc.want)).WillReturnResult(sqlmock.NewResult(0, 0))
			if err := dropRootMetadataColumn(t.Context(), db, "wisps", "idx_wisps_root_metadata"); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("neither", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectQuery("INFORMATION_SCHEMA.STATISTICS").WillReturnRows(count(0))
		mock.ExpectQuery("INFORMATION_SCHEMA.COLUMNS").WillReturnRows(count(0))
		if err := dropRootMetadataColumn(t.Context(), db, "wisps", "idx_wisps_root_metadata"); err != nil {
			t.Fatal(err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

var (
	issuesUniqueIndexRe = regexp.MustCompile(`create unique index [^';]*? on issues\b`)
	issuesAlterRe       = regexp.MustCompile(`alter table issues\b[^';]*`)
	issuesHarmfulRe     = regexp.MustCompile(`\b(unique|modify|change|set data type)\b|alter column [^,]*\btype\b`)
	sqlCommentRe        = regexp.MustCompile(`(?m)--.*$`)
)

// issuesDamagingStatements returns the statements of a migration body that put
// a UNIQUE index on issues or change the type of one of its columns, the two
// changes that make Dolt before 2.8.6 lose a table that has a computed column
// under a short name. A statement inside a PREPARE string counts: the numbered
// steps write most of their DDL that way.
func issuesDamagingStatements(body string) []string {
	text := strings.ToLower(sqlCommentRe.ReplaceAllString(body, ""))
	text = strings.ReplaceAll(text, "''", "'")
	text = strings.Join(strings.Fields(text), " ")
	var found []string
	found = append(found, issuesUniqueIndexRe.FindAllString(text, -1)...)
	for _, stmt := range issuesAlterRe.FindAllString(text, -1) {
		if issuesHarmfulRe.MatchString(stmt) {
			found = append(found, stmt)
		}
	}
	return found
}

func TestIssuesDamagingStatementsFinder(t *testing.T) {
	for body, want := range map[string]int{
		"ALTER TABLE issues ADD COLUMN x BIGINT":                                          0,
		"ALTER TABLE issues ADD COLUMN arrival_seq BIGINT, ADD INDEX idx_a (arrival_seq)": 0,
		"ALTER TABLE issues ADD UNIQUE INDEX uk_a (a)":                                    1,
		"ALTER TABLE issues ADD UNIQUE KEY uk_a (a)":                                      1,
		"CREATE UNIQUE INDEX uk_a ON issues (a)":                                          1,
		"ALTER TABLE issues MODIFY COLUMN a LONGTEXT":                                     1,
		"ALTER TABLE issues CHANGE COLUMN a b LONGTEXT":                                   1,
		"ALTER TABLE issues ALTER COLUMN a SET DATA TYPE LONGTEXT":                        1,
		"SET @s = 'ALTER TABLE issues MODIFY COLUMN a LONGTEXT'; PREPARE x FROM @s;":      1,
		"SET @s = IF(@n = 0, 'CREATE UNIQUE INDEX uk_a ON issues (a)', 'SELECT 1');":      1,
		"-- ALTER TABLE issues MODIFY COLUMN a LONGTEXT\nSELECT 1;":                       0,
		"ALTER TABLE issue_versions MODIFY COLUMN a DATETIME(6)":                          0,
		"CREATE UNIQUE INDEX uk_w ON wisps (arrival_seq)":                                 0,
		"ALTER TABLE issues ADD COLUMN change_at DATETIME":                                0,
	} {
		if got := issuesDamagingStatements(body); len(got) != want {
			t.Errorf("%q: found %v, want %d", body, got, want)
		}
	}
}

// issues keeps its computed root metadata column through a move, because
// making it anew would be a durable change that travels to other clones. That
// is safe only while no numbered step after main 66 (the last step of the
// release that added the column) puts a UNIQUE index on issues or changes the
// type of one of its columns: Dolt before 2.8.6 then loses issues under a
// short name for any program that carries upstream's beads library, as it
// does wisps (see wisps_short_name_heal.go). When this test fails, the next
// upstream refresh brought such a step: make the column of issues anew after
// it too, in a way that other clones can take, before taking the refresh.
func TestIssuesGetsNoUniqueIndexOrTypeChangeAfterMain66(t *testing.T) {
	const lastStepBeforeTheColumn = 66
	checked := 0
	for _, f := range mainSource.list() {
		if f.version <= lastStepBeforeTheColumn {
			continue
		}
		body, err := MigrationSQL(f.name)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		if stmts := issuesDamagingStatements(body); len(stmts) > 0 {
			t.Errorf("%s changes issues in a way that makes Dolt before 2.8.6 lose it under a short name once issues has a computed column: %q", f.name, stmts)
		}
	}
	if checked == 0 {
		t.Fatal("no numbered step after main 66 was read: the guard checks nothing")
	}
}
