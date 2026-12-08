package sqlbuild

import (
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

func TestParentFilterIndexedTargetsAndBindings(t *testing.T) {
	t.Parallel()
	for _, tables := range []FilterTables{IssuesFilterTables, WispsFilterTables} {
		t.Run(tables.Main, func(t *testing.T) {
			parent := "parent'_%"
			clauses, args, err := BuildIssueFilterClauses("", types.IssueFilter{ParentID: &parent}, tables)
			if err != nil {
				t.Fatal(err)
			}
			q := strings.Join(clauses, " AND ")
			if strings.Contains(q, "COALESCE") || strings.Contains(q, parent) {
				t.Fatalf("parent lookup must seek typed targets and bind values: %s", q)
			}
			for _, target := range []string{
				"depends_on_issue_id = ?",
				"depends_on_wisp_id = ? AND depends_on_issue_id IS NULL",
				"depends_on_external = ? AND depends_on_issue_id IS NULL AND depends_on_wisp_id IS NULL",
			} {
				if !strings.Contains(q, "SELECT issue_id FROM "+tables.Dependencies+" WHERE type = 'parent-child' AND "+target) {
					t.Errorf("missing indexed lookup preserving target precedence: %s", target)
				}
			}
			if !strings.Contains(q, "id LIKE CONCAT(?, '.%') AND id NOT IN (SELECT issue_id FROM "+tables.Dependencies+" WHERE type = 'parent-child')") {
				t.Errorf("dotted fallback changed: %s", q)
			}
			if !reflect.DeepEqual(args, []any{parent, parent, parent, parent}) || strings.Count(q, "?") != len(args) {
				t.Fatalf("misbound parent: %v; %s", args, q)
			}
		})
	}
}
