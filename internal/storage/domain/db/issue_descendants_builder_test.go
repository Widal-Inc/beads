package db

import (
	"reflect"
	"strings"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"

	"github.com/steveyegge/beads/internal/types"
)

func TestDescendantsIndexedBindings(t *testing.T) {
	t.Parallel()
	for _, wisps := range []bool{false, true} {
		issue := buildDescendantsPred("issues", "i", "issue_matches", []string{"status = ?"}, []any{"open"})
		wisp := buildDescendantsPred("wisps", "w", "wisp_matches", []string{"priority = ?"}, []any{2})
		q, args := buildDescendantsCTE("root'_%", wisps, issue, wisp)
		want := []any{"open"}
		n := 4
		if wisps {
			want = append(want, 2)
			n = 8
		}
		for range n {
			want = append(want, "root'_%")
		}
		if !reflect.DeepEqual(args, want) || strings.Count(q, "?") != len(args) {
			t.Fatalf("wisps=%v: %v != %v; %s", wisps, args, want, q)
		}
		if strings.Contains(q, "COALESCE") || !strings.Contains(q, "depends_on_external") {
			t.Fatalf("unexpected tree target: %s", q)
		}
		if !wisps && strings.Contains(q, "wisp_dependencies") {
			t.Fatal("issue-only walk depends on wisp tables")
		}
		members := 1
		if wisps {
			members = 2
		}
		if got := strings.Count(q, ".depends_on_issue_id IS NULL"); got != 4*members {
			t.Fatalf("wisps=%v: %d precedence guards", wisps, got)
		}
		if got := strings.Count(q, "JOIN_ORDER(p,"); got != 3*members {
			t.Fatalf("wisps=%v: %d recursive lookup hints", wisps, got)
		}
		if got := strings.Count(q, "WHERE p.via = 'e'"); got != members {
			t.Fatalf("wisps=%v: dotted expansion guard missing", wisps)
		}
		if got := strings.Count(q, "IN (SELECT id FROM issue_matches)"); got != 8 {
			t.Fatalf("issue per-level filter appears %d times", got)
		}
	}
}

func TestDescendantsWithoutWisps(t *testing.T) {
	for _, missing := range []string{"wisp_dependencies", "wisps", "empty"} {
		t.Run(missing, func(t *testing.T) {
			mock, repo := newMockRepo(t)
			deps := mock.ExpectQuery("SELECT 1 FROM wisp_dependencies")
			if missing == "wisp_dependencies" {
				deps.WillReturnError(missingTable(missing))
			} else {
				deps.WillReturnRows(sqlmock.NewRows([]string{"1"}))
				wisps := mock.ExpectQuery("SELECT 1 FROM wisps")
				if missing == "wisps" {
					wisps.WillReturnError(missingTable(missing))
				} else {
					wisps.WillReturnRows(sqlmock.NewRows([]string{"1"}))
				}
			}
			mock.ExpectQuery("WITH RECURSIVE").WithArgs("absent", "absent", "absent", "absent").
				WillReturnRows(sqlmock.NewRows([]string{"id", "src"}))
			got, err := repo.GetDescendants(t.Context(), "absent", types.IssueFilter{})
			if err != nil || len(got) != 0 {
				t.Fatalf("empty walk returned %v, %v", got, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
