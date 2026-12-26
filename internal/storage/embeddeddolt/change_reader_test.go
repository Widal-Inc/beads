//go:build cgo

package embeddeddolt_test

import (
	"testing"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/types"
)

// TestReadChangesEmbedded: the embedded store gives a program that polls the
// database the same two reads as the server store, from one transaction: the
// hashes of issues, dependencies and labels move with their own table and not
// with a write to the wisps tables, and the wisps read returns no-history rows.
func TestReadChangesEmbedded(t *testing.T) {
	skipUnlessEmbeddedDolt(t)

	te := newTestEnv(t, "rc")
	ctx := t.Context()

	mk := func(id string, mut func(*types.Issue)) {
		iss := &types.Issue{ID: id, Title: id, Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask}
		if mut != nil {
			mut(iss)
		}
		if err := te.store.CreateIssue(ctx, iss, "tester"); err != nil {
			t.Fatalf("create %s: %v", id, err)
		}
	}
	read := func() (storage.TableHashes, []*types.Issue) {
		var h storage.TableHashes
		var wisps []*types.Issue
		err := te.store.ReadChanges(ctx, func(tx storage.ChangeTx) error {
			var err error
			if h, err = tx.TableHashes(ctx); err != nil {
				return err
			}
			wisps, err = tx.SearchWispsPlane(ctx, "", types.IssueFilter{})
			return err
		})
		if err != nil {
			t.Fatalf("ReadChanges: %v", err)
		}
		return h, wisps
	}

	mk("rc-a", nil)
	mk("rc-b", nil)
	base, wisps := read()
	if len(wisps) != 0 {
		t.Fatalf("wisps read of a database with no wisps returned %d rows", len(wisps))
	}

	// A write to the wisps tables alone moves none of the hashes, and the
	// no-history row is in the wisps read.
	mk("rc-nh", func(i *types.Issue) { i.NoHistory = true })
	h, wisps := read()
	if h != base {
		t.Errorf("a no-history write moved the hashes: %+v -> %+v", base, h)
	}
	if len(wisps) != 1 || wisps[0].ID != "rc-nh" {
		t.Errorf("wisps read = %v, want just rc-nh", wisps)
	}

	// Each durable table moves its own hash and not the others.
	if err := te.store.AddLabel(ctx, "rc-a", "x", "tester"); err != nil {
		t.Fatalf("AddLabel: %v", err)
	}
	afterLabel, _ := read()
	if afterLabel.Labels == base.Labels || afterLabel.Issues != base.Issues || afterLabel.Dependencies != base.Dependencies {
		t.Errorf("a label write: %+v -> %+v, want only the labels hash to move", base, afterLabel)
	}
	if err := te.store.AddDependency(ctx, &types.Dependency{IssueID: "rc-a", DependsOnID: "rc-b", Type: types.DepBlocks}, "tester"); err != nil {
		t.Fatalf("AddDependency: %v", err)
	}
	afterDep, _ := read()
	if afterDep.Dependencies == afterLabel.Dependencies || afterDep.Labels != afterLabel.Labels {
		t.Errorf("a dependency write: %+v -> %+v, want the dependencies hash to move and the labels hash not", afterLabel, afterDep)
	}
}
