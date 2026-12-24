//go:build cgo && integration
// +build cgo,integration

package fixtures

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/steveyegge/beads/internal/storage/dolt"
	"github.com/steveyegge/beads/internal/testutil"
	"github.com/steveyegge/beads/internal/types"
)

// newFixtureStore opens a store on a database of its own, created on first
// open. dolt.New does not create a database it does not find unless
// CreateIfMissing is set, and a name of the default (or the one database the
// hermetic local server pre-creates) would be shared by every test here:
// TestXLargeDolt asserts an exact issue count, so tests must not meet in one
// database.
func newFixtureStore(t *testing.T) *dolt.DoltStore {
	t.Helper()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("Failed to generate a database name: %v", err)
	}
	// The testdb_ prefix is on the store's test-database firewall, which opens
	// it only on a server the operator marked as a dedicated test server.
	// RequireDoltContainer has just started or reached exactly that server.
	t.Setenv("BEADS_TEST_SERVER", "1")
	store, err := dolt.New(context.Background(), &dolt.Config{
		Path:            t.TempDir(),
		Database:        "testdb_" + hex.EncodeToString(buf),
		CreateIfMissing: true,
	})
	if err != nil {
		t.Fatalf("Failed to create storage: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestLargeDolt(t *testing.T) {
	testutil.RequireDoltContainer(t)
	store := newFixtureStore(t)

	ctx := context.Background()

	// Initialize database with prefix
	if err := store.SetConfig(ctx, "issue_prefix", "bd-"); err != nil {
		t.Fatalf("Failed to set issue_prefix: %v", err)
	}

	if err := LargeDolt(ctx, store); err != nil {
		t.Fatalf("LargeDolt failed: %v", err)
	}

	// Verify issue count
	allIssues, err := store.SearchIssues(ctx, "", types.IssueFilter{})
	if err != nil {
		t.Fatalf("Failed to search issues: %v", err)
	}

	if len(allIssues) != 10000 {
		t.Errorf("Expected 10000 issues, got %d", len(allIssues))
	}

	// Verify we have epics, features, and tasks
	var epics, features, tasks int
	for _, issue := range allIssues {
		switch issue.IssueType {
		case types.TypeEpic:
			epics++
		case types.TypeFeature:
			features++
		case types.TypeTask:
			tasks++
		}
	}

	if epics == 0 || features == 0 || tasks == 0 {
		t.Errorf("Missing issue types: epics=%d, features=%d, tasks=%d", epics, features, tasks)
	}

	t.Logf("Created %d epics, %d features, %d tasks", epics, features, tasks)
}

func TestXLargeDolt(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping XLarge test in short mode")
	}
	testutil.RequireDoltContainer(t)

	store := newFixtureStore(t)

	ctx := context.Background()

	// Initialize database with prefix
	if err := store.SetConfig(ctx, "issue_prefix", "bd-"); err != nil {
		t.Fatalf("Failed to set issue_prefix: %v", err)
	}

	if err := XLargeDolt(ctx, store); err != nil {
		t.Fatalf("XLargeDolt failed: %v", err)
	}

	// Verify issue count
	allIssues, err := store.SearchIssues(ctx, "", types.IssueFilter{})
	if err != nil {
		t.Fatalf("Failed to search issues: %v", err)
	}

	if len(allIssues) != 20000 {
		t.Errorf("Expected 20000 issues, got %d", len(allIssues))
	}
}

func TestLargeFromJSONL(t *testing.T) {
	if testing.Short() {
		t.Skip("Skipping JSONL test in short mode")
	}
	testutil.RequireDoltContainer(t)

	store := newFixtureStore(t)

	ctx := context.Background()

	// Initialize database with prefix
	if err := store.SetConfig(ctx, "issue_prefix", "bd-"); err != nil {
		t.Fatalf("Failed to set issue_prefix: %v", err)
	}

	tempDir := t.TempDir()

	if err := LargeFromJSONL(ctx, store, tempDir); err != nil {
		t.Fatalf("LargeFromJSONL failed: %v", err)
	}

	// Verify issue count
	allIssues, err := store.SearchIssues(ctx, "", types.IssueFilter{})
	if err != nil {
		t.Fatalf("Failed to search issues: %v", err)
	}

	if len(allIssues) != 10000 {
		t.Errorf("Expected 10000 issues, got %d", len(allIssues))
	}
}

// The issue mix smallFixtureConfig must produce: 10% epics, 30% features and
// the remaining 60% tasks of 400 issues.
const (
	smallFixtureEpics    = 40
	smallFixtureFeatures = 120
	smallFixtureTasks    = 240
)

// smallFixtureConfig is DefaultLargeConfig scaled down to a few hundred
// issues, with the same shape (epics, features under epics, tasks under
// features, cross-links, labels). The 10K and 20K datasets above take tens of
// minutes to write into a server, so CI runs these two tests (they exercise
// the same generators, the batch writes and the JSONL round trip) and leaves
// the large ones to be run by hand with `go test -run Large`.
func smallFixtureConfig() DataConfig {
	cfg := DefaultLargeConfig()
	cfg.TotalIssues = 400
	return cfg
}

func TestSmallDolt(t *testing.T) {
	testutil.RequireDoltContainer(t)
	store := newFixtureStore(t)
	ctx := context.Background()

	if err := store.SetConfig(ctx, "issue_prefix", "bd-"); err != nil {
		t.Fatalf("Failed to set issue_prefix: %v", err)
	}
	cfg := smallFixtureConfig()
	if err := generateIssuesWithConfig(ctx, store, cfg); err != nil {
		t.Fatalf("generateIssuesWithConfig failed: %v", err)
	}
	checkSmallFixtures(t, store, cfg)
}

func TestSmallFromJSONL(t *testing.T) {
	testutil.RequireDoltContainer(t)
	store := newFixtureStore(t)
	ctx := context.Background()

	if err := store.SetConfig(ctx, "issue_prefix", "bd-"); err != nil {
		t.Fatalf("Failed to set issue_prefix: %v", err)
	}
	cfg := smallFixtureConfig()
	if err := generateFromJSONL(ctx, store, t.TempDir(), cfg); err != nil {
		t.Fatalf("generateFromJSONL failed: %v", err)
	}
	checkSmallFixtures(t, store, cfg)
}

// checkSmallFixtures checks what the generators promise: the issue count, all
// three issue types, and the dependencies and labels written with the issues.
func checkSmallFixtures(t *testing.T, store *dolt.DoltStore, cfg DataConfig) {
	t.Helper()
	ctx := context.Background()

	allIssues, err := store.SearchIssues(ctx, "", types.IssueFilter{})
	if err != nil {
		t.Fatalf("Failed to search issues: %v", err)
	}
	if len(allIssues) != cfg.TotalIssues {
		t.Errorf("Expected %d issues, got %d", cfg.TotalIssues, len(allIssues))
	}

	var epics, features, tasks int
	ids := make([]string, 0, len(allIssues))
	for _, issue := range allIssues {
		ids = append(ids, issue.ID)
		switch issue.IssueType {
		case types.TypeEpic:
			epics++
		case types.TypeFeature:
			features++
		case types.TypeTask:
			tasks++
		}
	}
	// The mix is exact: the generator takes int(ratio * total) epics and
	// features and the rest as tasks, so 400 issues are 40, 120 and 240.
	if epics != smallFixtureEpics || features != smallFixtureFeatures || tasks != smallFixtureTasks {
		t.Errorf("Expected %d epics, %d features and %d tasks, got epics=%d, features=%d, tasks=%d",
			smallFixtureEpics, smallFixtureFeatures, smallFixtureTasks, epics, features, tasks)
	}

	deps, err := store.GetAllDependencyRecords(ctx)
	if err != nil {
		t.Fatalf("Failed to read dependencies: %v", err)
	}
	var parentChild, blocks int
	for _, issueDeps := range deps {
		for _, dep := range issueDeps {
			switch dep.Type {
			case types.DepParentChild:
				parentChild++
			case types.DepBlocks:
				blocks++
			}
		}
	}
	// Every feature and task has a parent; cross-links are the blocking edges.
	if parentChild != features+tasks {
		t.Errorf("Expected %d parent-child dependencies, got %d", features+tasks, parentChild)
	}
	if blocks == 0 {
		t.Errorf("Expected some blocking cross-links, got none")
	}

	labels, err := store.GetLabelsForIssues(ctx, ids)
	if err != nil {
		t.Fatalf("Failed to read labels: %v", err)
	}
	// Every feature and task gets at least one label and epics get none.
	if len(labels) != features+tasks {
		t.Errorf("Expected %d labelled issues (the features and tasks), got %d", features+tasks, len(labels))
	}
	t.Logf("%d epics, %d features, %d tasks, %d parent-child and %d blocking dependencies, %d labelled issues",
		epics, features, tasks, parentChild, blocks, len(labels))
}
