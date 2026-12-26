package beads_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/steveyegge/beads"
	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/dolt"
)

// The direct connection has the change reader. The embedded store's assertion
// is in change_reader_cgo_test.go.
var _ beads.ChangeReader = (*dolt.DoltStore)(nil)

// stubReader is a store that has the change reader; the other stubs wrap it.
type stubReader struct {
	storage.DoltStorage
	calls int
}

func (s *stubReader) ReadChanges(ctx context.Context, fn func(beads.ChangeTx) error) error {
	s.calls++
	return fn(nil)
}

// decorator is what the gated open and the hook decorator look like to the
// caller: the engine interface embedded, the inner store behind Unwrap.
type decorator struct {
	storage.DoltStorage
	inner storage.DoltStorage
}

func (d *decorator) Unwrap() storage.DoltStorage { return d.inner }

func TestAsChangeReaderFollowsDecorators(t *testing.T) {
	inner := &stubReader{}
	var s beads.Storage = &decorator{inner: &decorator{inner: inner}}

	if _, ok := s.(beads.ChangeReader); ok {
		t.Fatal("the decorator itself must not carry ReadChanges, or this test proves nothing about the unwrap")
	}
	r, ok := beads.AsChangeReader(s)
	if !ok {
		t.Fatal("AsChangeReader did not find the reader behind two decorators")
	}
	if err := r.ReadChanges(context.Background(), func(beads.ChangeTx) error { return nil }); err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	if inner.calls != 1 {
		t.Fatalf("the inner store was called %d times, want 1", inner.calls)
	}
}

// A store without the reader (a served city, reached over the wire) answers
// ErrUnsupported instead of failing in some other way.
func TestReadChangesAnswersErrUnsupportedWhereThereIsNoReader(t *testing.T) {
	var s beads.Storage = &decorator{inner: &decorator{}}

	if r, ok := beads.AsChangeReader(s); ok || r != nil {
		t.Fatalf("AsChangeReader = (%v, %v), want (nil, false)", r, ok)
	}
	called := false
	err := beads.ReadChanges(context.Background(), s, func(beads.ChangeTx) error {
		called = true
		return nil
	})
	var unsupported *beads.ErrUnsupported
	if !errors.As(err, &unsupported) {
		t.Fatalf("ReadChanges error = %v, want *beads.ErrUnsupported", err)
	}
	if called {
		t.Fatal("fn ran although the store has no reader")
	}
}

// TestReadChangesThroughThePublicSurface does from outside the module what a
// program that polls the database does: both reads, in one transaction, through
// the exported names alone, against a real server.
func TestReadChangesThroughThePublicSurface(t *testing.T) {
	skipIfNoDoltServer(t)
	ctx := context.Background()

	store, err := beads.Open(ctx, filepath.Join(t.TempDir(), "cr-dolt"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	if err := store.SetConfig(ctx, "issue_prefix", "cr"); err != nil {
		t.Fatalf("SetConfig: %v", err)
	}
	if err := store.CreateIssue(ctx, &beads.Issue{ID: "cr-one", Title: "one", Status: beads.StatusOpen, Priority: 2, IssueType: beads.TypeTask}, "tester"); err != nil {
		t.Fatalf("CreateIssue: %v", err)
	}
	if err := store.CreateIssue(ctx, &beads.Issue{ID: "cr-wisp", Title: "wisp", Status: beads.StatusOpen, Priority: 2, IssueType: beads.TypeTask, NoHistory: true}, "tester"); err != nil {
		t.Fatalf("CreateIssue (no history): %v", err)
	}

	var hashes beads.TableHashes
	var wisps []*beads.Issue
	err = beads.ReadChanges(ctx, store, func(tx beads.ChangeTx) error {
		var err error
		if hashes, err = tx.TableHashes(ctx); err != nil {
			return err
		}
		wisps, err = tx.SearchWispsPlane(ctx, "", beads.IssueFilter{})
		return err
	})
	if err != nil {
		t.Fatalf("ReadChanges: %v", err)
	}
	if hashes.Issues == "" || hashes.Dependencies == "" || hashes.Labels == "" {
		t.Errorf("hashes = %+v, want all three set", hashes)
	}
	if len(wisps) != 1 || wisps[0].ID != "cr-wisp" {
		t.Errorf("wisps read = %v, want just the no-history row cr-wisp", wisps)
	}
}
