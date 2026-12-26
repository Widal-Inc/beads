package dolt

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// readyStatements counts, in a recording of one ready read, the statements that
// load the rows of the ready issues, those that load their labels, and those
// that ask which ids are in wisps too.
func readyStatements(statements []string) (rowReads, labelReads, wispIDReads int) {
	for _, q := range statements {
		lower := strings.Join(strings.Fields(strings.ToLower(q)), " ")
		switch {
		case strings.HasPrefix(lower, "select") && strings.Contains(lower, " from issues left join leases"):
			rowReads++
		case strings.HasPrefix(lower, "select issue_id, label from labels "),
			strings.HasPrefix(lower, "select t.issue_id, t.label from labels t "):
			labelReads++
		case strings.HasPrefix(lower, "select id from wisps where id in"),
			strings.HasPrefix(lower, "select w.id from wisps w join issues i"):
			wispIDReads++
		}
	}
	return rowReads, labelReads, wispIDReads
}

func openReadyWholeStore(t *testing.T, ctx context.Context) (*DoltStore, *statementRecorder) {
	t.Helper()
	skipIfNoDolt(t)

	tmpDir, err := os.MkdirTemp("", "dolt-ready-whole-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	dbName := uniqueTestDBName(t)
	rec := recordStatements(t)
	store, err := New(ctx, &Config{
		Path:            tmpDir,
		CommitterName:   "test",
		CommitterEmail:  "test@example.com",
		Database:        dbName,
		CreateIfMissing: true,
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.db.ExecContext(ctx, "DROP DATABASE IF EXISTS `"+dbName+"`")
		store.Close()
	})
	if err := store.SetConfig(ctx, "issue_prefix", "test"); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	return store, rec
}

// seedReadyList creates count open issues with labels added in an order that is
// not alphabetical (and some with none), spread over four priorities, so that
// both the order of the rows and the order of the labels are real checks.
func seedReadyList(t *testing.T, ctx context.Context, store *DoltStore, count int) []*types.Issue {
	t.Helper()
	issues := make([]*types.Issue, count)
	for i := range issues {
		issues[i] = &types.Issue{
			Title:     fmt.Sprintf("ready %03d", i),
			Status:    types.StatusOpen,
			Priority:  i % 4,
			IssueType: types.TypeTask,
		}
		if i%10 != 0 {
			issues[i].Labels = []string{"zeta", "alpha", fmt.Sprintf("n%d", i%7)}
		}
	}
	if err := store.CreateIssues(ctx, issues, "tester"); err != nil {
		t.Fatalf("CreateIssues: %v", err)
	}
	return issues
}

func sameReadyAnswer(t *testing.T, label string, got, want []*types.Issue) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d rows, want %d", label, len(got), len(want))
	}
	for i := range want {
		if got[i].ID != want[i].ID {
			t.Fatalf("%s: row %d is %s, want %s", label, i, got[i].ID, want[i].ID)
		}
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("%s: %s differs:\n got  %+v\n want %+v", label, got[i].ID, got[i], want[i])
		}
	}
}

// TestReadyWorkWithoutLimitReadsRowsAndLabelsOnce: a ready read with no limit
// used to ask for the ids of the ready issues, then load them 200 at a time:
// per batch one check against wisps, one statement for the rows and one for the
// labels. A program that polls the whole ready list paid for every batch on
// every look. The rows and the labels are now one statement each, keyed on the
// ready condition, and the answer is the same: the same rows in the same order
// with the same labels in the same order.
//
// The same read under a limit larger than the list still takes the batched way,
// so it is the control.
func TestReadyWorkWithoutLimitReadsRowsAndLabelsOnce(t *testing.T) {
	ctx := context.Background()
	store, rec := openReadyWholeStore(t, ctx)

	const count = 530 // three batches
	seedReadyList(t, ctx, store, count)

	for _, policy := range []types.SortPolicy{types.SortPolicyPriority, types.SortPolicyOldest} {
		t.Run(string(policy), func(t *testing.T) {
			filter := types.WorkFilter{SortPolicy: policy}

			before := len(rec.snapshot())
			whole, err := store.GetReadyWork(ctx, filter)
			if err != nil {
				t.Fatalf("ready read without a limit: %v", err)
			}
			wholeRows, wholeLabels, wholeWisp := readyStatements(rec.snapshot()[before:])

			limited := filter
			limited.Limit = 100000
			before = len(rec.snapshot())
			batched, err := store.GetReadyWork(ctx, limited)
			if err != nil {
				t.Fatalf("ready read under a limit: %v", err)
			}
			batchedRows, batchedLabels, _ := readyStatements(rec.snapshot()[before:])

			if len(whole) != count {
				t.Fatalf("ready read returned %d rows, want %d", len(whole), count)
			}
			t.Logf("without a limit: %d row reads, %d label reads, %d wisp-id reads; control under a limit: %d row reads, %d label reads",
				wholeRows, wholeLabels, wholeWisp, batchedRows, batchedLabels)

			if wholeRows != 1 {
				t.Errorf("rows were read with %d statements, want 1", wholeRows)
			}
			if wholeLabels != 1 {
				t.Errorf("labels were read with %d statements, want 1", wholeLabels)
			}
			if wholeWisp > 1 {
				t.Errorf("the ids that are in wisps too were asked with %d statements, want at most 1", wholeWisp)
			}
			// The control must really be the batched way, or the comparison
			// proves nothing.
			if want := (count + queryBatchSizeForTest - 1) / queryBatchSizeForTest; batchedRows != want || batchedLabels != want {
				t.Errorf("the read under a limit used %d row and %d label statements, want %d of each (one per batch of %d)",
					batchedRows, batchedLabels, want, queryBatchSizeForTest)
			}

			sameReadyAnswer(t, "without a limit against under a limit", whole, batched)
			unlabeled, labeled := 0, 0
			for _, issue := range whole {
				if len(issue.Labels) == 0 {
					unlabeled++
					if issue.Labels != nil {
						t.Fatalf("%s has no labels but Labels is %#v, want nil", issue.ID, issue.Labels)
					}
				} else {
					labeled++
					if !sort.StringsAreSorted(issue.Labels) {
						t.Fatalf("%s: labels %v are not in label order", issue.ID, issue.Labels)
					}
				}
			}
			if unlabeled == 0 || labeled == 0 {
				t.Fatalf("fixture has %d labeled and %d unlabeled rows, want both", labeled, unlabeled)
			}
		})
	}

	// A small ready read stays as it was: one statement per batch, no scope.
	t.Run("small", func(t *testing.T) {
		filter := types.WorkFilter{Labels: []string{"n3"}}
		before := len(rec.snapshot())
		small, err := store.GetReadyWork(ctx, filter)
		if err != nil {
			t.Fatalf("small ready read: %v", err)
		}
		if len(small) == 0 || len(small) > queryBatchSizeForTest {
			t.Fatalf("small ready read returned %d rows, want between 1 and %d", len(small), queryBatchSizeForTest)
		}
		rows, labels, _ := readyStatements(rec.snapshot()[before:])
		if rows != 1 || labels != 1 {
			t.Errorf("small ready read used %d row and %d label statements, want 1 of each", rows, labels)
		}
		for _, q := range rec.snapshot()[before:] {
			if strings.Contains(strings.ToLower(q), "scope_id") || strings.Contains(strings.ToLower(q), "select w.id from wisps") {
				t.Errorf("a small ready read used the whole read: %s", strings.Join(strings.Fields(q), " "))
			}
		}
	})
}

// TestReadyWorkWithoutLimitKeepsTheWispRowOfAnIDInBothTables: one id can sit in
// issues and in wisps (be-iabdi). The batched read sends every such id to
// wisps, so it comes back with the wisps row and the wisp_labels, whether or
// not the wisps row is ready itself. A statement over issues alone would hand
// back the other row; the read without a limit must not.
func TestReadyWorkWithoutLimitKeepsTheWispRowOfAnIDInBothTables(t *testing.T) {
	ctx := context.Background()
	store, _ := openReadyWholeStore(t, ctx)

	seedReadyList(t, ctx, store, 430)

	// Both ids are ready in issues, with an issues label. Their wisps copies
	// carry another title and another label; one copy is ready, the other is
	// closed.
	for _, c := range []struct{ id, wispStatus string }{
		{"test-dual-ready", "open"},
		{"test-dual-closed", "closed"},
	} {
		if err := store.CreateIssue(ctx, &types.Issue{
			ID: c.id, Title: "issues copy of " + c.id, Status: types.StatusOpen,
			Priority: 0, IssueType: types.TypeTask, Labels: []string{"from-issues"},
		}, "tester"); err != nil {
			t.Fatalf("create %s: %v", c.id, err)
		}
		if _, err := store.db.ExecContext(ctx,
			"INSERT INTO wisps (id, title, description, design, acceptance_criteria, notes, status, priority, issue_type) VALUES (?, ?, '', '', '', '', ?, 0, 'task')",
			c.id, "wisps copy of "+c.id, c.wispStatus); err != nil {
			t.Fatalf("insert wisps copy of %s: %v", c.id, err)
		}
		if _, err := store.db.ExecContext(ctx,
			"INSERT INTO wisp_labels (issue_id, label) VALUES (?, 'from-wisps-b'), (?, 'from-wisps-a')", c.id, c.id); err != nil {
			t.Fatalf("insert wisp labels of %s: %v", c.id, err)
		}
	}

	for _, policy := range []types.SortPolicy{types.SortPolicyPriority, types.SortPolicyOldest} {
		filter := types.WorkFilter{SortPolicy: policy}
		whole, err := store.GetReadyWork(ctx, filter)
		if err != nil {
			t.Fatalf("ready read without a limit: %v", err)
		}
		limited := filter
		limited.Limit = 100000
		batched, err := store.GetReadyWork(ctx, limited)
		if err != nil {
			t.Fatalf("ready read under a limit: %v", err)
		}
		sameReadyAnswer(t, string(policy)+": without a limit against under a limit", whole, batched)

		for _, id := range []string{"test-dual-ready", "test-dual-closed"} {
			found := 0
			for _, issue := range whole {
				if issue.ID != id {
					continue
				}
				found++
				if want := "wisps copy of " + id; issue.Title != want {
					t.Errorf("%s: title %q, want %q (the wisps row)", id, issue.Title, want)
				}
				if want := []string{"from-wisps-a", "from-wisps-b"}; !reflect.DeepEqual(issue.Labels, want) {
					t.Errorf("%s: labels %v, want %v (wisp_labels, in label order)", id, issue.Labels, want)
				}
			}
			if found != 1 {
				t.Errorf("%s came back %d times, want once", id, found)
			}
		}
	}
}

// TestReadyWorkWithoutLimitKeepsAnItemWithAStaleBlockedFlag: the ready
// condition also names the ids whose blocked flag is out of date (a flag set
// with no edge behind it), and those ids come as further arguments of the
// condition. The statement for the rows and the statement for the labels both
// repeat the whole condition, so both need all of its arguments: with one
// flagged item in a list of more than two batches, the read without a limit
// must return the same rows and labels as the read under a limit.
func TestReadyWorkWithoutLimitKeepsAnItemWithAStaleBlockedFlag(t *testing.T) {
	ctx := context.Background()
	store, _ := openReadyWholeStore(t, ctx)

	issues := seedReadyList(t, ctx, store, 530)
	flagged := issues[7].ID // labeled: i%10 != 0
	if _, err := store.db.ExecContext(ctx, "UPDATE issues SET is_blocked = 1 WHERE id = ?", flagged); err != nil {
		t.Fatalf("flag %s as blocked with no edge behind it: %v", flagged, err)
	}

	for _, policy := range []types.SortPolicy{types.SortPolicyPriority, types.SortPolicyOldest} {
		filter := types.WorkFilter{SortPolicy: policy}
		whole, err := store.GetReadyWork(ctx, filter)
		if err != nil {
			t.Fatalf("ready read without a limit: %v", err)
		}
		limited := filter
		limited.Limit = 100000
		batched, err := store.GetReadyWork(ctx, limited)
		if err != nil {
			t.Fatalf("ready read under a limit: %v", err)
		}
		sameReadyAnswer(t, string(policy)+": without a limit against under a limit", whole, batched)

		found := false
		for _, issue := range whole {
			if issue.ID == flagged {
				found = true
				if len(issue.Labels) == 0 {
					t.Errorf("%s came back with no labels", flagged)
				}
			}
		}
		if !found {
			t.Errorf("%s (a stale blocked flag, no edge) is missing from a list of %d", flagged, len(whole))
		}
		if len(whole) != len(issues) {
			t.Errorf("ready read returned %d rows, want %d", len(whole), len(issues))
		}
	}
}
