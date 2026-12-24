// Package fixtures provides realistic test data generation for benchmarks and tests.
package fixtures

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"time"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/dolt"
	"github.com/steveyegge/beads/internal/types"
)

// labels used across all fixtures
var commonLabels = []string{
	"backend",
	"frontend",
	"urgent",
	"tech-debt",
	"documentation",
	"performance",
	"security",
	"ux",
	"api",
	"database",
}

// assignees used across all fixtures
var commonAssignees = []string{
	"alice",
	"bob",
	"charlie",
	"diana",
	"eve",
	"frank",
}

// epic titles for realistic data
var epicTitles = []string{
	"User Authentication System",
	"Payment Processing Integration",
	"Mobile App Redesign",
	"Performance Optimization",
	"API v2 Migration",
	"Search Functionality Enhancement",
	"Analytics Dashboard",
	"Multi-tenant Support",
	"Notification System",
	"Data Export Feature",
}

// feature titles (under epics)
var featureTitles = []string{
	"OAuth2 Integration",
	"Password Reset Flow",
	"Two-Factor Authentication",
	"Session Management",
	"API Endpoints",
	"Database Schema",
	"UI Components",
	"Background Jobs",
	"Error Handling",
	"Testing Infrastructure",
}

// task titles (under features)
var taskTitles = []string{
	"Implement login endpoint",
	"Add validation logic",
	"Write unit tests",
	"Update documentation",
	"Fix memory leak",
	"Optimize query performance",
	"Add error logging",
	"Refactor helper functions",
	"Update database migrations",
	"Configure deployment",
}

// Fixture size rationale:
// We only provide Large (10K) and XLarge (20K) fixtures because:
// - Performance characteristics only emerge at scale (10K+ issues)
// - Smaller fixtures don't provide meaningful optimization insights
// - Code weight matters; we avoid unused complexity
// - Target use case: repositories with thousands of issues

// DataConfig controls the distribution and characteristics of generated test data
type DataConfig struct {
	TotalIssues       int     // total number of issues to generate
	EpicRatio         float64 // percentage of issues that are epics (e.g., 0.1 for 10%)
	FeatureRatio      float64 // percentage of issues that are features (e.g., 0.3 for 30%)
	OpenRatio         float64 // percentage of issues that are open (e.g., 0.5 for 50%)
	CrossLinkRatio    float64 // percentage of tasks with cross-epic blocking dependencies (e.g., 0.2 for 20%)
	MaxEpicAgeDays    int     // maximum age in days for epics (e.g., 180)
	MaxFeatureAgeDays int     // maximum age in days for features (e.g., 150)
	MaxTaskAgeDays    int     // maximum age in days for tasks (e.g., 120)
	MaxClosedAgeDays  int     // maximum days since closure (e.g., 30)
	RandSeed          int64   // random seed for reproducibility
}

// DefaultLargeConfig returns configuration for 10K issue dataset
func DefaultLargeConfig() DataConfig {
	return DataConfig{
		TotalIssues:       10000,
		EpicRatio:         0.1,
		FeatureRatio:      0.3,
		OpenRatio:         0.5,
		CrossLinkRatio:    0.2,
		MaxEpicAgeDays:    180,
		MaxFeatureAgeDays: 150,
		MaxTaskAgeDays:    120,
		MaxClosedAgeDays:  30,
		RandSeed:          42,
	}
}

// DefaultXLargeConfig returns configuration for 20K issue dataset
func DefaultXLargeConfig() DataConfig {
	return DataConfig{
		TotalIssues:       20000,
		EpicRatio:         0.1,
		FeatureRatio:      0.3,
		OpenRatio:         0.5,
		CrossLinkRatio:    0.2,
		MaxEpicAgeDays:    180,
		MaxFeatureAgeDays: 150,
		MaxTaskAgeDays:    120,
		MaxClosedAgeDays:  30,
		RandSeed:          43,
	}
}

// LargeDolt creates a 10K issue database with realistic patterns
func LargeDolt(ctx context.Context, store *dolt.DoltStore) error {
	cfg := DefaultLargeConfig()
	return generateIssuesWithConfig(ctx, store, cfg)
}

// XLargeDolt creates a 20K issue database with realistic patterns
func XLargeDolt(ctx context.Context, store *dolt.DoltStore) error {
	cfg := DefaultXLargeConfig()
	return generateIssuesWithConfig(ctx, store, cfg)
}

// LargeFromJSONL creates a 10K issue database by exporting to JSONL and reimporting
func LargeFromJSONL(ctx context.Context, store *dolt.DoltStore, tempDir string) error {
	cfg := DefaultLargeConfig()
	cfg.RandSeed = 44 // different seed for JSONL path
	return generateFromJSONL(ctx, store, tempDir, cfg)
}

// generateIssuesWithConfig creates issues with realistic epic hierarchies and cross-links using provided configuration.
//
// The whole dataset is built in memory, with its IDs, labels and dependencies
// on the issues themselves, and written with batch creates. Creating each
// issue, dependency and label with a call of its own is one Dolt commit apiece,
// about four per issue, which takes hours for 10K issues and cannot run in a CI
// lane.
func generateIssuesWithConfig(ctx context.Context, store *dolt.DoltStore, cfg DataConfig) error {
	rng := rand.New(rand.NewSource(cfg.RandSeed)) // #nosec G404 -- deterministic math/rand used for repeatable fixture data

	// Calculate breakdown using configuration ratios
	numEpics := int(float64(cfg.TotalIssues) * cfg.EpicRatio)
	numFeatures := int(float64(cfg.TotalIssues) * cfg.FeatureRatio)
	numTasks := cfg.TotalIssues - numEpics - numFeatures

	allIssues := make([]*types.Issue, 0, cfg.TotalIssues)
	epicIssues := make([]*types.Issue, 0, numEpics)
	featureIssues := make([]*types.Issue, 0, numFeatures)
	taskIssues := make([]*types.Issue, 0, numTasks)

	newIssue := func(title, description string, issueType types.IssueType, maxAgeDays int, openRatio float64) *types.Issue {
		issue := &types.Issue{
			ID:          fmt.Sprintf("bd-fx%05d", len(allIssues)),
			Title:       title,
			Description: description,
			Status:      randomStatus(rng, openRatio),
			Priority:    randomPriority(rng),
			IssueType:   issueType,
			Assignee:    commonAssignees[rng.Intn(len(commonAssignees))],
			CreatedAt:   randomTime(rng, maxAgeDays),
			UpdatedAt:   time.Now(),
		}
		if issue.Status == types.StatusClosed {
			closedAt := randomTime(rng, cfg.MaxClosedAgeDays)
			issue.ClosedAt = &closedAt
		}
		allIssues = append(allIssues, issue)
		return issue
	}
	addParent := func(issue, parent *types.Issue) {
		issue.Dependencies = append(issue.Dependencies, &types.Dependency{
			IssueID:     issue.ID,
			DependsOnID: parent.ID,
			Type:        types.DepParentChild,
			CreatedAt:   time.Now(),
			CreatedBy:   "fixture",
		})
	}
	addLabels := func(issue *types.Issue, n int) {
		seen := make(map[string]bool, n)
		for j := 0; j < n; j++ {
			label := commonLabels[rng.Intn(len(commonLabels))]
			if !seen[label] {
				seen[label] = true
				issue.Labels = append(issue.Labels, label)
			}
		}
	}

	for i := 0; i < numEpics; i++ {
		epicIssues = append(epicIssues, newIssue(
			fmt.Sprintf("%s (Epic %d)", epicTitles[i%len(epicTitles)], i),
			fmt.Sprintf("Epic for %s", epicTitles[i%len(epicTitles)]),
			types.TypeEpic, cfg.MaxEpicAgeDays, cfg.OpenRatio))
	}

	// Features under epics
	for i := 0; i < numFeatures; i++ {
		parentEpic := epicIssues[i%len(epicIssues)]
		issue := newIssue(
			fmt.Sprintf("%s (Feature %d)", featureTitles[i%len(featureTitles)], i),
			fmt.Sprintf("Feature under %s", parentEpic.Title),
			types.TypeFeature, cfg.MaxFeatureAgeDays, cfg.OpenRatio)
		addParent(issue, parentEpic)
		addLabels(issue, rng.Intn(3)+1)
		featureIssues = append(featureIssues, issue)
	}

	// Tasks under features
	for i := 0; i < numTasks; i++ {
		parentFeature := featureIssues[i%len(featureIssues)]
		issue := newIssue(
			fmt.Sprintf("%s (Task %d)", taskTitles[i%len(taskTitles)], i),
			fmt.Sprintf("Task under %s", parentFeature.Title),
			types.TypeTask, cfg.MaxTaskAgeDays, cfg.OpenRatio)
		addParent(issue, parentFeature)
		addLabels(issue, rng.Intn(2)+1)
		taskIssues = append(taskIssues, issue)
	}

	// Add cross-links between tasks across epics using configured ratio. A link
	// is recorded on the later-created task and points at the earlier one, so
	// every target exists by the time its row is written and the links cannot
	// form a cycle.
	numCrossLinks := int(float64(numTasks) * cfg.CrossLinkRatio)
	for i := 0; i < numCrossLinks; i++ {
		a := rng.Intn(len(taskIssues))
		b := rng.Intn(len(taskIssues))
		if a == b {
			continue // avoid self-dependencies
		}
		if a < b {
			a, b = b, a
		}
		from, to := taskIssues[a], taskIssues[b]
		dup := false
		for _, d := range from.Dependencies {
			if d.DependsOnID == to.ID {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		from.Dependencies = append(from.Dependencies, &types.Dependency{
			IssueID:     from.ID,
			DependsOnID: to.ID,
			Type:        types.DepBlocks,
			CreatedAt:   time.Now(),
			CreatedBy:   "fixture",
		})
	}

	if err := createIssuesInBatches(ctx, store, allIssues); err != nil {
		return err
	}
	fmt.Printf("  Progress: 100%% (%d/%d issues created) - Complete!\n", cfg.TotalIssues, cfg.TotalIssues)
	return nil
}

// createIssuesInBatches writes issues, with their labels and dependencies, in
// one batch create per fixtureBatchSize issues. A dependency may point at an
// issue of the same batch or of an earlier one, so callers order issues with
// every target before its dependents.
func createIssuesInBatches(ctx context.Context, store *dolt.DoltStore, issues []*types.Issue) error {
	const fixtureBatchSize = 1000
	for start := 0; start < len(issues); start += fixtureBatchSize {
		end := start + fixtureBatchSize
		if end > len(issues) {
			end = len(issues)
		}
		if err := store.CreateIssuesWithFullOptions(ctx, issues[start:end], "fixture", storage.BatchCreateOptions{
			SkipPrefixValidation: true,
		}); err != nil {
			return fmt.Errorf("failed to create issues %d-%d: %w", start, end, err)
		}
		fmt.Printf("  Progress: %d%% (%d/%d issues created)\n", end*100/len(issues), end, len(issues))
	}
	return nil
}

// generateFromJSONL creates issues, exports to JSONL, clears DB, and reimports
func generateFromJSONL(ctx context.Context, store *dolt.DoltStore, tempDir string, cfg DataConfig) error {
	// First generate issues normally
	if err := generateIssuesWithConfig(ctx, store, cfg); err != nil {
		return fmt.Errorf("failed to generate issues: %w", err)
	}

	// Export to JSONL
	jsonlPath := filepath.Join(tempDir, "issues.jsonl")
	if err := exportToJSONL(ctx, store, jsonlPath); err != nil {
		return fmt.Errorf("failed to export to JSONL: %w", err)
	}

	// Clear all issues (we'll reimport them)
	allIssues, err := store.SearchIssues(ctx, "", types.IssueFilter{})
	if err != nil {
		return fmt.Errorf("failed to get all issues: %w", err)
	}

	ids := make([]string, 0, len(allIssues))
	for _, issue := range allIssues {
		ids = append(ids, issue.ID)
	}
	if _, err := store.DeleteIssues(ctx, ids, true, true, false); err != nil {
		return fmt.Errorf("failed to delete issues: %w", err)
	}

	// Import from JSONL
	if err := importFromJSONL(ctx, store, jsonlPath); err != nil {
		return fmt.Errorf("failed to import from JSONL: %w", err)
	}

	return nil
}

// exportToJSONL exports all issues to a JSONL file
func exportToJSONL(ctx context.Context, store *dolt.DoltStore, path string) error {
	// Get all issues
	allIssues, err := store.SearchIssues(ctx, "", types.IssueFilter{})
	if err != nil {
		return fmt.Errorf("failed to query issues: %w", err)
	}

	// Populate dependencies and labels for each issue
	allDeps, err := store.GetAllDependencyRecords(ctx)
	if err != nil {
		return fmt.Errorf("failed to get dependencies: %w", err)
	}

	for _, issue := range allIssues {
		issue.Dependencies = allDeps[issue.ID]

		labels, err := store.GetLabels(ctx, issue.ID)
		if err != nil {
			return fmt.Errorf("failed to get labels for %s: %w", issue.ID, err)
		}
		issue.Labels = labels
	}

	// Write to JSONL file
	// #nosec G304 -- fixture exports to deterministic file controlled by tests
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("failed to create JSONL file: %w", err)
	}
	defer f.Close()

	encoder := json.NewEncoder(f)
	for _, issue := range allIssues {
		if err := encoder.Encode(issue); err != nil {
			return fmt.Errorf("failed to encode issue: %w", err)
		}
	}

	return nil
}

// importFromJSONL imports issues from a JSONL file
func importFromJSONL(ctx context.Context, store *dolt.DoltStore, path string) error {
	// Read JSONL file
	// #nosec G304 -- fixture imports from deterministic file created earlier in test
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read JSONL file: %w", err)
	}

	// Parse issues
	var issues []*types.Issue
	lines := string(data)
	for i, line := range splitLines(lines) {
		if len(line) == 0 {
			continue
		}

		var issue types.Issue
		if err := json.Unmarshal([]byte(line), &issue); err != nil {
			return fmt.Errorf("failed to parse issue at line %d: %w", i+1, err)
		}

		issues = append(issues, &issue)
	}

	// Create every issue, with its dependencies and labels, in one batch: a
	// dependency may point at any issue of the batch, whatever its position in
	// the file.
	if err := store.CreateIssuesWithFullOptions(ctx, issues, "fixture", storage.BatchCreateOptions{
		SkipPrefixValidation: true,
	}); err != nil {
		return fmt.Errorf("failed to import issues: %w", err)
	}

	return nil
}

// splitLines splits a string by newlines
func splitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// randomStatus returns a random status with given open ratio
func randomStatus(rng *rand.Rand, openRatio float64) types.Status {
	r := rng.Float64()
	if r < openRatio {
		// Open statuses: open, in_progress, blocked
		statuses := []types.Status{types.StatusOpen, types.StatusInProgress, types.StatusBlocked}
		return statuses[rng.Intn(len(statuses))]
	}
	return types.StatusClosed
}

// randomPriority returns a random priority with realistic distribution
// P0: 5%, P1: 15%, P2: 50%, P3: 25%, P4: 5%
func randomPriority(rng *rand.Rand) int {
	r := rng.Intn(100)
	switch {
	case r < 5:
		return 0
	case r < 20:
		return 1
	case r < 70:
		return 2
	case r < 95:
		return 3
	default:
		return 4
	}
}

// randomTime returns a random time up to maxDaysAgo days in the past
func randomTime(rng *rand.Rand, maxDaysAgo int) time.Time {
	daysAgo := rng.Intn(maxDaysAgo)
	return time.Now().Add(-time.Duration(daysAgo) * 24 * time.Hour)
}
