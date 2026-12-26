package dolt

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// queryBatchSizeForTest is the number of ids the batched relation reads take at
// a time (issueops.queryBatchSize, unexported there).
const queryBatchSizeForTest = 200

// relationStatements counts the statements in a recording that read the
// labels table, and those that read the dependency table, to hydrate the rows
// of a search. Writes and the main search statement are not counted.
func relationStatements(statements []string) (labelReads, depReads int) {
	for _, q := range statements {
		lower := strings.Join(strings.Fields(strings.ToLower(q)), " ")
		switch {
		case strings.HasPrefix(lower, "select") && strings.Contains(lower, " from labels ") &&
			(strings.HasPrefix(lower, "select issue_id, label ") || strings.HasPrefix(lower, "select t.issue_id, t.label ")):
			labelReads++
		case strings.HasPrefix(lower, "select") && strings.Contains(lower, "created_by") &&
			strings.Contains(lower, "thread_id") && strings.Contains(lower, " from dependencies"):
			depReads++
		}
	}
	return labelReads, depReads
}

// TestWholeListingReadsLabelsAndEdgesInOneStatement: a search with no limit and
// no id list used to read the labels of its rows 200 ids at a time, one
// statement per batch, and its dependency edges the same way. A program that
// lists a whole database to see what changed paid a round trip per batch for
// each relation. The whole listing now reads each relation once, and the
// answer is the same: the same rows, the same labels in the same order, the
// same edges.
//
// The old way is still what a search with a limit does, so it is the control:
// the same listing under a limit larger than the table returns the same rows
// through the batched path.
func TestWholeListingReadsLabelsAndEdgesInOneStatement(t *testing.T) {
	skipIfNoDolt(t)
	ctx := context.Background()

	tmpDir, err := os.MkdirTemp("", "dolt-whole-listing-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	dbName := uniqueTestDBName(t)
	cfg := &Config{
		Path:            tmpDir,
		CommitterName:   "test",
		CommitterEmail:  "test@example.com",
		Database:        dbName,
		CreateIfMissing: true,
	}

	rec := recordStatements(t)
	store, err := New(ctx, cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer func() {
		_, _ = store.db.ExecContext(ctx, "DROP DATABASE IF EXISTS `"+dbName+"`")
		store.Close()
	}()
	if err := store.SetConfig(ctx, "issue_prefix", "test"); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}

	// More than one batch of rows (200), each with two labels added in an order
	// that is not alphabetical, so the order of the labels is a real check.
	const issueCount = 430
	issues := make([]*types.Issue, issueCount)
	for i := range issues {
		issues[i] = &types.Issue{
			Title:     fmt.Sprintf("listed %03d", i),
			Status:    types.StatusOpen,
			Priority:  2,
			IssueType: types.TypeTask,
			Labels:    []string{"zeta", "alpha", fmt.Sprintf("n%d", i%7)},
		}
	}
	if err := store.CreateIssues(ctx, issues, "tester"); err != nil {
		t.Fatalf("CreateIssues: %v", err)
	}
	for i := 1; i <= 5; i++ {
		dep := &types.Dependency{IssueID: issues[i].ID, DependsOnID: issues[0].ID, Type: types.DepBlocks}
		if err := store.AddDependency(ctx, dep, "tester"); err != nil {
			t.Fatalf("AddDependency: %v", err)
		}
	}

	filter := types.IssueFilter{IncludeDependencies: true}

	before := len(rec.snapshot())
	whole, err := store.SearchIssues(ctx, "", filter)
	if err != nil {
		t.Fatalf("whole listing: %v", err)
	}
	wholeLabels, wholeDeps := relationStatements(rec.snapshot()[before:])

	batchedFilter := filter
	batchedFilter.Limit = 100000
	before = len(rec.snapshot())
	batched, err := store.SearchIssues(ctx, "", batchedFilter)
	if err != nil {
		t.Fatalf("limited listing: %v", err)
	}
	batchedLabels, batchedDeps := relationStatements(rec.snapshot()[before:])

	if len(whole) != issueCount {
		t.Fatalf("whole listing returned %d rows, want %d", len(whole), issueCount)
	}
	t.Logf("whole listing: %d label reads, %d edge reads; batched control: %d label reads, %d edge reads",
		wholeLabels, wholeDeps, batchedLabels, batchedDeps)

	if wholeLabels != 1 {
		t.Errorf("whole listing read labels with %d statements, want 1", wholeLabels)
	}
	if wholeDeps != 1 {
		t.Errorf("whole listing read dependency edges with %d statements, want 1", wholeDeps)
	}
	// The control must really be the batched way, or the comparison proves
	// nothing about the rows.
	if want := (issueCount + queryBatchSizeForTest - 1) / queryBatchSizeForTest; batchedLabels != want {
		t.Errorf("limited listing read labels with %d statements, want %d (one per batch of %d)", batchedLabels, want, queryBatchSizeForTest)
	}

	if len(batched) != len(whole) {
		t.Fatalf("limited listing returned %d rows, whole listing %d", len(batched), len(whole))
	}
	for i := range whole {
		if whole[i].ID != batched[i].ID {
			t.Fatalf("row %d: whole listing has %s, limited listing %s", i, whole[i].ID, batched[i].ID)
		}
		if !reflect.DeepEqual(whole[i].Labels, batched[i].Labels) {
			t.Fatalf("%s: labels differ: whole %v, limited %v", whole[i].ID, whole[i].Labels, batched[i].Labels)
		}
		if !reflect.DeepEqual(whole[i].Dependencies, batched[i].Dependencies) {
			t.Fatalf("%s: dependency edges differ: whole %v, limited %v", whole[i].ID, whole[i].Dependencies, batched[i].Dependencies)
		}
	}
	if got := whole[0].Labels; len(got) != 3 {
		t.Errorf("first row has labels %v, want three", got)
	}
	edges := 0
	for _, issue := range whole {
		edges += len(issue.Dependencies)
	}
	if edges != 5 {
		t.Errorf("whole listing carries %d dependency edges, want 5", edges)
	}

	// The narrow listing that list-shaped callers use reads its labels the same
	// way, and returns the same labels as the batched read of the full rows.
	before = len(rec.snapshot())
	summaries, err := store.SearchIssueSummaries(ctx, "", types.IssueFilter{})
	if err != nil {
		t.Fatalf("whole summary listing: %v", err)
	}
	summaryLabels, _ := relationStatements(rec.snapshot()[before:])
	if summaryLabels != 1 {
		t.Errorf("whole summary listing read labels with %d statements, want 1", summaryLabels)
	}
	if len(summaries) != issueCount {
		t.Fatalf("whole summary listing returned %d rows, want %d", len(summaries), issueCount)
	}
	for i := range summaries {
		if summaries[i].ID != batched[i].ID {
			t.Fatalf("summary row %d: got %s, want %s", i, summaries[i].ID, batched[i].ID)
		}
		if !reflect.DeepEqual(summaries[i].Labels, batched[i].Labels) {
			t.Fatalf("%s: summary labels %v, full-row labels %v", summaries[i].ID, summaries[i].Labels, batched[i].Labels)
		}
	}

	// A small search stays as it was: one statement per relation, by id.
	small := types.IssueFilter{IncludeDependencies: true, IDs: []string{issues[0].ID, issues[1].ID}}
	before = len(rec.snapshot())
	if _, err := store.SearchIssues(ctx, "", small); err != nil {
		t.Fatalf("small search: %v", err)
	}
	for _, q := range rec.snapshot()[before:] {
		if strings.Contains(strings.ToLower(q), "scope_id") {
			t.Errorf("a search by id list used the whole-listing read: %s", strings.Join(strings.Fields(q), " "))
		}
	}
}
