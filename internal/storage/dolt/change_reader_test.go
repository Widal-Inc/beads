package dolt

import (
	"context"
	"os"
	"testing"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/types"
)

// newPrivateStore opens a store on a database of its own. The table hashes are
// a property of the whole database, so a test of them cannot share one with
// tests that write in parallel.
func newPrivateStore(t *testing.T) *DoltStore {
	t.Helper()
	skipIfNoDolt(t)
	ctx := context.Background()

	tmpDir, err := os.MkdirTemp("", "dolt-change-reader-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	dbName := uniqueTestDBName(t)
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
		_, _ = store.db.ExecContext(context.Background(), "DROP DATABASE IF EXISTS `"+dbName+"`")
		_ = store.Close()
	})
	if err := store.SetConfig(ctx, "issue_prefix", "test"); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	return store
}

func readHashes(t *testing.T, store *DoltStore) storage.TableHashes {
	t.Helper()
	var got storage.TableHashes
	err := store.ReadChanges(context.Background(), func(tx storage.ChangeTx) error {
		var err error
		got, err = tx.TableHashes(context.Background())
		return err
	})
	if err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	return got
}

// TestReadChangesHashesMoveWithTheirOwnTable: a program that polls the
// database asks whether the issues, dependencies or labels changed by their
// table hashes, which are far cheaper than listing the tables. The hash of a
// table must move when that table has an uncommitted change, and only then.
func TestReadChangesHashesMoveWithTheirOwnTable(t *testing.T) {
	store := newPrivateStore(t)
	ctx := context.Background()

	mk := func(title string) *types.Issue {
		iss := &types.Issue{Title: title, Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask}
		if err := store.CreateIssue(ctx, iss, "tester"); err != nil {
			t.Fatalf("create %q: %v", title, err)
		}
		return iss
	}
	a, b := mk("a"), mk("b")
	if err := store.AddDependency(ctx, &types.Dependency{IssueID: a.ID, DependsOnID: b.ID, Type: types.DepBlocks}, "tester"); err != nil {
		t.Fatalf("AddDependency: %v", err)
	}
	if err := store.AddLabel(ctx, a.ID, "first", "tester"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}

	base := readHashes(t, store)
	if again := readHashes(t, store); again != base {
		t.Fatalf("hashes changed with no write: %+v then %+v", base, again)
	}
	for name, h := range map[string]string{"issues": base.Issues, "dependencies": base.Dependencies, "labels": base.Labels} {
		if h == "" {
			t.Fatalf("hash of %s is empty", name)
		}
	}

	// Each change below is raw SQL, so it stays uncommitted in the working set:
	// the hash has to see the working set, not only commits.
	tests := []struct {
		name string
		stmt string
		args []any
	}{
		{
			name: "issues",
			stmt: "UPDATE issues SET title = 'renamed' WHERE id = ?",
			args: []any{a.ID},
		},
		{
			name: "labels",
			stmt: "INSERT INTO labels (issue_id, label) VALUES (?, 'second')",
			args: []any{a.ID},
		},
		{
			name: "dependencies",
			stmt: "UPDATE dependencies SET created_by = 'someone-else' WHERE issue_id = ?",
			args: []any{a.ID},
		},
	}
	for _, tc := range tests {
		before := readHashes(t, store)
		if _, err := store.db.ExecContext(ctx, tc.stmt, tc.args...); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		after := readHashes(t, store)

		moved := map[string]bool{
			"issues":       before.Issues != after.Issues,
			"dependencies": before.Dependencies != after.Dependencies,
			"labels":       before.Labels != after.Labels,
		}
		for table, did := range moved {
			if want := table == tc.name; did != want {
				t.Errorf("after an uncommitted change to %s, hash of %s moved = %v, want %v", tc.name, table, did, want)
			}
		}
	}
}

// TestReadChangesWispsAreOutsideTheHashesAndInTheWispsRead: a write to the
// wisps tables alone moves none of the three hashes, so the program must read
// the wisps itself, and that read must return every row the wisps tables
// hold, no-history rows included, from the same transaction as the hashes.
func TestReadChangesWispsAreOutsideTheHashesAndInTheWispsRead(t *testing.T) {
	store := newPrivateStore(t)
	ctx := context.Background()

	durable := &types.Issue{Title: "durable", Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask}
	if err := store.CreateIssue(ctx, durable, "tester"); err != nil {
		t.Fatalf("create durable: %v", err)
	}
	before := readHashes(t, store)

	wisp := &types.Issue{Title: "wisp", Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask, Ephemeral: true}
	noHistory := &types.Issue{Title: "no history", Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask, NoHistory: true}
	for _, iss := range []*types.Issue{wisp, noHistory} {
		if err := store.CreateIssue(ctx, iss, "tester"); err != nil {
			t.Fatalf("create %q: %v", iss.Title, err)
		}
	}
	if err := store.AddLabel(ctx, wisp.ID, "wisp-label", "tester"); err != nil {
		t.Fatalf("label the wisp: %v", err)
	}

	var after storage.TableHashes
	var plane []*types.Issue
	err := store.ReadChanges(ctx, func(tx storage.ChangeTx) error {
		var err error
		if after, err = tx.TableHashes(ctx); err != nil {
			return err
		}
		plane, err = tx.SearchWispsPlane(ctx, "", types.IssueFilter{})
		return err
	})
	if err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}

	if after != before {
		t.Errorf("writes to the wisps tables alone moved the hashes: before %+v, after %+v", before, after)
	}

	got := map[string]*types.Issue{}
	for _, iss := range plane {
		got[iss.ID] = iss
	}
	if _, ok := got[durable.ID]; ok {
		t.Errorf("the wisps read returned the durable issue %s from the issues table", durable.ID)
	}
	for _, want := range []*types.Issue{wisp, noHistory} {
		if _, ok := got[want.ID]; !ok {
			t.Errorf("the wisps read is missing %q (%s); it holds %d rows", want.Title, want.ID, len(plane))
		}
	}
	if w := got[wisp.ID]; w != nil && (len(w.Labels) != 1 || w.Labels[0] != "wisp-label") {
		t.Errorf("the wisp's labels = %v, want [wisp-label]", w.Labels)
	}
}

// TestReadChangesIsReachableThroughTheInterface: the store satisfies the
// narrow surface the public package hands out.
func TestReadChangesIsReachableThroughTheInterface(t *testing.T) {
	store := newPrivateStore(t)
	var r storage.ChangeReader = store
	called := false
	if err := r.ReadChanges(context.Background(), func(storage.ChangeTx) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	if !called {
		t.Fatal("ReadChanges did not call fn")
	}
}
