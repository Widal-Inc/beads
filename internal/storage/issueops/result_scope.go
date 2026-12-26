package issueops

import (
	"context"
	"fmt"

	"github.com/steveyegge/beads/internal/types"
)

// resultScope names the rows a search returned, as SQL: a statement that
// selects the id of every one of them as scope_id, and its arguments. It is the
// same FROM and WHERE the search itself ran, so it selects exactly the rows the
// search scanned.
//
// It exists for the relations read after a search (labels, dependency edges).
// Those are normally fetched by id, queryBatchSize ids at a time, because one
// statement over thousands of ids is slow on Dolt. That is the right shape for
// a page. For a search with no bound at all it is the wrong one: the listing
// of a few thousand rows made a dozen statements per relation, each a round
// trip, for a program that polls the whole table. When the search is the whole
// matching set, the relation can instead be read once, keyed on the search's
// own condition, and nothing is batched by id.
type resultScope struct {
	sql  string
	args []any
}

// wholeResultScoped reports whether a search that scanned rows rows, under the
// given effective limit, returned its entire matching set and is big enough
// for a single scoped read to beat batching by id.
//
// All three conditions matter:
//   - no limit of any kind (EffectiveSearchLimit is 0): with a page bound the
//     scope would read the relations of every row the bound dropped;
//   - no explicit id list: the caller already knows its ids, and the scope would
//     only repeat that list;
//   - more than one batch of rows: a small search stays exactly as it was, one
//     statement per relation.
func wholeResultScoped(filter types.IssueFilter, effectiveLimit, rows int) bool {
	return effectiveLimit == 0 && len(filter.IDs) == 0 && rows > queryBatchSize
}

// getLabelsForScope reads the labels of every row in scope with one statement.
// The order is the one the batched read gives: by issue, then label, so each
// issue's labels come out in the same order as before.
//
//nolint:gosec // G201: labelTable is "labels" or "wisp_labels" (hardcoded by callers); scope.sql is built from fixed table names and parameterized filters.
func getLabelsForScope(ctx context.Context, tx DBTX, labelTable string, scope *resultScope) (map[string][]string, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(
		`SELECT t.issue_id, t.label FROM %s t JOIN (%s) scope ON scope.scope_id = t.issue_id ORDER BY t.issue_id, t.label`,
		labelTable, scope.sql), scope.args...)
	if err != nil {
		return nil, fmt.Errorf("get labels for issues from %s: %w", labelTable, err)
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string][]string)
	for rows.Next() {
		var issueID, label string
		if err := rows.Scan(&issueID, &label); err != nil {
			return nil, fmt.Errorf("get labels for issues: scan: %w", err)
		}
		result[issueID] = append(result[issueID], label)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get labels for issues: rows: %w", err)
	}
	return result, nil
}

// getDependencyRecordsForScope is getLabelsForScope for dependency edges, with
// the batched read's columns and order.
//
//nolint:gosec // G201: depTable is "dependencies" or "wisp_dependencies" (hardcoded by callers); scope.sql is built from fixed table names and parameterized filters.
func getDependencyRecordsForScope(ctx context.Context, tx DBTX, depTable string, scope *resultScope) (map[string][]*types.Dependency, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(
		`SELECT d.issue_id, %s AS depends_on_id, d.type, d.created_at, d.created_by, d.metadata, d.thread_id
		 FROM %s d JOIN (%s) scope ON scope.scope_id = d.issue_id ORDER BY d.issue_id, depends_on_id, d.type, d.id`,
		depTargetExpr("d"), depTable, scope.sql), scope.args...)
	if err != nil {
		return nil, fmt.Errorf("get dependency records from %s: %w", depTable, err)
	}
	defer func() { _ = rows.Close() }()

	result := make(map[string][]*types.Dependency)
	for rows.Next() {
		dep, scanErr := scanDependencyRow(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("get dependency records: scan: %w", scanErr)
		}
		result[dep.IssueID] = append(result[dep.IssueID], dep)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get dependency records: rows: %w", err)
	}
	return result, nil
}
