// parent-bench exercises the actual parent listing paths on a disposable server.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
	domaindb "github.com/steveyegge/beads/internal/storage/domain/db"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/storage/schema"
	"github.com/steveyegge/beads/internal/storage/sqlbuild"
	"github.com/steveyegge/beads/internal/types"
)

var ctx = context.Background()
var outputPrefix string

func must(e error) {
	if e != nil {
		panic(e)
	}
}
func run(db *sql.DB, q string, args ...any) { _, e := db.ExecContext(ctx, q, args...); must(e) }
func digest(v any) string {
	b, e := json.Marshal(v)
	must(e)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

type traced struct {
	*sql.DB
	plan bool
}

func (t traced) QueryContext(c context.Context, q string, args ...any) (*sql.Rows, error) {
	if t.plan && strings.HasPrefix(q, "WITH RECURSIVE") {
		explain(t.DB, q, args...)
	}
	return t.DB.QueryContext(c, q, args...)
}
func explain(db *sql.DB, q string, args ...any) {
	rows, e := db.QueryContext(ctx, "EXPLAIN FORMAT=TREE "+q, args...)
	must(e)
	defer rows.Close()
	for rows.Next() {
		var line string
		must(rows.Scan(&line))
		fmt.Println(line)
	}
	must(rows.Err())
}
func measure(name string, reps int, f func() any) {
	f() // warm up
	times := make([]float64, reps)
	var got any
	for i := range reps {
		start := time.Now()
		got = f()
		times[i] = float64(time.Since(start).Microseconds()) / 1000
	}
	slices.Sort(times)
	if outputPrefix != "" {
		body, e := json.Marshal(got)
		must(e)
		must(os.WriteFile(outputPrefix+"-"+strings.ReplaceAll(name, " ", "_")+".json", body, 0600))
	}
	fmt.Printf("%s median_ms=%.3f max_ms=%.3f sha256=%s\n", name, times[len(times)/2], times[len(times)-1], digest(got))
}
func main() {
	port := flag.Int("port", 0, "own disposable Dolt port, never 3307")
	edges := flag.Int("edges", 5000, "historical parent edges per tier; probed tree stays fixed")
	reps := flag.Int("reps", 3, "timed repetitions")
	skipTree := flag.Bool("skip-history-tree", false, "skip a previously censored history tree probe when repeating CLI parity")
	bd := flag.String("bd", "", "absolute canonical CLI path")
	flag.StringVar(&outputPrefix, "output", "", "optional snapshot prefix under .scratch/ for complete ordered output parity")
	flag.Parse()
	if outputPrefix != "" && (!strings.HasPrefix(outputPrefix, ".scratch/") || strings.Contains(outputPrefix, "..")) {
		panic("snapshot prefix must be under .scratch/")
	}
	if *port <= 1024 || *port == 3307 || *edges < 1000 || *reps < 1 {
		panic("use a disposable server, >=1000 edges, >=1 repetitions")
	}
	db, e := sql.Open("mysql", fmt.Sprintf("root@tcp(127.0.0.1:%d)/?parseTime=true&multiStatements=true", *port))
	must(e)
	defer db.Close()
	db.SetMaxOpenConns(1)
	var version string
	must(db.QueryRow("SELECT DOLT_VERSION()").Scan(&version))
	fmt.Printf("dolt=%s edges_per_tier=%d reps=%d\n", version, *edges, *reps)
	name := fmt.Sprintf("parent_bench_%d", time.Now().UnixNano())
	run(db, "CREATE DATABASE "+name)
	run(db, "USE "+name)
	defer run(db, "DROP DATABASE "+name)
	_, e = schema.MigrateUp(ctx, db)
	must(e)
	run(db, "SET foreign_key_checks=0")
	// A 120-node tree alternates tiers. Closed history is unrelated to the root.
	for _, tier := range []string{"issues", "wisps"} {
		run(db, "START TRANSACTION")
		for start := 0; start < *edges; start += 500 {
			if start%5000 == 0 {
				fmt.Printf("seed %s %d/%d\n", tier, start, *edges)
			}
			var values []string
			for n := start; n < min(start+500, *edges); n++ {
				values = append(values, fmt.Sprintf("('%s-h%06d','history','closed',2,'task','2024-01-01','2024-01-01','','','','')", tier, n))
			}
			run(db, "INSERT INTO "+tier+" (id,title,status,priority,issue_type,created_at,updated_at,description,design,acceptance_criteria,notes) VALUES "+strings.Join(values, ","))
			values = nil
			for n := start; n < min(start+500, *edges); n++ {
				values = append(values, fmt.Sprintf("(UUID(),'%s-h%06d','%s-h%06d','parent-child','fixture')", tier, n, tier, (n+1)%*edges))
			}
			dep := "dependencies"
			if tier == "wisps" {
				dep = "wisp_dependencies"
			}
			run(db, "INSERT INTO "+dep+" (id,issue_id,depends_on_issue_id,type,created_by) VALUES "+strings.Join(values, ","))
			if (start+500)%10000 == 0 {
				run(db, "COMMIT")
				run(db, "START TRANSACTION")
			}
		}
		run(db, "COMMIT")
	}
	for n := range 121 {
		tier := "issues"
		if n%2 == 1 {
			tier = "wisps"
		}
		id := fmt.Sprintf("tree-%03d", n)
		run(db, "INSERT INTO "+tier+" (id,title,status,priority,issue_type,created_at,updated_at,ephemeral,description,design,acceptance_criteria,notes) VALUES (?,?,'open',?,'task','2024-01-01','2024-01-01',?,'','','','')", id, "tree "+id, n%4, n%2)
		if n > 0 {
			parent := (n - 1) / 3
			dep := "dependencies"
			if tier == "wisps" {
				dep = "wisp_dependencies"
			}
			col := "depends_on_issue_id"
			if parent%2 == 1 {
				col = "depends_on_wisp_id"
			}
			run(db, "INSERT INTO "+dep+" (id,issue_id,"+col+",type,created_by) VALUES (UUID(),?,?,'parent-child','fixture')", id, fmt.Sprintf("tree-%03d", parent))
		}
	}
	for _, tier := range []string{"issues", "wisps"} {
		run(db, "INSERT INTO "+tier+" (id,title,status,priority,issue_type,created_at,updated_at,description,design,acceptance_criteria,notes) VALUES (?,'dotted','open',1,'task','2024-01-01','2024-01-01','','','','')", tier+"-unused")
		run(db, "ANALYZE TABLE "+tier)
	}
	for _, item := range []struct{ tier, id string }{
		{"issues", "tree-000.1"}, {"wisps", "tree-000.1"}, {"issues", "tree-000.1.2"},
		{"issues", "tree-001.1"}, {"wisps", "tree-dot-edge"}, {"issues", "tree-external"},
		{"issues", "tree-000.9"},
	} {
		run(db, "INSERT INTO "+item.tier+" (id,title,status,priority,issue_type,created_at,updated_at,description,design,acceptance_criteria,notes) VALUES (?,?,'open',1,'task','2024-01-01','2024-01-01','','','','')", item.id, item.tier+" "+item.id)
	}
	run(db, "INSERT INTO dependencies (id,issue_id,depends_on_external,type,created_by,created_at) VALUES (UUID(),'tree-external','tree-000','parent-child','fixture','2024-01-01')")
	run(db, "INSERT INTO dependencies (id,issue_id,depends_on_issue_id,type,created_by,created_at) VALUES (UUID(),'tree-000.9','issues-h000000','parent-child','fixture','2024-01-01')")
	run(db, "INSERT INTO wisp_dependencies (id,issue_id,depends_on_issue_id,type,created_by,created_at) VALUES (UUID(),'tree-dot-edge','tree-000.1','parent-child','fixture','2024-01-01')")
	run(db, "INSERT INTO dependencies (id,issue_id,depends_on_wisp_id,type,created_by,created_at) VALUES (UUID(),'tree-002','tree-003','parent-child','fixture','2024-01-01')")
	run(db, "ANALYZE TABLE dependencies,wisp_dependencies")
	run(db, "UPDATE dependencies SET id=MD5(CONCAT(issue_id,COALESCE(depends_on_issue_id,depends_on_wisp_id,depends_on_external))), created_at='2024-01-01'")
	run(db, "UPDATE wisp_dependencies SET id=MD5(CONCAT(issue_id,COALESCE(depends_on_issue_id,depends_on_wisp_id,depends_on_external))), created_at='2024-01-01'")
	fmt.Println("seed complete")
	root := "tree-000"
	for _, tables := range []sqlbuild.FilterTables{sqlbuild.IssuesFilterTables, sqlbuild.WispsFilterTables} {
		f := types.IssueFilter{ParentID: &root}
		clauses, args, e := sqlbuild.BuildIssueFilterClauses("", f, tables)
		must(e)
		//nolint:gosec // Table names are fixed tiers; clauses use bound parameters.
		q := "SELECT id FROM " + tables.Main + " WHERE " + strings.Join(clauses, " AND ") + " ORDER BY id"
		fmt.Println("PLAN", tables.Main)
		explain(db, q, args...)
		measure("filter-"+tables.Main, *reps, func() any {
			rows, e := db.Query(q, args...)
			must(e)
			defer rows.Close()
			ids := []string{}
			for rows.Next() {
				var id string
				must(rows.Scan(&id))
				ids = append(ids, id)
			}
			must(rows.Err())
			return ids
		})
	}
	for _, skip := range []bool{false, true} {
		f := types.IssueFilter{ParentID: &root, SkipWisps: skip, SortBy: "id", ExcludeTypes: []types.IssueType{"message"}}
		measure(fmt.Sprintf("classic-counts-skipWisps=%v", skip), *reps, func() any {
			tx, e := db.BeginTx(ctx, nil)
			must(e)
			defer tx.Rollback()
			got, e := issueops.SearchIssuesWithCountsInTx(ctx, tx, "", f)
			must(e)
			return got
		})
		measure(fmt.Sprintf("repository-counts-skipWisps=%v", skip), *reps, func() any {
			got, e := domaindb.NewIssueSQLRepository(db).SearchAcrossIssuesAndWispsWithCounts(ctx, "", f)
			must(e)
			return got.Items
		})
	}
	measure("wisp-plane", *reps, func() any {
		got, e := issueops.SearchWispsPlaneInTx(ctx, db, "", types.IssueFilter{ParentID: &root, SortBy: "id"})
		must(e)
		return got
	})
	if *edges >= 50000 && *skipTree {
		fmt.Println("recursive-tree NOT REPEATED: previously censored historical control")
	} else if *edges >= 50000 {
		// The historical control can be very expensive. Record a censored sample
		// explicitly instead of treating a deadline as a completed measurement.
		treeCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
		start := time.Now()
		tree, e := domaindb.NewIssueSQLRepository(traced{DB: db, plan: true}).GetDescendants(treeCtx, root, types.IssueFilter{})
		cancel()
		if e != nil {
			run(db, "USE "+name)
			run(db, "SET foreign_key_checks=0")
		}
		if e != nil {
			fmt.Printf("recursive-tree INCOMPLETE elapsed_ms=%.3f error=%v\n", float64(time.Since(start).Microseconds())/1000, e)
		} else {
			fmt.Printf("recursive-tree single_ms=%.3f rows=%d sorted_ids_sha256=%s\n", float64(time.Since(start).Microseconds())/1000, len(tree), treeDigest(tree))
		}
	} else {
		repo := domaindb.NewIssueSQLRepository(traced{DB: db, plan: true})
		tree, e := repo.GetDescendants(ctx, root, types.IssueFilter{})
		must(e)
		fmt.Printf("tree rows=%d sorted_ids_sha256=%s\n", len(tree), treeDigest(tree))
		measure("recursive-tree", 1, func() any {
			got, e := domaindb.NewIssueSQLRepository(db).GetDescendants(ctx, root, types.IssueFilter{})
			must(e)
			return treeDigest(got)
		})
	}
	// Historical rows may predate ck_dep_one_target. The first non-NULL target wins.
	run(db, "ALTER TABLE dependencies DROP CHECK ck_dep_one_target")
	run(db, "INSERT INTO dependencies (id,issue_id,depends_on_issue_id,depends_on_wisp_id,depends_on_external,type,created_by) VALUES (UUID(),'issues-unused','elsewhere',? ,?,'parent-child','fixture')", root, root)
	for _, parent := range []string{root, "elsewhere"} {
		got, e := issueops.SearchIssueIDsInTx(ctx, db, "", types.IssueFilter{ParentID: &parent, SkipWisps: true, SortBy: "id"})
		must(e)
		fmt.Printf("old-row parent=%s sha256=%s\n", parent, digest(got))
	}
	if *bd != "" {
		cli(*bd, name, *port, *reps)
	}
	if *edges < 50000 {
		for _, skip := range []bool{false, true} {
			open := types.StatusOpen
			filtered, e := domaindb.NewIssueSQLRepository(db).GetDescendants(ctx, root, types.IssueFilter{Status: &open, SkipWisps: skip})
			must(e)
			fmt.Printf("filtered-tree skipWisps=%v rows=%d sorted_ids_sha256=%s\n", skip, len(filtered), treeDigest(filtered))
		}
	}
	semanticChecks(db)
	if *edges < 50000 {
		// Cycle behavior needs only the small active graph, after every timing.
		run(db, "DELETE FROM dependencies WHERE issue_id LIKE 'issues-h%'")
		run(db, "DELETE FROM wisp_dependencies WHERE issue_id LIKE 'wisps-h%'")
		run(db, "DELETE FROM issues WHERE id LIKE 'issues-h%'")
		run(db, "DELETE FROM wisps WHERE id LIKE 'wisps-h%'")
		run(db, "SET cte_max_recursion_depth=8")
		run(db, "INSERT INTO dependencies (id,issue_id,depends_on_wisp_id,type,created_by) VALUES (UUID(),'tree-000','tree-001','parent-child','fixture')")
		cycleCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		_, cycleErr := domaindb.NewIssueSQLRepository(db).GetDescendants(cycleCtx, root, types.IssueFilter{})
		timedOut := cycleCtx.Err() != nil
		cancel()
		if timedOut {
			run(db, "USE "+name)
			run(db, "SET foreign_key_checks=0")
			fmt.Println("cycle INCOMPLETE:", cycleCtx.Err())
			return
		}
		if cycleErr == nil || !strings.Contains(cycleErr.Error(), "recursion") {
			panic(fmt.Sprintf("expected existing cycle refusal, got %v", cycleErr))
		}
		fmt.Println("PASS stored cycle retains recursive-limit error:", cycleErr)
		run(db, "SET cte_max_recursion_depth=1000")
	}
	fmt.Println("PASS; owned fixture dropped on exit")
}
func treeDigest(rows []*types.Issue) string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	slices.Sort(ids)
	return digest(ids)
}
func cli(binary, database string, port, reps int) {
	if !filepath.IsAbs(binary) {
		panic("--bd must be absolute")
	}
	dir, e := os.MkdirTemp(".scratch", "parent-cli-")
	must(e)
	abs, e := filepath.Abs(dir)
	must(e)
	beads := filepath.Join(abs, ".beads")
	must(os.MkdirAll(filepath.Join(beads, "dolt"), 0700))
	meta, e := json.Marshal(map[string]any{"database": "dolt", "backend": "dolt", "dolt_mode": "server", "dolt_server_host": "127.0.0.1", "dolt_server_user": "root", "dolt_database": database})
	must(e)
	must(os.WriteFile(filepath.Join(beads, "metadata.json"), meta, 0600))
	must(os.WriteFile(filepath.Join(beads, "dolt-server.port"), []byte(strconv.Itoa(port)), 0600))
	env := []string{}
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "BEADS_") && !strings.HasPrefix(v, "BD_") {
			env = append(env, v)
		}
	}
	env = append(env, "BEADS_DIR="+beads, "BD_DISABLE_METRICS=1", "DO_NOT_TRACK=1")
	for _, extra := range [][]string{{}, {"--all", "--include-ephemeral", "--limit", "0"}, {"--all", "--include-ephemeral", "--limit", "2", "--sort", "priority"}, {"--all", "--status", "open"}, {"--all", "--parent", "tree-001"}} {
		args := append([]string{"list", "--parent", "tree-000", "--json"}, extra...)
		measure("CLI "+strings.Join(extra, " "), reps, func() any {
			cmd := exec.Command(binary, args...)
			cmd.Dir, cmd.Env = abs, env
			out, e := cmd.Output()
			if e != nil {
				if x, ok := e.(*exec.ExitError); ok {
					panic(string(x.Stderr))
				}
				must(e)
			}
			var rows any
			must(json.Unmarshal(out, &rows))
			return rows
		})
	}
}

// Exhaustive old-row precedence and LIKE fallback parity against the former SQL.
func semanticChecks(db *sql.DB) {
	run(db, "CREATE TABLE parent_fixture (id VARCHAR(255) PRIMARY KEY)")
	run(db, "CREATE TABLE parent_fixture_deps (issue_id VARCHAR(255), depends_on_issue_id VARCHAR(255), depends_on_wisp_id VARCHAR(255), depends_on_external VARCHAR(255), type VARCHAR(32))")
	for n := range 64 {
		vals := []any{nil, nil, nil}
		for i := range 3 {
			switch (n >> (2 * i)) & 3 {
			case 1:
				vals[i] = "parent"
			case 2:
				vals[i] = "other"
			case 3:
				vals[i] = ""
			}
		}
		id := fmt.Sprintf("parent.%02d", n)
		run(db, "INSERT INTO parent_fixture VALUES (?)", id)
		run(db, "INSERT INTO parent_fixture_deps VALUES (?,?,?,?,'parent-child')", id, vals[0], vals[1], vals[2])
	}
	run(db, "INSERT INTO parent_fixture VALUES ('parent.orphan'),('parent.deep.orphan'),('parent.blocked'),('unrelated')")
	run(db, "INSERT INTO parent_fixture_deps VALUES ('parent.blocked','elsewhere',NULL,NULL,'blocks')")
	for _, parent := range []string{"parent", "other", "", "parent%", "parent_", "missing", "'"} {
		clauses, args, e := sqlbuild.BuildIssueFilterClauses("", types.IssueFilter{ParentID: &parent}, sqlbuild.FilterTables{Main: "parent_fixture", Dependencies: "parent_fixture_deps"})
		must(e)
		q := "SELECT id FROM parent_fixture WHERE " + strings.Join(clauses, " AND ") + " ORDER BY id"
		old := "SELECT id FROM parent_fixture WHERE (id IN (SELECT issue_id FROM parent_fixture_deps WHERE type='parent-child' AND COALESCE(depends_on_issue_id,depends_on_wisp_id,depends_on_external)=?) OR (id LIKE CONCAT(?, '.%') AND id NOT IN (SELECT issue_id FROM parent_fixture_deps WHERE type='parent-child'))) ORDER BY id"
		read := func(q string, args ...any) []string {
			rows, e := db.Query(q, args...)
			must(e)
			defer rows.Close()
			ids := []string{}
			for rows.Next() {
				var id string
				must(rows.Scan(&id))
				ids = append(ids, id)
			}
			must(rows.Err())
			return ids
		}
		got, want := read(q, args...), read(old, parent, parent)
		if !slices.Equal(got, want) {
			panic(fmt.Sprintf("parent %q parity: %v != %v", parent, got, want))
		}
	}
	fmt.Println("PASS 64 old-row target combinations x 7 parent values; dotted fallback and SQL binding parity")
}
