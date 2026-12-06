// root-metadata-upgrade proves the release backport -> upstream transition on a
// disposable Dolt server. Run from the repository root; never use a live port.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/storage/schema"
)

var ctx = context.Background()

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func check(ok bool, message string) {
	if !ok {
		panic(message)
	}
}

func main() {
	port := flag.Int("port", 0, "own disposable Dolt server port (never 3307)")
	upstream := flag.String("upstream-bd", "", "absolute path to canonical pinned upstream bd build")
	ported := flag.Bool("upstream-index-migration", false, "expect the separately reviewed 0075/0032 upstream migration artifact")
	flag.Parse()
	check(*port > 0 && *port != 3307 && filepath.IsAbs(*upstream), "require disposable port and absolute upstream binary")
	db, err := sql.Open("mysql", fmt.Sprintf("root@tcp(127.0.0.1:%d)/?multiStatements=true", *port))
	must(err)
	db.SetMaxOpenConns(1)
	defer db.Close()
	execSQL := func(q string, args ...any) { _, err := db.ExecContext(ctx, q, args...); must(err) }
	call := func(q string) { must(schema.DrainCall(ctx, db, q)) }
	scalar := func(q string) int {
		var n int
		must(db.QueryRowContext(ctx, q).Scan(&n))
		return n
	}
	name := fmt.Sprintf("root_upgrade_%d", time.Now().UnixNano())
	execSQL("CREATE DATABASE " + name)
	execSQL("USE " + name)
	defer execSQL("DROP DATABASE " + name)
	_, err = schema.MigrateUpTo(ctx, db, 66)
	must(err)
	paths, err := filepath.Glob("internal/storage/schema/migrations/ignored/*.up.sql")
	must(err)
	sort.Strings(paths)
	execSQL("REPLACE INTO dolt_ignore VALUES ('ignored_schema_migrations', true)")
	execSQL("CREATE TABLE IF NOT EXISTS ignored_schema_migrations (version INT PRIMARY KEY, content_hash VARCHAR(64))")
	for _, p := range paths {
		v, err := strconv.Atoi(strings.SplitN(filepath.Base(p), "_", 2)[0])
		must(err)
		check(v <= 26, "release backport allocated an ignored ordinal")
		body, err := schema.IgnoredMigrationSQL(filepath.Base(p))
		must(err)
		call(body)
		execSQL("INSERT IGNORE INTO ignored_schema_migrations VALUES (?, ?)", v, fmt.Sprintf("%x", sha256.Sum256([]byte(body))))
	}
	values := []string{`{}`, `null`, `{"gc.root_bead_id":null}`, `{"gc.root_bead_id":"root-target"}`, `{"gc.root_bead_id":"Root-target"}`, `{"gc.root_bead_id":"root-target "}`, `{"gc.root_bead_id":42}`, `{"gc.root_bead_id":true}`}
	long, err := json.Marshal(map[string]string{"gc.root_bead_id": strings.Repeat("界", 300)})
	must(err)
	values = append(values, string(long))
	columns := map[string]string{}
	before := map[string]string{}
	for _, table := range []string{"issues", "wisps"} {
		for i := 0; i < 180; i++ {
			execSQL("INSERT INTO "+table+" (id,title,description,design,acceptance_criteria,notes,metadata,updated_at,ephemeral) VALUES (?, 'Example','','','','',?,'2024-01-01',?)", fmt.Sprintf("%s-%03d", table, i), values[i%len(values)], table == "wisps")
		}
		//nolint:gosec // G202: table is one of the two literal fixture tiers above.
		r, err := db.Query("SELECT * FROM " + table + " LIMIT 0")
		must(err)
		c, err := r.Columns()
		must(err)
		must(r.Close())
		for i := range c {
			c[i] = "`" + c[i] + "`"
		}
		columns[table] = strings.Join(c, ",")
		before[table] = snapshot(db, table, columns[table])
	}
	call("CALL DOLT_ADD('-A')")
	call("CALL DOLT_COMMIT('-m','populated pre-backport schema')")
	check(issueops.LoadMetadataIndexes(ctx, db) == 0, "old store enabled index")
	call("CALL DOLT_BRANCH('before_root_index')")
	n, err := schema.MigrateUp(ctx, db)
	must(err)
	check(n == 2, "expected two content-addressed backport steps")
	check(scalar("SELECT MAX(version) FROM schema_migrations") == 66 && scalar("SELECT MAX(version) FROM ignored_schema_migrations") == 26, "backport consumed upstream ordinals")
	check(issueops.LoadMetadataIndexes(ctx, db) == 3, "both tiers must be indexed")
	for _, table := range []string{"issues", "wisps"} {
		check(snapshot(db, table, columns[table]) == before[table], "backport changed original row fields")
	}
	call("CALL DOLT_CHECKOUT('before_root_index')")
	fmt.Printf("old branch caps=%d, columns=%d, markers=%d\n", issueops.LoadMetadataIndexes(ctx, db), scalar("SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='issues' AND column_name='metadata_root_bead_id'"), scalar("SELECT COUNT(*) FROM metadata WHERE `key` LIKE 'schema.root_metadata.%'"))
	check(issueops.LoadMetadataIndexes(ctx, db)&issueops.IssuesRootMetadataIndex == 0, "old branch enabled absent durable index")
	call("CALL DOLT_CHECKOUT('main')")
	check(issueops.LoadMetadataIndexes(ctx, db)&issueops.IssuesRootMetadataIndex != 0, "branch switch lost durable marker")
	// Missing markers (e.g. a clone) replay independently; a partial DDL with
	// only the column present also converges. No numbered cursor is changed.
	execSQL("ALTER TABLE issues DROP INDEX idx_issues_root_metadata")
	call("CALL DOLT_COMMIT('-Am','partial index fixture')")
	execSQL("DELETE FROM local_metadata WHERE `key` LIKE 'schema.root_metadata.%'")
	execSQL("DELETE FROM metadata WHERE `key` LIKE 'schema.root_metadata.%'")
	call("CALL DOLT_COMMIT('-Am','missing durable marker fixture')")
	n, err = schema.MigrateUp(ctx, db)
	must(err)
	check(n == 2, "clone/partial DDL replay did not run")
	n, err = schema.MigrateUp(ctx, db)
	must(err)
	check(n == 0, "steady state ran DDL")
	execSQL("DELETE FROM metadata WHERE `key` LIKE 'schema.root_metadata.issues.%'")
	call("CALL DOLT_COMMIT('-Am','pending issue marker fixture')")
	execSQL("UPDATE issues SET title='uncommitted' WHERE id='issues-000'")
	_, err = schema.MigrateUp(ctx, db)
	var dirty *schema.DirtyTablesError
	check(errors.As(err, &dirty), "pending backport swallowed dirty user data")
	check(issueops.LoadMetadataIndexes(ctx, db) == issueops.WispsRootMetadataIndex, "failed migration recorded completion")
	execSQL("UPDATE issues SET title='Example', updated_at='2024-01-01' WHERE id='issues-000'")
	_, err = schema.MigrateUp(ctx, db)
	must(err)
	fmt.Println("PASS backport: cursors 66/26; 360 complete rows/timestamps unchanged; partial DDL, missing-marker replay, dirty refusal and no-op reopen")
	workspace, err := os.MkdirTemp(".scratch", "root-upgrade-cli-")
	must(err)
	abs, err := filepath.Abs(workspace)
	must(err)
	beads := filepath.Join(abs, ".beads")
	must(os.MkdirAll(filepath.Join(beads, "dolt"), 0700))
	meta, err := json.Marshal(map[string]any{"database": "dolt", "backend": "dolt", "dolt_mode": "server", "dolt_server_host": "127.0.0.1", "dolt_server_user": "root", "dolt_database": name})
	must(err)
	must(os.WriteFile(filepath.Join(beads, "metadata.json"), meta, 0600))
	must(os.WriteFile(filepath.Join(beads, "dolt-server.port"), []byte(strconv.Itoa(*port)), 0600))
	var env []string
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "BEADS_") && !strings.HasPrefix(e, "BD_") {
			env = append(env, e)
		}
	}
	env = append(env, "BEADS_DIR="+beads, "BEADS_DOLT_AUTO_START=0", "BD_DISABLE_METRICS=1", "DO_NOT_TRACK=1", "BD_ALLOW_REMOTE_MIGRATE=1")
	run := func(args ...string) []byte {
		cmd := exec.CommandContext(ctx, *upstream, args...)
		cmd.Dir, cmd.Env = abs, env
		out, err := cmd.Output()
		if err != nil {
			panic(fmt.Sprintf("upstream %v: %v %s", args, err, stderr(err)))
		}
		return out
	}
	fmt.Printf("upstream binary: %s\n", run("version"))
	fmt.Printf("upstream migration: %s\n", run("migrate", "--json"))
	mainVersion, ignoredVersion := 74, 31
	if *ported {
		mainVersion, ignoredVersion = 75, 32
	}
	check(scalar("SELECT MAX(version) FROM schema_migrations") == mainVersion && scalar("SELECT MAX(version) FROM ignored_schema_migrations") == ignoredVersion, "upstream skipped numbered migrations")
	check(scalar("SELECT COUNT(*) FROM schema_migrations WHERE version BETWEEN 67 AND 74") == 8 && scalar("SELECT COUNT(*) FROM ignored_schema_migrations WHERE version BETWEEN 27 AND 31") == 5, "upstream skipped an individual migration")
	check(scalar("SELECT COUNT(*) FROM issue_versions") == 0 && scalar("SELECT COUNT(*) FROM id_tombstones") == 0, "upstream additive surfaces unavailable")
	for _, table := range []string{"issues", "wisps"} {
		check(snapshot(db, table, columns[table]) == before[table], "upstream changed an original row field")
		check(scalar("SELECT COUNT(*) FROM "+table+" WHERE current_revision=1") == 180, "upstream revision migration skipped")
		check(scalar("SELECT COUNT(*) FROM "+table+" FORCE INDEX (idx_"+table+"_root_metadata) WHERE metadata_root_bead_id='root-target' AND JSON_UNQUOTE(JSON_EXTRACT(metadata, '$.\"gc.root_bead_id\"'))='root-target'") == 20, "root index or exact semantics lost")
	}
	for _, args := range [][]string{{"list", "--all", "--limit", "0", "--metadata-field", "gc.root_bead_id=root-target", "--json"}, {"query", "metadata.gc.root_bead_id=root-target", "--all", "--limit", "0", "--json"}} {
		var got []struct {
			ID string `json:"id"`
		}
		must(json.Unmarshal(run(args...), &got))
		wantCount := 20
		if args[0] == "query" {
			wantCount *= 2
		}
		check(len(got) == wantCount, "upstream CLI membership count differs")
		for _, row := range got {
			i, err := strconv.Atoi(row.ID[strings.LastIndex(row.ID, "-")+1:])
			must(err)
			check(i%len(values) == 3, "upstream CLI root semantics differ")
		}
		fmt.Printf("PASS upstream bd %s membership (%d rows)\n", args[0], len(got))
	}
	fmt.Printf("PASS actual upstream open: cursors %d/%d; migrations 67-74/27-31 applied; all 360 original rows preserved; root lookup/index intact\n", mainVersion, ignoredVersion)
}

func stderr(err error) string {
	var e *exec.ExitError
	if errors.As(err, &e) {
		return string(e.Stderr)
	}
	return ""
}

func snapshot(db *sql.DB, table, columns string) string {
	//nolint:gosec // G202: identifiers come only from this probe's own freshly created schema.
	r, err := db.Query("SELECT " + columns + " FROM " + table + " ORDER BY id")
	must(err)
	defer r.Close()
	c, err := r.Columns()
	must(err)
	var out [][]sql.NullString
	for r.Next() {
		row := make([]sql.NullString, len(c))
		p := make([]any, len(c))
		for i := range row {
			p[i] = &row[i]
		}
		must(r.Scan(p...))
		out = append(out, row)
	}
	must(r.Err())
	b, err := json.Marshal(out)
	must(err)
	check(len(out) > 0, "fixture unexpectedly empty")
	return string(b)
}
