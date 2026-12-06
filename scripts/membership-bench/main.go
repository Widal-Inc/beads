// membership-bench validates the release-line metadata index on a disposable
// Dolt server. It refuses the production port and creates only its own database.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	osexec "os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/steveyegge/beads/internal/query"
	"github.com/steveyegge/beads/internal/storage/depid"
	domaindb "github.com/steveyegge/beads/internal/storage/domain/db"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/storage/rowid"
	"github.com/steveyegge/beads/internal/storage/schema"
	"github.com/steveyegge/beads/internal/storage/sqlbuild"
	"github.com/steveyegge/beads/internal/types"
)

var ctx = context.Background()
var serverPID int
var bulkLoad bool
var bdPath string
var cliBaseline = map[string][]string{}
var cliBaselineJSON = map[string]string{}
var cliTimedOut = map[string]bool{}
var cliExpectedIDs = map[string]map[string]bool{"list": {}, "query": {}}

func cpuTicks() uint64 {
	if serverPID == 0 {
		return 0
	}
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", serverPID))
	must(e)
	fields := strings.Fields(string(b))
	u, e := strconv.ParseUint(fields[13], 10, 64)
	must(e)
	s, e := strconv.ParseUint(fields[14], 10, 64)
	must(e)
	return u + s
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func exec(db *sql.DB, q string, args ...any) { _, e := db.ExecContext(ctx, q, args...); must(e) }
func call(db *sql.DB, q string)              { must(schema.DrainCall(ctx, db, q)) }
func file(db *sql.DB, name string) {
	root, e := os.OpenRoot("internal/storage/schema/migrations")
	must(e)
	defer func() { must(root.Close()) }()
	b, e := root.ReadFile(strings.TrimPrefix(name, "internal/storage/schema/migrations/"))
	must(e)
	call(db, string(b))
}
func main() {
	port := flag.Int("port", 0, "isolated localhost Dolt port (required, never 3307)")
	rows := flag.Int("rows", 100000, "durable rows, 92% closed")
	reps := flag.Int("reps", 7, "timed read repetitions")
	history := flag.Bool("history10x", false, "multiply only the closed-history rows by ten")
	relations := flag.Bool("relations", false, "seed 1.5 dependencies, one label and 0.1 comments per base row (requires --bulk-load)")
	flag.IntVar(&serverPID, "server-pid", 0, "own disposable Dolt PID, for Linux CPU ticks")
	flag.BoolVar(&bulkLoad, "bulk-load", false, "seed via LOAD DATA LOCAL INFILE on a disposable server with local_infile enabled")
	flag.StringVar(&bdPath, "bd", "", "absolute path to a built bd for CLI parity and latency")
	flag.Parse()
	if serverPID != 0 {
		b, e := os.ReadFile(fmt.Sprintf("/proc/%d/environ", serverPID))
		must(e)
		city := os.Getenv("GC_CITY")
		if city == "" || !strings.Contains(string(b), "GC_CITY="+city+"\x00") {
			panic("server is outside this city")
		}
		cwd, e := os.Readlink(fmt.Sprintf("/proc/%d/cwd", serverPID))
		must(e)
		if !strings.HasPrefix(cwd, city+"/") {
			panic("server cwd is outside this city")
		}
	}
	if *port <= 0 || *port == 3307 || *rows < 1000 || *reps < 1 {
		panic("use a disposable server and at least 1000 rows")
	}
	if *relations && !bulkLoad {
		panic("--relations requires --bulk-load")
	}
	for i := 100; i < 108; i++ {
		id := fmt.Sprintf("bench-issues-%08d", i)
		cliExpectedIDs["list"][id], cliExpectedIDs["query"][id] = true, true
		if i < *rows/10 {
			cliExpectedIDs["query"][fmt.Sprintf("bench-wisps-%08d", i)] = true
		}
	}
	db, e := sql.Open("mysql", fmt.Sprintf("root@tcp(127.0.0.1:%d)/?multiStatements=true&parseTime=true", *port))
	must(e)
	db.SetMaxOpenConns(1)
	defer db.Close()
	// Keep fixtures serial: catalog scans can race another fixture's DROP.
	var locked int
	must(db.QueryRow("SELECT GET_LOCK('membership-benchmark', 600)").Scan(&locked))
	if locked != 1 {
		panic("another membership benchmark holds the fixture lock")
	}
	defer func() {
		var released int
		must(db.QueryRow("SELECT RELEASE_LOCK('membership-benchmark')").Scan(&released))
	}()
	name := fmt.Sprintf("membership_bench_%d", time.Now().UnixNano())
	exec(db, "CREATE DATABASE "+name)
	exec(db, "USE "+name)
	completed := false
	defer func() {
		if completed {
			exec(db, "DROP DATABASE "+name)
		} else {
			fmt.Printf("FAILED fixture retained for inspection: %s on port %d\n", name, *port)
		}
	}()
	fmt.Printf("fixture=%s rows=%d history10x=%v\n", name, *rows, *history)
	// Reconstruct the old release schema, including clone-local tables, using
	// the actual shipped SQL. No production files or databases are read.
	_, e = schema.MigrateUpTo(ctx, db, 66)
	must(e)
	paths, e := filepath.Glob("internal/storage/schema/migrations/ignored/*.up.sql")
	must(e)
	sort.Strings(paths)
	for _, p := range paths {
		if filepath.Base(p) < "0027" {
			file(db, p)
		}
	}
	exec(db, "CREATE TABLE IF NOT EXISTS ignored_schema_migrations (version INT PRIMARY KEY, content_hash VARCHAR(64))")
	exec(db, "INSERT IGNORE INTO ignored_schema_migrations (version) VALUES (26)")
	fmt.Println("old-schema capabilities:", issueops.LoadMetadataIndexes(ctx, db))
	// A different release may have consumed these version numbers without
	// adding our columns. Its migration identities must leave both tiers generic.
	exec(db, "INSERT INTO schema_migrations (version,content_hash) VALUES (67,'other-lineage')")
	exec(db, "INSERT INTO ignored_schema_migrations (version,content_hash) VALUES (27,'other-lineage')")
	if issueops.LoadMetadataIndexes(ctx, db) != 0 {
		panic("unrelated migration lineage enabled indexes")
	}
	exec(db, "DELETE FROM schema_migrations WHERE version=67")
	exec(db, "DELETE FROM ignored_schema_migrations WHERE version=27")
	fmt.Println("unrelated migration lineage fallback PASS")
	seed(db, "issues", *rows, 0)
	seed(db, "wisps", *rows/10, 0)
	if *history {
		seed(db, "issues", *rows/100*92*9, *rows)
		seed(db, "wisps", *rows/1000*92*9, *rows/10)
	}
	if *relations {
		seedRelations(db, "issues", *rows)
		seedRelations(db, "wisps", *rows/10)
	}
	seedHistoricalMetadata(db)
	checkHistoricalMetadata(db, false)
	for _, table := range []string{"issues", "wisps"} {
		exec(db, "UPDATE "+table+" SET updated_at='2024-01-01 00:00:00' WHERE id=?", "bench-"+table+"-00000000")
	}
	semantics(db, false)
	writeBench(db, false)
	cliBench(name, *port, *reps, false)
	call(db, "CALL DOLT_ADD('-A')")
	call(db, "CALL DOLT_COMMIT('-m','benchmark old schema')")
	start := time.Now()
	_, e = schema.MigrateUp(ctx, db)
	must(e)
	fmt.Printf("migration_ms=%.3f capabilities=%+v\n", float64(time.Since(start).Microseconds())/1000, issueops.LoadMetadataIndexes(ctx, db))
	checkHistoricalMetadata(db, true)
	for _, table := range []string{"issues", "wisps"} {
		var preserved bool
		must(db.QueryRow("SELECT updated_at='2024-01-01 00:00:00' FROM "+table+" WHERE id=?", "bench-"+table+"-00000000").Scan(&preserved))
		if !preserved {
			panic("migration changed updated_at")
		}
	}
	// Replaying the new DDL proves idempotence after either ALTER has succeeded.
	for i := 0; i < 2; i++ {
		body, err := schema.RootMetadataMigrationSQL("issues")
		must(err)
		call(db, body)
		body, err = schema.RootMetadataMigrationSQL("wisps")
		must(err)
		call(db, body)
	}
	semantics(db, true)
	exec(db, "SET collation_connection='utf8mb4_0900_ai_ci'")
	semantics(db, true)
	exec(db, "SET collation_connection='utf8mb4_0900_bin'")
	for _, table := range []sqlbuild.FilterTables{sqlbuild.IssuesFilterTables, sqlbuild.WispsFilterTables} {
		filter := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root-target"}, SortBy: "priority"}
		for _, index := range []bool{false, true} {
			table.RootMetadataIndex = index
			clauses, args, e := sqlbuild.BuildIssueFilterClauses("", filter, table)
			must(e)
			q := "SELECT id FROM " + table.Main + " WHERE " + strings.Join(clauses, " AND ") + " ORDER BY priority ASC, created_at DESC, id ASC"
			fmt.Printf("PLAN %s indexed=%v\n", table.Main, index)
			dump(db, "EXPLAIN FORMAT=TREE "+q, args...)
			var times []float64
			cpuStart := cpuTicks()
			for i := 0; i < *reps+1; i++ {
				start := time.Now()
				ids(db, q, args...)
				if i > 0 {
					times = append(times, float64(time.Since(start).Microseconds())/1000)
				}
			}
			sort.Float64s(times)
			fmt.Printf("read %s indexed=%v median_ms=%.3f pmax_ms=%.3f cpu_ticks_per_read=%.3f\n", table.Main, index, times[len(times)/2], times[len(times)-1], float64(cpuTicks()-cpuStart)/float64(*reps+1))
		}
	}
	// Exercise the exact list/query storage paths, including the mixed-tier
	// merge and ordering, rather than only a hand-written indexed SELECT.
	node, e := query.Parse("metadata.gc.root_bead_id=root-target")
	must(e)
	qr, e := query.NewEvaluator(time.Now()).Evaluate(node)
	must(e)
	if qr.RequiresPredicate {
		panic("query unexpectedly needs an in-memory predicate")
	}
	forms := map[string]types.IssueFilter{"list": {MetadataFields: map[string]string{"gc.root_bead_id": "root-target"}}, "query": qr.Filter}
	for _, label := range []string{"list", "query"} {
		f := forms[label]
		for _, backend := range []string{"classic", "repository"} {
			var want []string
			var wantJSON string
			for _, enabled := range []bool{false, true} {
				start := time.Now()
				cpuStart := cpuTicks()
				var got []string
				var payload string
				for i := 0; i < *reps; i++ {
					tx, e := db.BeginTx(ctx, nil)
					must(e)
					clear := issueops.ScopeMetadataIndexesTransaction(tx, caps(enabled))
					var found []*types.IssueWithCounts
					if backend == "classic" {
						found, e = issueops.SearchIssuesWithCountsInTx(ctx, tx, "", f)
					} else {
						page, err := domaindb.NewIssueSQLRepository(tx).SearchAcrossIssuesAndWispsWithCounts(ctx, "", f)
						e = err
						found = page.Items
					}
					clear()
					must(e)
					body, err := json.Marshal(found)
					must(err)
					payload = string(body)
					must(tx.Rollback())
					got = nil
					for _, x := range found {
						got = append(got, x.ID)
					}
				}
				if !enabled {
					want = got
					wantJSON = payload
				} else if !reflect.DeepEqual(want, got) || wantJSON != payload {
					panic("mixed list/query complete JSON parity failed")
				}
				fmt.Printf("%s %s counts indexed=%v mean_ms=%.3f matches=%d cpu_ticks_per_read=%.3f\n", backend, label, enabled, float64(time.Since(start).Microseconds())/1000/float64(*reps), len(got), float64(cpuTicks()-cpuStart)/float64(*reps))
			}
		}
	}
	cliBench(name, *port, *reps, true)
	writeBench(db, true)
	// Roll back both DDLs and their cursors, then prove generic queries still work.
	exec(db, "ALTER TABLE issues DROP INDEX idx_issues_root_metadata, DROP COLUMN metadata_root_bead_id")
	exec(db, "ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata, DROP COLUMN metadata_root_bead_id")
	exec(db, "DELETE FROM local_metadata WHERE `key` LIKE 'schema.root_metadata.%'")
	exec(db, "DELETE FROM metadata WHERE `key` LIKE 'schema.root_metadata.%'")
	semantics(db, false)
	fmt.Println("rollback capabilities:", issueops.LoadMetadataIndexes(ctx, db))
	checkHistoricalMetadata(db, false)
	fmt.Println("PASS: old schema, upgrade, replay, parity, writes, rollback")
	completed = true
}

func seedHistoricalMetadata(db *sql.DB) {
	for _, table := range []string{"issues", "wisps"} {
		for _, suffix := range []string{"a", "b"} {
			metadata, e := json.Marshal(map[string]string{"gc.root_bead_id": strings.Repeat("界", 1024) + suffix})
			must(e)
			exec(db, "INSERT INTO "+table+" (id,title,status,metadata,description,design,acceptance_criteria,notes,updated_at) VALUES (?, 'Example', 'closed', ?, '', '', '', '', '2024-01-01 00:00:00')", "historical-"+suffix, string(metadata))
		}
	}
}

func checkHistoricalMetadata(db *sql.DB, indexed bool) {
	for _, table := range []sqlbuild.FilterTables{sqlbuild.IssuesFilterTables, sqlbuild.WispsFilterTables} {
		table.RootMetadataIndex = indexed
		for _, suffix := range []string{"a", "b"} {
			filter := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": strings.Repeat("界", 1024) + suffix}}
			clauses, args, e := sqlbuild.BuildIssueFilterClauses("", filter, table)
			must(e)
			got := ids(db, "SELECT id FROM "+table.Main+" WHERE id >= 'historical-' AND id < 'historical.' AND "+strings.Join(clauses, " AND "), args...)
			if !reflect.DeepEqual(got, []string{"historical-" + suffix}) {
				panic("historical oversized metadata changed")
			}
			var preserved bool
			must(db.QueryRow("SELECT updated_at='2024-01-01 00:00:00' FROM "+table.Main+" WHERE id=?", "historical-"+suffix).Scan(&preserved))
			if !preserved {
				panic("historical row timestamp changed")
			}
		}
	}
	fmt.Printf("historical oversized metadata indexed=%v PASS\n", indexed)
}
func seed(db *sql.DB, table string, n, offset int) {
	start := time.Now()
	if bulkLoad {
		// Bound the engine's per-statement edit buffer. A single 828k-row LOAD
		// grows disproportionately expensive; batching changes only fixture setup.
		for begin := 0; begin < n; begin += 50000 {
			bulkSeed(db, table, min(50000, n-begin), offset+begin, offset != 0)
			fmt.Printf("seed progress %s %d/%d\n", table, min(begin+50000, n), n)
		}
		fmt.Printf("bulk seed %s %d ms=%.3f\n", table, n, float64(time.Since(start).Microseconds())/1000)
		return
	}
	exec(db, "START TRANSACTION")
	for base := 0; base < n; base += 500 {
		size := min(500, n-base)
		var vals []string
		var args []any
		for j := 0; j < size; j++ {
			i := base + j + offset
			status := "closed"
			if offset == 0 && i%100 >= 92 {
				status = "open"
			}
			root := fmt.Sprintf("root-%d", i/8)
			if i >= 100 && i < 108 {
				root = "root-target"
			}
			meta, _ := json.Marshal(map[string]any{"gc.root_bead_id": root, "gc.step_ref": "sample.implement", "padding": strings.Repeat("x", 128)})
			vals = append(vals, "(?,?,?,?,?,?,'','','','')")
			args = append(args, fmt.Sprintf("bench-%s-%08d", table, i), "Example issue", status, i%5, "task", string(meta))
		}
		exec(db, "INSERT INTO "+table+" (id,title,status,priority,issue_type,metadata,description,design,acceptance_criteria,notes) VALUES "+strings.Join(vals, ","), args...)
		if (base+500)%10000 == 0 {
			exec(db, "COMMIT")
			exec(db, "START TRANSACTION")
		}
	}
	exec(db, "COMMIT")
	fmt.Printf("seed %s %d ms=%.3f\n", table, n, float64(time.Since(start).Microseconds())/1000)
}
func ids(db *sql.DB, q string, args ...any) []string {
	r, e := db.Query(q, args...)
	must(e)
	defer r.Close()
	var out []string
	for r.Next() {
		var x string
		must(r.Scan(&x))
		out = append(out, x)
	}
	must(r.Err())
	return out
}
func dump(db *sql.DB, q string, args ...any) {
	r, e := db.Query(q, args...)
	must(e)
	defer r.Close()
	cols, e := r.Columns()
	must(e)
	for r.Next() {
		v := make([]sql.NullString, len(cols))
		ptr := make([]any, len(cols))
		for i := range v {
			ptr[i] = &v[i]
		}
		must(r.Scan(ptr...))
		for i := range v {
			fmt.Printf("%s ", v[i].String)
		}
		fmt.Println()
	}
	must(r.Err())
}
func semantics(db *sql.DB, index bool) {
	values := []string{`{}`, `{"gc.root_bead_id":null}`, `{"gc.root_bead_id":"null"}`, `{"gc.root_bead_id":"Root"}`, `{"gc.root_bead_id":"root"}`, `{"gc.root_bead_id":"root "}`, `{"gc.root_bead_id":42}`, `{"gc.root_bead_id":true}`, `{"gc.root_bead_id":["a","b"]}`, `{"gc.root_bead_id":{"a":1}}`, `{"GC.root_bead_id":"Root"}`, `null`}
	for _, v := range []string{strings.Repeat("x", 255) + "a", strings.Repeat("x", 255) + "b", strings.Repeat("界", 300), "café", "cafe", "", strings.Repeat("a", 10000)} {
		b, _ := json.Marshal(map[string]string{"gc.root_bead_id": v})
		values = append(values, string(b))
	}
	for _, table := range []sqlbuild.FilterTables{sqlbuild.IssuesFilterTables, sqlbuild.WispsFilterTables} {
		for i, v := range values {
			exec(db, "REPLACE INTO "+table.Main+" (id,title,metadata,description,design,acceptance_criteria,notes) VALUES (?,?,?,'','','','')", fmt.Sprintf("sem-%02d", i), "Example", v)
		}
		for _, v := range []string{"null", "Root", "root", "root ", "42", "true", `["a", "b"]`, `{"a": 1}`, "", strings.Repeat("x", 255) + "a", strings.Repeat("x", 255) + "b", strings.Repeat("界", 300), strings.Repeat("a", 10000), "cafe", "café"} {
			f := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": v}}
			table.RootMetadataIndex = false
			c, a, e := sqlbuild.BuildIssueFilterClauses("", f, table)
			must(e)
			want := ids(db, "SELECT id FROM "+table.Main+" WHERE id >= 'sem-' AND id < 'sem.' AND "+strings.Join(c, " AND ")+" ORDER BY id", a...)
			table.RootMetadataIndex = index
			c, a, e = sqlbuild.BuildIssueFilterClauses("", f, table)
			must(e)
			got := ids(db, "SELECT id FROM "+table.Main+" WHERE id >= 'sem-' AND id < 'sem.' AND "+strings.Join(c, " AND ")+" ORDER BY id", a...)
			if !reflect.DeepEqual(want, got) {
				panic(fmt.Sprintf("parity %s %q: %v != %v", table.Main, v, want, got))
			}
		}
		if index {
			exec(db, "UPDATE "+table.Main+" SET metadata=JSON_SET(metadata, '$.\"gc.root_bead_id\"', 'changed') WHERE id='sem-03'")
			got := ids(db, "SELECT id FROM "+table.Main+" WHERE metadata_root_bead_id='changed'")
			if !reflect.DeepEqual(got, []string{"sem-03"}) {
				panic("index did not update")
			}
			exec(db, "UPDATE "+table.Main+" SET metadata=JSON_REMOVE(metadata, '$.\"gc.root_bead_id\"') WHERE id='sem-03'")
			if len(ids(db, "SELECT id FROM "+table.Main+" WHERE metadata_root_bead_id='changed'")) != 0 {
				panic("index did not remove")
			}
		}
		exec(db, "DELETE FROM "+table.Main+" WHERE id LIKE 'sem-%'")
	}
	fmt.Printf("semantic parity indexed=%v PASS\n", index)
}
func writeBench(db *sql.DB, index bool) {
	for _, table := range []string{"issues", "wisps"} {
		start := time.Now()
		for i := 0; i < 40; i++ {
			exec(db, "INSERT INTO "+table+" (id,title,description,design,acceptance_criteria,notes,metadata) VALUES (?, 'Example','','','','', '{\"gc.root_bead_id\":\"write-root\"}')", fmt.Sprintf("write-%d", i))
		}
		fmt.Printf("write insert %s indexed=%v mean_ms=%.3f\n", table, index, float64(time.Since(start).Microseconds())/40000)
		start = time.Now()
		for i := 0; i < 40; i++ {
			exec(db, "UPDATE "+table+" SET metadata='{\"gc.root_bead_id\":\"write-changed\"}' WHERE id=?", fmt.Sprintf("write-%d", i))
		}
		fmt.Printf("write update %s indexed=%v mean_ms=%.3f\n", table, index, float64(time.Since(start).Microseconds())/40000)
		exec(db, "DELETE FROM "+table+" WHERE id LIKE 'write-%'")
	}
}

func caps(enabled bool) issueops.MetadataIndexes {
	if enabled {
		return issueops.IssuesRootMetadataIndex | issueops.WispsRootMetadataIndex
	}
	return 0
}

func bulkSeed(db *sql.DB, table string, n, offset int, closedOnly bool) {
	var data strings.Builder
	for j := 0; j < n; j++ {
		i := j + offset
		status := "closed"
		if !closedOnly && i%100 >= 92 {
			status = "open"
		}
		root := fmt.Sprintf("root-%d", i/8)
		if i >= 100 && i < 108 {
			root = "root-target"
		}
		meta, e := json.Marshal(map[string]any{"gc.root_bead_id": root, "gc.step_ref": "sample.implement", "padding": strings.Repeat("x", 128)})
		must(e)
		fmt.Fprintf(&data, "bench-%s-%08d\tExample issue\t%s\t%d\ttask\t%s\t\t\t\t\n", table, i, status, i%5, meta)
	}
	mysql.RegisterReaderHandler("membership-seed", func() io.Reader { return strings.NewReader(data.String()) })
	defer mysql.DeregisterReaderHandler("membership-seed")
	exec(db, "LOAD DATA LOCAL INFILE 'Reader::membership-seed' INTO TABLE "+table+" FIELDS TERMINATED BY '\\t' (id,title,status,priority,issue_type,metadata,description,design,acceptance_criteria,notes)")
}

func cliBench(database string, port, reps int, indexed bool) {
	if bdPath == "" {
		return
	}
	if !filepath.IsAbs(bdPath) {
		panic("--bd must be absolute")
	}
	// Keep generated workspaces in the caller's scratch directory for inspection.
	must(os.MkdirAll(".scratch", 0755))
	dir, e := os.MkdirTemp(".scratch", "cli-")
	must(e)
	abs, e := filepath.Abs(dir)
	must(e)
	beads := filepath.Join(abs, ".beads")
	must(os.MkdirAll(filepath.Join(beads, "dolt"), 0700))
	meta, e := json.Marshal(map[string]any{"database": "dolt", "backend": "dolt", "dolt_mode": "server", "dolt_server_host": "127.0.0.1", "dolt_server_user": "root", "dolt_database": database})
	must(e)
	must(os.WriteFile(filepath.Join(beads, "metadata.json"), meta, 0600))
	must(os.WriteFile(filepath.Join(beads, "dolt-server.port"), []byte(strconv.Itoa(port)), 0600))
	var env []string
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "BEADS_") && !strings.HasPrefix(value, "BD_") {
			env = append(env, value)
		}
	}
	env = append(env, "BEADS_DIR="+beads, "BD_DISABLE_METRICS=1", "DO_NOT_TRACK=1")
	for _, args := range [][]string{{"list", "--all", "--limit", "0", "--metadata-field", "gc.root_bead_id=root-target", "--json"}, {"query", "metadata.gc.root_bead_id=root-target", "--all", "--limit", "0", "--json"}} {
		start, cpuStart := time.Now(), cpuTicks()
		var got []string
		var payload string
		failed := false
		for i := 0; i < reps; i++ {
			cmd := osexec.Command(bdPath, args...)
			cmd.Dir, cmd.Env = abs, env
			out, err := cmd.Output()
			if err != nil {
				if exit, ok := err.(*osexec.ExitError); ok {
					if !indexed && strings.Contains(string(exit.Stderr), "i/o timeout") {
						fmt.Printf("CLI %s indexed=false TIMEOUT elapsed_ms=%.3f; unindexed CLI JSON unavailable\n", args[0], float64(time.Since(start).Microseconds())/1000)
						cliTimedOut[args[0]], failed = true, true
						break
					}
					panic(string(exit.Stderr))
				}
				must(err)
			}
			var rows []struct {
				ID string `json:"id"`
			}
			must(json.Unmarshal(out, &rows))
			var decoded any
			must(json.Unmarshal(out, &decoded))
			canonical, err := json.Marshal(decoded)
			must(err)
			payload = string(canonical)
			got = nil
			for _, row := range rows {
				got = append(got, row.ID)
			}
		}
		if failed {
			continue
		}
		if !indexed {
			cliBaseline[args[0]] = got
			cliBaselineJSON[args[0]] = payload
		} else if !cliTimedOut[args[0]] && !reflect.DeepEqual(cliBaseline[args[0]], got) {
			panic(fmt.Sprintf("CLI %s changed after migration: %v != %v", args[0], cliBaseline[args[0]], got))
		}
		if indexed && !cliTimedOut[args[0]] && cliBaselineJSON[args[0]] != payload {
			panic("CLI result fields changed after migration")
		}
		if indexed && cliTimedOut[args[0]] {
			seen := map[string]bool{}
			for _, id := range got {
				if !cliExpectedIDs[args[0]][id] {
					panic("indexed CLI returned an unexpected ID")
				}
				seen[id] = true
			}
			if len(seen) != len(cliExpectedIDs[args[0]]) {
				panic("indexed CLI omitted fixture members")
			}
			fmt.Printf("CLI %s indexed result IDs verified; pre-migration CLI JSON comparison unavailable after timeout\n", args[0])
		}
		fmt.Printf("CLI %s indexed=%v mean_ms=%.3f matches=%d cpu_ticks_per_call=%.3f\n", args[0], indexed, float64(time.Since(start).Microseconds())/1000/float64(reps), len(got), float64(cpuTicks()-cpuStart)/float64(reps))
	}
}

func seedRelations(db *sql.DB, tier string, n int) {
	start := time.Now()
	depTable, labelTable, commentTable, targetColumn := "dependencies", "labels", "comments", "depends_on_issue_id"
	if tier == "wisps" {
		depTable, labelTable, commentTable, targetColumn = "wisp_dependencies", "wisp_labels", "wisp_comments", "depends_on_wisp_id"
	}
	var deps, labels, comments strings.Builder
	depCount := 0
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("bench-%s-%08d", tier, i)
		fmt.Fprintf(&labels, "%s\tsample\n", id)
		if i%8 >= 2 {
			for edge := 0; edge < 2; edge++ {
				target := fmt.Sprintf("bench-%s-%08d", tier, i/8*8+edge)
				fmt.Fprintf(&deps, "%s\t%s\t%s\tblocks\n", depid.New(id, target), id, target)
				depCount++
			}
		}
		if i%10 == 0 {
			fields := []sql.NullString{{String: id, Valid: true}, {String: "Example", Valid: true}, {String: "Example comment", Valid: true}, {String: "2024-01-01 00:00:00", Valid: true}}
			fmt.Fprintf(&comments, "%s\t%s\tExample\tExample comment\t2024-01-01 00:00:00\n", rowid.New(commentTable, 0, rowid.Digest(fields)), id)
		}
	}
	load := func(table, columns, data string) {
		mysql.RegisterReaderHandler("membership-relations", func() io.Reader { return strings.NewReader(data) })
		defer mysql.DeregisterReaderHandler("membership-relations")
		exec(db, "LOAD DATA LOCAL INFILE 'Reader::membership-relations' INTO TABLE "+table+" FIELDS TERMINATED BY '\\t' ("+columns+")")
	}
	load(depTable, "id,issue_id,"+targetColumn+",type", deps.String())
	load(labelTable, "issue_id,label", labels.String())
	load(commentTable, "id,issue_id,author,text,created_at", comments.String())
	fmt.Printf("relations %s deps=%d labels=%d comments=%d ms=%.3f\n", tier, depCount, n, (n+9)/10, float64(time.Since(start).Microseconds())/1000)
}
