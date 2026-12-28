//go:build cgo

package embeddeddolt_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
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

// Probe on a fresh transaction of the same pinned connection after a schema
// change. A strict migration check alone cannot establish what a read uses.
func requireRootReadPath(t *testing.T, db *sql.Conn, tables sqlbuild.FilterTables, indexed bool) {
	t.Helper()
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	defer issueops.ScopeMetadataIndexesTransaction(ctx, tx)()
	f := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root"}}
	where, _, err := issueops.BuildIssueFilterClausesInTx(tx, "", f, tables)
	if err != nil || strings.Contains(strings.Join(where, " "), "metadata_root_bead_id") != indexed {
		t.Fatalf("%s: want indexed=%t, got %v, %v", tables.Main, indexed, where, err)
	}
}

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
	for cursor, want := range map[string]int{"schema_migrations": schema.LatestVersion(), "ignored_schema_migrations": schema.LatestIgnoredVersion()} {
		var got int
		if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM "+cursor).Scan(&got); err != nil || got != want {
			t.Fatalf("backport consumed upstream ordinals: %s=%d, want %d: %v", cursor, got, want, err)
		}
	}
	// The durable marker follows its schema across a branch switch; an old
	// durable branch must use JSON fallback. Local state can require replay.
	mustDrain(t, ctx, db, "CALL DOLT_CHECKOUT('before_root_index')")
	requireRootReadPath(t, db, sqlbuild.IssuesFilterTables, false)
	if got := issueops.LoadMetadataIndexes(ctx, db); got&issueops.IssuesRootMetadataIndex != 0 {
		t.Fatalf("old durable branch enabled nonexistent index: %v", got)
	}
	mustDrain(t, ctx, db, "CALL DOLT_CHECKOUT('main')")
	requireRootReadPath(t, db, sqlbuild.IssuesFilterTables, true)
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

// A current numbered schema can still predate the extension. None of the
// three admission checks may turn that into an implicit durable ALTER.
func TestEmbeddedRootMetadataConsentAtCurrentCursors(t *testing.T) {
	requireEmbedded(t)
	ctx := t.Context()
	dir := seedMainSchemaAt(t, ctx, 66)
	db, cleanup := openPinnedConn(t, ctx, dir)
	defer cleanup()
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
	}
	cursors := snapshotCursorRows(t, ctx, db)
	mustExecOn(t, ctx, db, "DELETE FROM metadata WHERE `key` = ?", "schema.root_metadata.issues."+issueops.RootMetadataIssuesMigrationHash)
	mustExecOn(t, ctx, db, "ALTER TABLE issues DROP INDEX idx_issues_root_metadata, DROP COLUMN metadata_root_bead_id")
	insertStampedIssues(t, ctx, db, "issues", []stampedIssue{{id: "test-1", status: "open", stamp: historicalStamp(1)}}, true)
	mustExecOn(t, ctx, db, "REPLACE INTO metadata (`key`,value) VALUES (?, 'full')", isBlockedRepairOwedKey)
	commitFixture(t, ctx, db, "current numbered schema with repair owed")
	withoutMigrateConsent(t)
	head := func() string { return scalarString(t, ctx, db, "SELECT HASHOF('HEAD')") }
	before := head()
	if _, err := schema.MigrateUp(ctx, db); !schema.IsMigrateConsentError(err) {
		t.Fatalf("local admission = %v", err)
	}
	if err := schema.CheckSharedStoreMigrateGate(ctx, db, "", nil, nil); !schema.IsRemoteMigrateGateError(err) {
		t.Fatalf("shared admission = %v", err)
	}
	remote := func() error {
		return schema.CheckRemoteMigrateGateForRemoteWithRemoteCheckAndAdopt(ctx, db, "origin", func() bool { return true }, nil)
	}
	if err := remote(); !schema.IsRemoteMigrateGateError(err) {
		t.Fatalf("remote admission = %v", err)
	}
	if head() != before || scalarInt(t, ctx, db, "SELECT COUNT(*) FROM dolt_status WHERE table_name IN ('issues','metadata')") != 0 {
		t.Fatal("refusal changed the durable state")
	}
	requireColumnCount(t, ctx, db, "issues", "metadata_root_bead_id", 0)
	requireCursorRows(t, ctx, db, cursors)
	t.Setenv(schema.AllowRemoteMigrateEnv, "1")
	if err := remote(); err != nil {
		t.Fatal(err)
	}
	mustExecOn(t, ctx, db, "UPDATE issues SET title='uncommitted',updated_at=updated_at WHERE id='test-1'")
	var dirty *schema.DirtyTablesError
	if _, err := schema.MigrateUp(ctx, db); !errors.As(err, &dirty) {
		t.Fatalf("dirty guard = %v", err)
	}
	if scalarInt(t, ctx, db, "SELECT COUNT(*) FROM metadata WHERE `key`=?", isBlockedRepairOwedKey) != 1 {
		t.Fatal("dirty refusal cleared owed repair")
	}
	commitFixture(t, ctx, db, "finish fixture edit")
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
	}
	requireIndex(t, ctx, db, "issues", "idx_issues_root_metadata", 1)
	requireStamp(t, ctx, db, "issues", "test-1", historicalStamp(1))
	if scalarInt(t, ctx, db, "SELECT COUNT(*) FROM metadata WHERE `key`=?", isBlockedRepairOwedKey) != 0 {
		t.Fatal("repair still owed")
	}
	requireCursorRows(t, ctx, db, cursors)

	// A surviving local marker alone cannot authorize the indexed read.
	t.Setenv(schema.AllowRemoteMigrateEnv, "")
	mustExecOn(t, ctx, db, "ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata, DROP COLUMN metadata_root_bead_id")
	insertStampedIssues(t, ctx, db, "wisps", []stampedIssue{{id: "test-w", status: "open", ephemeral: true, stamp: historicalStamp(2)}}, true)
	before = head()
	if got := issueops.LoadMetadataIndexes(ctx, db); got != issueops.IssuesRootMetadataIndex {
		t.Fatalf("stale clone marker enabled indexed reads: %d", got)
	}
	if err := remote(); err != nil {
		t.Fatal(err)
	}
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
	}
	if head() != before {
		t.Fatal("wisp-only repair changed durable HEAD")
	}
	requireStamp(t, ctx, db, "wisps", "test-w", historicalStamp(2))
	requireIndex(t, ctx, db, "wisps", "idx_wisps_root_metadata", 1)
	requireCursorRows(t, ctx, db, cursors)
}

// Start with the shipped extension bodies and markers at the old fork's
// cursors. A higher MAX(version) alone cannot prove content compatibility.
func TestEmbeddedRootMetadataForkUpgrade(t *testing.T) {
	requireEmbedded(t)
	ctx := t.Context()
	dir := seedMainSchemaAt(t, ctx, 66)
	db, cleanup := openPinnedConn(t, ctx, dir)
	defer cleanup()
	if _, err := schema.MigrateIgnoredUpTo(ctx, db, 26); err != nil {
		t.Fatal(err)
	}
	for _, tier := range []struct{ table, marker, hash string }{
		{"issues", "metadata", issueops.RootMetadataIssuesMigrationHash},
		{"wisps", "local_metadata", issueops.RootMetadataWispsMigrationHash},
	} {
		body, err := schema.RootMetadataMigrationSQL(tier.table)
		if err != nil {
			t.Fatal(err)
		}
		mustExecOn(t, ctx, db, body)
		mustExecOn(t, ctx, db, "REPLACE INTO "+tier.marker+" (`key`,value) VALUES (?, '1')", "schema.root_metadata."+tier.table+"."+tier.hash)
		insertStampedIssues(t, ctx, db, tier.table, []stampedIssue{{id: "old-" + tier.table, status: "open", ephemeral: tier.table == "wisps", stamp: historicalStamp(3)}}, true)
	}
	commitFixture(t, ctx, db, "fork at main 66 and ignored 26")
	if _, err := schema.MigrateUp(ctx, db); err != nil {
		t.Fatal(err)
	}
	if got := issueops.LoadMetadataIndexes(ctx, db); got != issueops.IssuesRootMetadataIndex|issueops.WispsRootMetadataIndex {
		t.Fatalf("lost fork capabilities: %d", got)
	}
	for _, table := range []string{"issues", "wisps"} {
		requireStamp(t, ctx, db, table, "old-"+table, historicalStamp(3))
		requireIndex(t, ctx, db, table, "idx_"+table+"_root_metadata", 1)
	}
	for _, tc := range []struct {
		cursor, file string
		version      int
		read         func(string) (string, error)
	}{
		{"schema_migrations", "0075_repair_is_blocked_after_0059.up.sql", 75, schema.MigrationSQL},
		{"ignored_schema_migrations", "0032_repair_is_blocked_after_0059.up.sql", 32, schema.IgnoredMigrationSQL},
	} {
		body, err := tc.read(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		if scalarInt(t, ctx, db, "SELECT COUNT(*) FROM "+tc.cursor+" WHERE version=? AND content_hash=?", tc.version, fmt.Sprintf("%x", sha256.Sum256([]byte(body)))) != 1 {
			t.Fatalf("missing upstream migration identity for %s", tc.file)
		}
	}
	if n, err := schema.MigrateUp(ctx, db); err != nil || n != 0 {
		t.Fatalf("reopen = %d, %v", n, err)
	}
}

// Apply only the upstream numbered bodies. Matching both version maxima
// must not stand in for the fork extension, even on a fresh empty store.
func TestEmbeddedRootMetadataNumberedOnlyControl(t *testing.T) {
	requireEmbedded(t)
	ctx := t.Context()
	db, cleanup := openPinnedConn(t, ctx, seedMainSchemaAt(t, ctx, 75))
	defer cleanup()
	if _, err := schema.MigrateIgnoredUpTo(ctx, db, 32); err != nil {
		t.Fatal(err)
	}
	if got := issueops.LoadMetadataIndexes(ctx, db); got != 0 {
		t.Fatalf("numbered SQL alone enabled indexes: %v", got)
	}
	for _, table := range []string{"issues", "wisps"} {
		requireColumnCount(t, ctx, db, table, "metadata_root_bead_id", 0)
		requireIndex(t, ctx, db, table, "idx_"+table+"_root_metadata", 0)
	}
	withoutMigrateConsent(t)
	if _, err := schema.MigrateUp(ctx, db); !schema.IsMigrateConsentError(err) {
		t.Fatalf("numbered-only admission = %v", err)
	}
}

// The index and its marker can survive a change to the generation expression.
// The JSON residual cannot recover a row discarded by a wrong candidate key.
func TestEmbeddedRootMetadataWrongField(t *testing.T) {
	requireEmbedded(t)
	for _, tc := range []struct {
		tables       sqlbuild.FilterTables
		marker, hash string
		other        issueops.MetadataIndexes
	}{
		{sqlbuild.IssuesFilterTables, "metadata", issueops.RootMetadataIssuesMigrationHash, issueops.WispsRootMetadataIndex},
		{sqlbuild.WispsFilterTables, "local_metadata", issueops.RootMetadataWispsMigrationHash, issueops.IssuesRootMetadataIndex},
	} {
		table := tc.tables.Main
		t.Run(table, func(t *testing.T) {
			ctx := t.Context()
			db, cleanup := openPinnedConn(t, ctx, seedMainSchemaAt(t, ctx, 66))
			defer cleanup()
			if _, err := schema.MigrateUp(ctx, db); err != nil {
				t.Fatal(err)
			}
			key := "schema.root_metadata." + table + "." + tc.hash
			mustExecOn(t, ctx, db, "ALTER TABLE "+table+" DROP INDEX idx_"+table+"_root_metadata, DROP COLUMN metadata_root_bead_id")
			body, err := schema.RootMetadataMigrationSQL(table)
			if err != nil {
				t.Fatal(err)
			}
			mustExecOn(t, ctx, db, strings.ReplaceAll(body, `$."gc.root_bead_id"`, "$.other"))
			root := strings.Repeat("界", 256)
			mustExecOn(t, ctx, db, "INSERT INTO "+table+" (id,title,description,design,acceptance_criteria,notes,metadata) VALUES ('test-drift','Example','','','','',JSON_OBJECT('gc.root_bead_id', ?, 'other', 'wrong'))", root)
			for _, markers := range []int{1, 0} {
				if markers == 0 {
					mustExecOn(t, ctx, db, "DELETE FROM "+tc.marker+" WHERE `key`=?", key)
				}
				if table == "issues" {
					commitFixture(t, ctx, db, "prepare mismatched root index")
				}
				caps := issueops.LoadMetadataIndexes(ctx, db)
				if caps != tc.other {
					t.Fatalf("%d markers: capabilities = %v, want %v", markers, caps, tc.other)
				}
				filter := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": root}}
				clear := issueops.ScopeMetadataIndexesTransaction(ctx, db)
				where, args, err := issueops.BuildIssueFilterClausesInTx(db, "", filter, tc.tables)
				clear()
				if err != nil {
					t.Fatal(err)
				}
				if got := scalarInt(t, ctx, db, "SELECT COUNT(*) FROM "+table+" WHERE "+strings.Join(where, " AND "), args...); got != 1 {
					t.Fatalf("portable read found %d rows", got)
				}
				if _, err := schema.MigrateUp(ctx, db); err == nil || !strings.Contains(err.Error(), "incompatible shape") {
					t.Fatalf("migration should refuse mismatched expression: %v", err)
				}
				if got := scalarInt(t, ctx, db, "SELECT COUNT(*) FROM "+tc.marker+" WHERE `key`=?", key); got != markers {
					t.Fatalf("marker count changed from %d to %d", markers, got)
				}
				if got := scalarString(t, ctx, db, "SELECT metadata_root_bead_id FROM "+table+" WHERE id='test-drift'"); got != "wrong" {
					t.Fatalf("migration changed the existing column: %q", got)
				}
			}
		})
	}
}

// Rebuild just the clone-local tier under a surviving marker. No migration
// runs here, so a missing table and a malformed index must both be safe reads.
func TestEmbeddedRootMetadataRebuiltWispShapes(t *testing.T) {
	requireEmbedded(t)
	ctx := t.Context()
	db, cleanup := openPinnedConn(t, ctx, seedMainSchemaAt(t, ctx, 1))
	defer cleanup()
	body, err := schema.RootMetadataMigrationSQL("wisps")
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, want bool) {
		t.Helper()
		requireRootReadPath(t, db, sqlbuild.WispsFilterTables, want)
		got, err := issueops.RootMetadataIndexPresent(ctx, db, "wisps")
		if err != nil || got != want {
			t.Fatalf("wisps index = %v, %v, want %v", got, err, want)
		}
	}
	check(t, false)
	mustExecOn(t, ctx, db, "CREATE TABLE local_metadata (`key` VARCHAR(255) PRIMARY KEY, value TEXT)")
	mustExecOn(t, ctx, db, "INSERT INTO local_metadata VALUES (?, '1')", "schema.root_metadata.wisps."+issueops.RootMetadataWispsMigrationHash)
	check(t, false)
	for _, tc := range []struct {
		name, from, to string
	}{
		{"path case", "gc.root_bead_id", "GC.root_bead_id"},
		{"source", "EXTRACT(metadata", "EXTRACT(other"},
		{"width", "VARCHAR(255)", "VARCHAR(254)"},
		{"prefix length", ", 255)", ", 254)"},
		{"collation", "utf8mb4_bin", "utf8mb4_general_ci"},
		{"partial index", "(metadata_root_bead_id)", "(metadata_root_bead_id(32))"},
		{"composite index", "(metadata_root_bead_id)", "(metadata_root_bead_id, id)"},
		{"unique index", "CREATE INDEX", "CREATE UNIQUE INDEX"},
		{"canonical", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mustExecOn(t, ctx, db, "CREATE TABLE wisps (id VARCHAR(32) PRIMARY KEY, metadata JSON, other JSON)")
			defer mustExecOn(t, ctx, db, "DROP TABLE wisps")
			mustExecOn(t, ctx, db, strings.ReplaceAll(body, tc.from, tc.to))
			check(t, tc.from == "")
		})
	}
}

// Dolt before 2.8.6 loses a table with a computed column, once a UNIQUE index
// is added to it, under a short name: wisps is then "not found" for upstream's
// `UPDATE wisps w SET ...`. A store that already has our computed column when
// the numbered steps add uk_wisps_arrival_seq is such a table. The embedded
// engine takes the same explicit heal as a server does. It skips where the
// engine in use does not have the fault.
func TestEmbeddedHealWispsShortName(t *testing.T) {
	requireEmbedded(t)
	ctx := t.Context()
	dir := seedMainSchemaAt(t, ctx, 66)
	db, cleanup := openPinnedConn(t, ctx, dir)
	defer cleanup()
	if _, err := schema.MigrateIgnoredUpTo(ctx, db, 26); err != nil {
		t.Fatal(err)
	}
	for _, tier := range []struct{ table, marker, hash string }{
		{"issues", "metadata", issueops.RootMetadataIssuesMigrationHash},
		{"wisps", "local_metadata", issueops.RootMetadataWispsMigrationHash},
	} {
		body, err := schema.RootMetadataMigrationSQL(tier.table)
		if err != nil {
			t.Fatal(err)
		}
		mustExecOn(t, ctx, db, body)
		mustExecOn(t, ctx, db, "REPLACE INTO "+tier.marker+" (`key`,value) VALUES (?, '1')", "schema.root_metadata."+tier.table+"."+tier.hash)
	}
	commitFixture(t, ctx, db, "fork at main 66 and ignored 26")
	if _, err := schema.MigrateUpTo(ctx, db, schema.LatestVersion()); err != nil {
		t.Fatal(err)
	}
	if _, err := schema.MigrateIgnoredUpTo(ctx, db, schema.LatestIgnoredVersion()); err != nil {
		t.Fatal(err)
	}
	const shortName = "UPDATE wisps w SET w.is_blocked = w.is_blocked WHERE 1 = 0"
	if _, err := db.ExecContext(ctx, shortName); err == nil {
		t.Skip("this engine keeps wisps under a short name after the unique index; the fault is not here")
	}
	healed, err := schema.HealWispsShortName(ctx, db)
	if err != nil || !healed {
		t.Fatalf("heal = %v, %v", healed, err)
	}
	mustExecOn(t, ctx, db, shortName)
	if ok, err := issueops.RootMetadataIndexPresent(ctx, db, "wisps"); err != nil || !ok {
		t.Fatalf("RootMetadataIndexPresent(wisps) = %v, %v", ok, err)
	}
	if healed, err := schema.HealWispsShortName(ctx, db); err != nil || healed {
		t.Fatalf("second heal = %v, %v", healed, err)
	}
}
