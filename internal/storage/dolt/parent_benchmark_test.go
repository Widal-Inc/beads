package dolt

import (
	"context"
	"fmt"
	"strings"
	"testing"

	domaindb "github.com/steveyegge/beads/internal/storage/domain/db"
	"github.com/steveyegge/beads/internal/types"
)

// BenchmarkParentListing keeps the selected tree fixed as unrelated edges grow.
// Only an explicitly selected disposable benchmark server may host the fixture.
func BenchmarkParentListing(b *testing.B) {
	port, skip, reason := benchDoltServerPort()
	if skip {
		b.Skip(reason)
	}
	if port == 3307 {
		b.Fatal("refusing shared production port")
	}
	for _, history := range []int{5000, 50000} {
		b.Run(fmt.Sprint(history), func(b *testing.B) {
			store, cleanup := setupBenchStore(b)
			defer cleanup()
			ctx := context.Background()
			for start := 0; start < history; start += 500 {
				var issues, deps []string
				for n := start; n < min(start+500, history); n++ {
					issues = append(issues, fmt.Sprintf("('bench-%d','sample','','','','','open',2,'task')", n))
					if n > 0 {
						parent := "bench-0"
						if n > 8 {
							parent = "bench-9"
						}
						deps = append(deps, fmt.Sprintf("(UUID(),'bench-%d','%s','parent-child','bench')", n, parent))
					}
				}
				if _, err := store.db.ExecContext(ctx, "INSERT INTO issues (id,title,description,design,acceptance_criteria,notes,status,priority,issue_type) VALUES "+strings.Join(issues, ",")); err != nil {
					b.Fatal(err)
				}
				if _, err := store.db.ExecContext(ctx, "INSERT INTO dependencies (id,issue_id,depends_on_issue_id,type,created_by) VALUES "+strings.Join(deps, ",")); err != nil {
					b.Fatal(err)
				}
			}
			if _, err := store.db.ExecContext(ctx, "ANALYZE TABLE dependencies"); err != nil {
				b.Fatal(err)
			}
			root := "bench-0"
			b.Run("JSON-list", func(b *testing.B) {
				for b.Loop() {
					if _, err := store.SearchIssuesWithCounts(ctx, "", types.IssueFilter{ParentID: &root, SkipWisps: true}); err != nil {
						b.Fatal(err)
					}
				}
			})
			b.Run("tree", func(b *testing.B) {
				repo := domaindb.NewIssueSQLRepository(store.db)
				for b.Loop() {
					if _, err := repo.GetDescendants(ctx, root, types.IssueFilter{SkipWisps: true}); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
