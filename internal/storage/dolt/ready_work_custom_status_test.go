package dolt

import (
	"context"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

// customStatusStatements splits a recording into the statements that read the
// custom_statuses table on their own (the lookup of the active names, the
// settings read, or the probe that first asks whether any active status
// exists) and those that mention it anywhere else, such as a subquery inside a
// ready condition. A lookup is counted only when it is a statement of its own.
func customStatusStatements(statements []string) (lookups, inside int) {
	for _, q := range statements {
		lower := strings.Join(strings.Fields(strings.ToLower(q)), " ")
		if !strings.Contains(lower, "custom_statuses") {
			continue
		}
		if strings.HasPrefix(lower, "select name from custom_statuses where category = 'active'") {
			lookups++
			continue
		}
		if strings.HasPrefix(lower, "select name, category from custom_statuses") {
			continue
		}
		// The combined probe of a counted read asks only whether an active
		// status exists, before any lookup of the names.
		if strings.HasPrefix(lower, "select exists (") &&
			strings.Contains(lower, "exists (select name from custom_statuses where category = 'active')") {
			continue
		}
		inside++
	}
	return lookups, inside
}

// TestReadyWorkNamesTheActiveCustomStatuses: a ready read for status open used
// to put a subquery on custom_statuses inside an OR in its condition, which
// kept the server from using the index on the status: every item that is not
// blocked was read, closed ones too. The read now looks the active statuses up
// first, in its own transaction, and names them. The answer is the same: the
// items of an active custom status are ready and those of a frozen one are not.
func TestReadyWorkNamesTheActiveCustomStatuses(t *testing.T) {
	ctx := context.Background()
	store, rec := openReadyWholeStore(t, ctx)

	if err := store.SetConfig(ctx, "status.custom", "triaged:active,parked:frozen"); err != nil {
		t.Fatalf("SetConfig(status.custom): %v", err)
	}

	mk := func(title string, status types.Status) string {
		t.Helper()
		iss := &types.Issue{Title: title, Status: types.StatusOpen, Priority: 2, IssueType: types.TypeTask}
		if err := store.CreateIssue(ctx, iss, "tester"); err != nil {
			t.Fatalf("create %s: %v", title, err)
		}
		if status != types.StatusOpen {
			if err := store.UpdateIssue(ctx, iss.ID, map[string]interface{}{"status": string(status)}, "tester"); err != nil {
				t.Fatalf("move %s to %s: %v", title, status, err)
			}
		}
		return iss.ID
	}
	openID := mk("plain open", types.StatusOpen)
	activeID := mk("active custom", types.Status("triaged"))
	frozenID := mk("frozen custom", types.Status("parked"))

	check := func(label string, ids []string) {
		t.Helper()
		got := map[string]bool{}
		for _, id := range ids {
			got[id] = true
		}
		if !got[openID] || !got[activeID] {
			t.Errorf("%s: open and active-custom items must be ready, got %v", label, ids)
		}
		if got[frozenID] {
			t.Errorf("%s: the frozen-custom item must not be ready, got %v", label, ids)
		}
	}
	noSubquery := func(label string, before int) {
		t.Helper()
		lookups, inside := customStatusStatements(rec.snapshot()[before:])
		if lookups != 1 {
			t.Errorf("%s: %d lookups of the active statuses, want 1", label, lookups)
		}
		if inside != 0 {
			t.Errorf("%s: %d statements still read custom_statuses inside another statement", label, inside)
		}
	}

	for _, limit := range []int{0, 50} {
		filter := types.WorkFilter{Status: types.StatusOpen, Limit: limit}
		name := "no limit"
		if limit > 0 {
			name = "a limit"
		}

		before := len(rec.snapshot())
		issues, err := store.GetReadyWork(ctx, filter)
		if err != nil {
			t.Fatalf("GetReadyWork (%s): %v", name, err)
		}
		var ids []string
		for _, iss := range issues {
			ids = append(ids, iss.ID)
		}
		check("GetReadyWork, "+name, ids)
		noSubquery("GetReadyWork, "+name, before)

		before = len(rec.snapshot())
		counted, err := store.GetReadyWorkWithCounts(ctx, filter)
		if err != nil {
			t.Fatalf("GetReadyWorkWithCounts (%s): %v", name, err)
		}
		ids = nil
		for _, iss := range counted {
			ids = append(ids, iss.ID)
		}
		check("GetReadyWorkWithCounts, "+name, ids)
		noSubquery("GetReadyWorkWithCounts, "+name, before)
	}

	before := len(rec.snapshot())
	n, err := store.CountReadyWork(ctx, types.WorkFilter{Status: types.StatusOpen})
	if err != nil {
		t.Fatalf("CountReadyWork: %v", err)
	}
	if n != 2 {
		t.Errorf("CountReadyWork = %d, want 2 (open and active-custom)", n)
	}
	noSubquery("CountReadyWork", before)

	// A status added a moment ago counts at once: no cache between reads.
	if err := store.SetConfig(ctx, "status.custom", "triaged:active,parked:active"); err != nil {
		t.Fatalf("SetConfig(status.custom): %v", err)
	}
	n, err = store.CountReadyWork(ctx, types.WorkFilter{Status: types.StatusOpen})
	if err != nil {
		t.Fatalf("CountReadyWork after the change: %v", err)
	}
	if n != 3 {
		t.Errorf("CountReadyWork after parked became active = %d, want 3", n)
	}
	if err := store.SetConfig(ctx, "status.custom", "triaged:active,parked:frozen"); err != nil {
		t.Fatalf("SetConfig(status.custom): %v", err)
	}

	// A claim is a ready read with no limit: it takes the item of an active
	// custom status when nothing else is ready, and never the frozen one.
	if err := store.UpdateIssue(ctx, openID, map[string]interface{}{"status": "closed"}, "tester"); err != nil {
		t.Fatalf("close the plain open item: %v", err)
	}
	before = len(rec.snapshot())
	claimed, err := store.ClaimReadyIssue(ctx, types.WorkFilter{}, "agent-a")
	if err != nil {
		t.Fatalf("ClaimReadyIssue: %v", err)
	}
	if claimed == nil || claimed.ID != activeID {
		t.Fatalf("ClaimReadyIssue = %+v, want the active-custom item %s", claimed, activeID)
	}
	noSubquery("ClaimReadyIssue", before)
	again, err := store.ClaimReadyIssue(ctx, types.WorkFilter{}, "agent-a")
	if err != nil {
		t.Fatalf("second ClaimReadyIssue: %v", err)
	}
	if again != nil {
		t.Errorf("second ClaimReadyIssue = %s, want nothing: the frozen item is not ready", again.ID)
	}
}
