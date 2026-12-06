//go:build cgo

package embeddeddolt_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/storage/schema"
	"github.com/steveyegge/beads/internal/storage/sqlbuild"
	"github.com/steveyegge/beads/internal/types"
)

// Generated columns must be tested on the real persistence boundary: SQL mocks
// cannot prove backfill, prefix safety, collation, or automatic index updates.
func TestEmbeddedRootMetadataIndexUpgradeAndUpdates(t *testing.T) {
	requireEmbedded(t)
	ctx := t.Context()
	dir := seedMainSchemaAt(t, ctx, 66)
	db, cleanup := openPinnedConn(t, ctx, dir)
	defer cleanup()
	long := strings.Repeat("界", 300)
	values := []any{nil, "null", "Root", "root", "root ", "", 42, true, []string{"a", "b"}, map[string]string{"a": "b"}, long + "a", long + "b"}
	for _, table := range []string{"issues", "wisps"} {
		for i, value := range values {
			b, err := json.Marshal(map[string]any{"gc.root_bead_id": value})
			if err != nil {
				t.Fatal(err)
			}
			execFrozenGuard(t, ctx, db, fmt.Sprintf("INSERT INTO %s (id,title,description,design,acceptance_criteria,notes,metadata) VALUES ('sem-%02d','Example','','','','','%s')", table, i, strings.ReplaceAll(string(b), "'", "''")))
		}
		execFrozenGuard(t, ctx, db, "INSERT INTO "+table+" (id,title,description,design,acceptance_criteria,notes,metadata) VALUES ('absent','Example','','','','','{}')")
	}
	// Commit the populated old schema before the upgrade's dirty-table guard.
	mustDrain(t, ctx, db, "CALL DOLT_ADD('-A')")
	mustDrain(t, ctx, db, "CALL DOLT_COMMIT('-m','old schema metadata fixture')")
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
	}
	caps := issueops.LoadMetadataIndexes(ctx, db)
	if caps != issueops.IssuesRootMetadataIndex|issueops.WispsRootMetadataIndex {
		t.Fatalf("missing independent capabilities: %v", caps)
	}
	for _, tables := range []sqlbuild.FilterTables{sqlbuild.IssuesFilterTables, sqlbuild.WispsFilterTables} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM INFORMATION_SCHEMA.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND INDEX_NAME=?", tables.Main, "idx_"+tables.Main+"_root_metadata").Scan(&count); err != nil || count != 1 {
			t.Fatalf("index shape: %d, %v", count, err)
		}
		for _, value := range []string{"null", "Root", "root", "root ", "", "42", "true", long + "a", long + "b"} {
			f := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": value}}
			read := func(index bool) []string {
				t.Helper()
				tables.RootMetadataIndex = index
				c, a, err := sqlbuild.BuildIssueFilterClauses("", f, tables)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := db.QueryContext(ctx, "SELECT id FROM "+tables.Main+" WHERE "+strings.Join(c, " AND ")+" ORDER BY id", a...)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var out []string
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						t.Fatal(err)
					}
					out = append(out, id)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return out
			}
			if want, got := read(false), read(true); !reflect.DeepEqual(want, got) {
				t.Fatalf("%s value %q: %v != %v", tables.Main, value, want, got)
			}
		}
		execFrozenGuard(t, ctx, db, "UPDATE "+tables.Main+" SET metadata=JSON_SET(metadata, '$.\"gc.root_bead_id\"', 'changed') WHERE id='sem-02'")
		var id string
		if err := db.QueryRowContext(ctx, "SELECT id FROM "+tables.Main+" WHERE metadata_root_bead_id='changed'").Scan(&id); err != nil || id != "sem-02" {
			t.Fatalf("updated index: %q %v", id, err)
		}
		execFrozenGuard(t, ctx, db, "UPDATE "+tables.Main+" SET metadata=JSON_REMOVE(metadata, '$.\"gc.root_bead_id\"') WHERE id='sem-02'")
		if err := db.QueryRowContext(ctx, "SELECT id FROM "+tables.Main+" WHERE metadata_root_bead_id='changed'").Scan(&id); err != sql.ErrNoRows {
			t.Fatalf("removed key still indexed: %v", err)
		}
	}
}
