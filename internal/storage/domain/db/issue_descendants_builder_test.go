package db

import (
	"reflect"
	"strings"
	"testing"
)

func TestDescendantsIndexedBindings(t *testing.T) {
	t.Parallel()
	for _, wisps := range []bool{false, true} {
		issue := buildDescendantsPred("issues", "i", "issue_matches", []string{"status = ?"}, []any{"open"})
		wisp := buildDescendantsPred("wisps", "w", "wisp_matches", []string{"priority = ?"}, []any{2})
		q, args := buildDescendantsCTE("root'_%", wisps, issue, wisp)
		want := []any{"open"}
		n := 3
		if wisps {
			want = append(want, 2)
			n = 6
		}
		for range n {
			want = append(want, "root'_%")
		}
		if !reflect.DeepEqual(args, want) || strings.Count(q, "?") != len(args) {
			t.Fatalf("wisps=%v: %v != %v; %s", wisps, args, want, q)
		}
		if strings.Contains(q, "COALESCE") || strings.Contains(q, "depends_on_external") {
			t.Fatalf("unexpected tree target: %s", q)
		}
		members := 1
		if wisps {
			members = 2
		}
		if got := strings.Count(q, ".depends_on_issue_id IS NULL"); got != 2*members {
			t.Fatalf("wisps=%v: %d precedence guards", wisps, got)
		}
		if got := strings.Count(q, "WHERE p.via = 'e'"); got != members {
			t.Fatalf("wisps=%v: dotted expansion guard missing", wisps)
		}
		if got := strings.Count(q, "IN (SELECT id FROM issue_matches)"); got != 6 {
			t.Fatalf("issue per-level filter appears %d times", got)
		}
	}
}
