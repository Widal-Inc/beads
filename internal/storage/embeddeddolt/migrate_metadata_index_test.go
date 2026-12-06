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
	"github.com/steveyegge/beads/internal/storage/versioncontrolops"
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
	mustDrain(t, ctx, db, "CALL DOLT_BRANCH('before_root_index')")
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
	}
	caps := issueops.LoadMetadataIndexes(ctx, db)
	if caps != issueops.IssuesRootMetadataIndex|issueops.WispsRootMetadataIndex {
		t.Fatalf("missing independent capabilities: %v", caps)
	}
	for cursor, want := range map[string]int{"schema_migrations": 66, "ignored_schema_migrations": 26} {
		var got int
		if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM "+cursor).Scan(&got); err != nil || got != want {
			t.Fatalf("backport consumed upstream ordinals: %s=%d, want %d: %v", cursor, got, want, err)
		}
	}
	// The durable marker follows its schema across a branch switch; an old
	// durable branch must use JSON fallback. Local state can require replay.
	mustDrain(t, ctx, db, "CALL DOLT_CHECKOUT('before_root_index')")
	if got := issueops.LoadMetadataIndexes(ctx, db); got&issueops.IssuesRootMetadataIndex != 0 {
		t.Fatalf("old durable branch enabled nonexistent index: %v", got)
	}
	mustDrain(t, ctx, db, "CALL DOLT_CHECKOUT('main')")
	if got := issueops.LoadMetadataIndexes(ctx, db); got&issueops.IssuesRootMetadataIndex == 0 {
		t.Fatalf("indexed branch lost its durable capability: %v", got)
	}
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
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

// Conflict tables expose generated columns as if they were ordinary cells.
// Exercise real write-back and secondary-index maintenance: a SQL mock cannot
// catch Dolt rejecting an explicit assignment to a generated column.
func TestEmbeddedRootMetadataIndexConflictResolution(t *testing.T) {
	requireEmbedded(t)
	for _, mode := range []string{"auto", "theirs", "theirs_unchanged_root", "ours"} {
		t.Run(mode, func(t *testing.T) {
			te := newTestEnv(t, "rootmerge")
			ctx := t.Context()
			conn := openSettleConn(t, ctx, te)
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := conn.ExecContext(ctx, q, args...); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			for _, table := range []string{"issues", "wisps"} {
				exec("INSERT INTO "+table+" (id,title,description,design,acceptance_criteria,notes,metadata,updated_at) VALUES ('rm-1','base','','','','',?, '2024-01-01 00:00:00')", `{"gc.root_bead_id":"base"}`)
			}
			mustDrain(t, ctx, conn, "CALL DOLT_ADD('-A')")
			mustDrain(t, ctx, conn, "CALL DOLT_COMMIT('-m','base')")
			mustDrain(t, ctx, conn, "CALL DOLT_BRANCH('peer')")
			exec("UPDATE issues SET title='ours', updated_at='2024-01-02 00:00:00' WHERE id='rm-1'")
			exec("UPDATE wisps SET metadata=? WHERE id='rm-1'", `{"gc.root_bead_id":"local"}`)
			mustDrain(t, ctx, conn, "CALL DOLT_COMMIT('-Am','ours')")
			mustDrain(t, ctx, conn, "CALL DOLT_CHECKOUT('peer')")
			peerRoot := "peer"
			if mode == "theirs_unchanged_root" {
				peerRoot = "base"
			}
			title := "base"
			if mode != "auto" {
				title = "theirs"
			}
			exec("UPDATE issues SET title=?, metadata=?, updated_at='2024-01-03 00:00:00' WHERE id='rm-1'", title, `{"gc.root_bead_id":"`+peerRoot+`"}`)
			mustDrain(t, ctx, conn, "CALL DOLT_COMMIT('-Am','peer')")
			mustDrain(t, ctx, conn, "CALL DOLT_CHECKOUT('main')")
			exec("SET @@dolt_allow_commit_conflicts=1")
			exec("SET @@dolt_force_transaction_commit=1")
			mustDrain(t, ctx, conn, "CALL DOLT_MERGE('peer')")
			var conflicts int
			if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM dolt_conflicts_issues").Scan(&conflicts); err != nil || conflicts != 1 {
				t.Fatalf("expected a real issue conflict, count=%d err=%v", conflicts, err)
			}
			rows, err := versioncontrolops.GetConflictRows(ctx, conn, "issues")
			if err != nil || len(rows) != 1 {
				t.Fatalf("inspect real conflict: rows=%v err=%v", rows, err)
			}
			metadataVisible := false
			for _, field := range rows[0].Fields {
				if field.Name == "metadata_root_bead_id" {
					t.Fatal("generated storage column leaked into conflict API")
				}
				if field.Name == "metadata" {
					metadataVisible = true
				}
			}
			if !metadataVisible || rows[0].Key != "rm-1" || !rows[0].BaseExists || !rows[0].OurExists || !rows[0].TheirExists {
				t.Fatalf("inspection lost metadata/key/existence: %+v", rows[0])
			}
			wantRoot, wantTitle := peerRoot, title
			if mode == "auto" {
				resolved, err := versioncontrolops.TryAutoResolveMergeConflicts(ctx, conn)
				if err != nil || !resolved {
					t.Fatalf("auto resolution: resolved=%v err=%v", resolved, err)
				}
				wantTitle = "ours"
			} else {
				strategy := "theirs"
				if mode == "ours" {
					strategy, wantRoot, wantTitle = "ours", "base", "ours"
				}
				resolved, err := versioncontrolops.ResolveConflictRows(ctx, conn, "issues", []string{"rm-1"}, strategy)
				if err != nil || resolved != 1 {
					t.Fatalf("row resolution: resolved=%d err=%v", resolved, err)
				}
			}
			if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM dolt_conflicts").Scan(&conflicts); err != nil || conflicts != 0 {
				t.Fatalf("live conflicts after resolution: %d err=%v", conflicts, err)
			}
			var gotTitle, gotRoot, gotGenerated string
			if err := conn.QueryRowContext(ctx, `SELECT title, JSON_UNQUOTE(JSON_EXTRACT(metadata, '$."gc.root_bead_id"')), metadata_root_bead_id FROM issues WHERE id='rm-1'`).Scan(&gotTitle, &gotRoot, &gotGenerated); err != nil {
				t.Fatal(err)
			}
			if gotTitle != wantTitle || gotRoot != wantRoot || gotGenerated != wantRoot {
				t.Fatalf("resolved row = %q/%q/%q, want %q/%q/%q", gotTitle, gotRoot, gotGenerated, wantTitle, wantRoot, wantRoot)
			}
			// Wisps stay local across branch switches and merges, outside the
			// conflict resolver. Check their index as well as the resolved issue's.
			for _, table := range []string{"issues", "wisps"} {
				oldRoot := wantRoot
				if table == "wisps" {
					oldRoot = "local"
				}
				countRoot := func(root string, want int) {
					t.Helper()
					var n int
					q := "SELECT COUNT(*) FROM " + table + " FORCE INDEX (idx_" + table + "_root_metadata) WHERE metadata_root_bead_id=? AND id='rm-1'"
					if err := conn.QueryRowContext(ctx, q, root).Scan(&n); err != nil || n != want {
						t.Fatalf("%s indexed root %q: count=%d want=%d err=%v", table, root, n, want, err)
					}
				}
				countRoot(oldRoot, 1)
				if oldRoot != "base" {
					countRoot("base", 0)
				}
				exec("UPDATE "+table+" SET metadata=? WHERE id='rm-1'", `{"gc.root_bead_id":"after"}`)
				countRoot(oldRoot, 0)
				countRoot("after", 1)
				exec("UPDATE " + table + " SET metadata='{}' WHERE id='rm-1'")
				countRoot("after", 0)
				var generated sql.NullString
				if err := conn.QueryRowContext(ctx, "SELECT metadata_root_bead_id FROM "+table+" WHERE id='rm-1'").Scan(&generated); err != nil || generated.Valid {
					t.Fatalf("%s removed root: %v err=%v", table, generated, err)
				}
			}
		})
	}
}
