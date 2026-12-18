package issueops

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/steveyegge/beads/internal/types"
)

// MetadataIndexes describes independent durable and clone-local migrations.
type MetadataIndexes uint32

const (
	IssuesRootMetadataIndex MetadataIndexes = 1 << iota
	WispsRootMetadataIndex
)

// The backport records content-addressed completion in existing metadata,
// leaving upstream numbered migration space untouched. Hashes are pinned to the
// embedded extension SQL by the schema compatibility test.
const (
	RootMetadataIssuesMigrationHash = "2a4188063ab2a11e380309f2b79a76388beee068cbe868a02c5191808d05a746"
	RootMetadataWispsMigrationHash  = "968e9c968616591902bc2e8e3459e40ca0e8fad2ba61088c5f33b9a7b781d480"
)

// RootMetadataIndexShapeSQL returns a scalar predicate shared by the CLI
// bootstrap and the migration runner. Probe the marker table here
// too: reading a missing table can pin a pooled session to an old catalog.
//
// Match Dolt's canonical expression byte for byte. A case-insensitive comparison
// or stripping whitespace inside the JSON path could admit a different key.
// Unknown renderings must fall back to portable reads until verified.
func RootMetadataIndexShapeSQL(table string) string {
	var marker string
	switch table {
	case "issues":
		marker = "metadata"
	case "wisps":
		marker = "local_metadata"
	default:
		return "SELECT FALSE"
	}
	return fmt.Sprintf(`SELECT COUNT(*) = 3 FROM INFORMATION_SCHEMA.COLUMNS
 WHERE TABLE_SCHEMA = DATABASE() AND (
   (TABLE_NAME = '%[2]s' AND COLUMN_NAME = 'key')
   OR (TABLE_NAME = '%[1]s' AND COLUMN_NAME = 'metadata' AND DATA_TYPE = 'json'
       AND EXTRA IN ('', 'DEFAULT_GENERATED'))
   OR (TABLE_NAME = '%[1]s' AND COLUMN_NAME = 'metadata_root_bead_id'
       AND DATA_TYPE = 'varchar' AND CHARACTER_MAXIMUM_LENGTH = 255
       AND CHARACTER_SET_NAME = 'utf8mb4' AND COLLATION_NAME = 'utf8mb4_bin'
       AND EXTRA = 'STORED GENERATED'
       AND HEX(GENERATION_EXPRESSION) = HEX('LEFT(json_unquote(json_extract(`+"`metadata`"+`, ''$."gc.root_bead_id"'')), 255)')
       AND (SELECT COUNT(*) = 1 AND SUM(
                SEQ_IN_INDEX = 1 AND COLUMN_NAME = 'metadata_root_bead_id'
                AND NON_UNIQUE = 1 AND SUB_PART IS NULL AND EXPRESSION IS NULL
                AND INDEX_TYPE = 'BTREE' AND COLLATION = 'A' AND IS_VISIBLE = 'YES') = 1
            FROM INFORMATION_SCHEMA.STATISTICS
            WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '%[1]s'
              AND INDEX_NAME = 'idx_%[1]s_root_metadata'))
 )`, table, marker)
}

// Dolt renders one definition per line. Recognize only its plain identifiers,
// simple defaults and keys outside the three exact definitions below. Reject
// comments, escaped or multiline literals and quoted identifier tricks: a line
// inside another definition can't serve as evidence. Unfamiliar DDL costs a
// portable read or, for migration decisions, the authoritative catalog probe.
var plainRootDefinition = regexp.MustCompile("^  (?:`[a-zA-Z0-9_]+`|'[a-zA-Z0-9_]*'|[a-zA-Z0-9_ (),])+$")

func rootTableDDL(ctx context.Context, db DBTX, table string) ([]string, bool) {
	var name, ddl string
	// All names come from the fixed tier switch in rootMetadataIndexPresent.
	if err := db.QueryRowContext(ctx, "SHOW CREATE TABLE "+table).Scan(&name, &ddl); err != nil || name != table {
		return nil, false
	}
	lines := strings.Split(ddl, "\n")
	if len(lines) < 3 || lines[0] != "CREATE TABLE `"+table+"` (" ||
		lines[len(lines)-1] != ") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_bin" {
		return nil, false
	}
	return lines[1 : len(lines)-1], true
}

// A failed statement against a missing table can pin the pooled session to
// an old catalog. Check both names in one database-local listing first.
func rootTablesExist(ctx context.Context, db DBTX, table, marker string) bool {
	rows, err := db.QueryContext(ctx, "SHOW FULL TABLES")
	if err != nil {
		return false
	}
	defer rows.Close()
	var mainFound, markerFound bool
	for rows.Next() {
		var name, kind string
		if err := rows.Scan(&name, &kind); err != nil {
			return false
		}
		if kind == "BASE TABLE" {
			mainFound = mainFound || name == table
			markerFound = markerFound || name == marker
		}
	}
	return rows.Err() == nil && mainFound && markerFound
}

func canonicalRootShape(ctx context.Context, db DBTX, table, marker string) bool {
	if !rootTablesExist(ctx, db, table, marker) {
		return false
	}
	lines, ok := rootTableDDL(ctx, db, table)
	if !ok {
		return false
	}
	var source, generated, index bool
	for _, line := range lines {
		switch strings.TrimSuffix(line, ",") {
		case "  `metadata` json", "  `metadata` json DEFAULT (json_object())":
			source = true
		case "  `metadata_root_bead_id` varchar(255) COLLATE utf8mb4_bin GENERATED ALWAYS AS (LEFT(json_unquote(json_extract(`metadata`, '$.\"gc.root_bead_id\"')), 255)) STORED":
			generated = true
		case "  KEY `idx_" + table + "_root_metadata` (`metadata_root_bead_id`)":
			index = true
		default:
			if !plainRootDefinition.MatchString(line) {
				return false
			}
		}
	}
	if !source || !generated || !index {
		return false
	}
	// Do not SELECT from a missing marker table on a pooled session.
	lines, ok = rootTableDDL(ctx, db, marker)
	if !ok {
		return false
	}
	key := false
	for _, line := range lines {
		if !plainRootDefinition.MatchString(line) {
			return false
		}
		if line == "  `key` varchar(255) NOT NULL," {
			key = true
		}
	}
	return key
}

// RootMetadataIndexPresent checks completion for migration and repair. Even
// on noncanonical schemas a valid installation must not prompt for consent
// or be replayed. The post-DDL certification always uses the strict probe.
func RootMetadataIndexPresent(ctx context.Context, db DBTX, table string) (bool, error) {
	return rootMetadataIndexPresent(ctx, db, table, true)
}

func rootMetadataIndexPresent(ctx context.Context, db DBTX, table string, migration bool) (bool, error) {
	var marker, key string
	switch table {
	case "issues":
		marker = "metadata"
		key = "schema.root_metadata.issues." + RootMetadataIssuesMigrationHash
	case "wisps":
		marker = "local_metadata"
		key = "schema.root_metadata.wisps." + RootMetadataWispsMigrationHash
	default:
		return false, errors.New("unknown root metadata tier")
	}
	if !canonicalRootShape(ctx, db, table, marker) {
		if !migration {
			return false, nil
		}
		var matches bool
		if err := db.QueryRowContext(ctx, RootMetadataIndexShapeSQL(table)).Scan(&matches); err != nil || !matches {
			return false, err
		}
	}
	var value string
	err := db.QueryRowContext(ctx, "SELECT value FROM "+marker+" WHERE `key` = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return value == "1" && err == nil, err
}

// LoadMetadataIndexes reports both tiers for explicit schema diagnostics.
func LoadMetadataIndexes(ctx context.Context, db DBTX) MetadataIndexes {
	var c MetadataIndexes
	if ok, _ := RootMetadataIndexPresent(ctx, db, "issues"); ok {
		c |= IssuesRootMetadataIndex
	}
	if ok, _ := RootMetadataIndexPresent(ctx, db, "wisps"); ok {
		c |= WispsRootMetadataIndex
	}
	return c
}

// Tables enables only the index belonging to the queried tier.
func (c MetadataIndexes) Tables(t FilterTables) FilterTables {
	t.RootMetadataIndex = (t.Main == "issues" && c&IssuesRootMetadataIndex != 0) || (t.Main == "wisps" && c&WispsRootMetadataIndex != 0)
	return t
}

// The pinned transaction is the scope of the schema proof. Never carry a
// result across pool borrows, checkouts, or local table recreation.
type metadataIndexScope struct {
	issues, wisps func() bool
}

var metadataIndexTransactions sync.Map // map[DBTX]*metadataIndexScope

// ScopeMetadataIndexesTransaction installs lazy checks without executing SQL.
// The caller releases the scope when the transaction ends.
func ScopeMetadataIndexesTransaction(ctx context.Context, tx DBTX) func() {
	probe := func(table string) func() bool {
		return sync.OnceValue(func() bool {
			ok, err := rootMetadataIndexPresent(ctx, tx, table, false)
			return err == nil && ok
		})
	}
	scope := &metadataIndexScope{issues: probe("issues"), wisps: probe("wisps")}
	metadataIndexTransactions.Store(tx, scope)
	return func() { metadataIndexTransactions.CompareAndDelete(tx, scope) }
}

// BuildIssueFilterClausesInTx verifies only the tier whose equality predicate
// could use the index. Bare runners and invalidated scopes use JSON alone.
func BuildIssueFilterClausesInTx(tx DBTX, query string, filter types.IssueFilter, tables FilterTables) ([]string, []any, error) {
	tables.RootMetadataIndex = false
	if _, root := filter.MetadataFields["gc.root_bead_id"]; root {
		if c, ok := metadataIndexTransactions.Load(tx); ok {
			scope := c.(*metadataIndexScope)
			switch tables.Main {
			case "issues":
				tables.RootMetadataIndex = scope.issues()
			case "wisps":
				tables.RootMetadataIndex = scope.wisps()
			}
		}
	}
	return BuildIssueFilterClauses(query, filter, tables)
}

// InvalidateMetadataIndexesTransaction discards a capability before changing
// the active database or branch.
func InvalidateMetadataIndexesTransaction(tx DBTX) { metadataIndexTransactions.Delete(tx) }
