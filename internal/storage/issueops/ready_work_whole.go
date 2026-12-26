package issueops

import (
	"context"
	"fmt"

	"github.com/steveyegge/beads/internal/storage/sqlbuild"
	"github.com/steveyegge/beads/internal/types"
)

// readyWorkWholeRead reports whether a ready read should load its rows and
// labels from its own condition instead of by id, 200 at a time.
//
// Both conditions matter:
//   - no limit of any kind (limitSQL is empty, so EffectiveSearchLimit was 0):
//     with a limit the condition would read the rows and labels of everything
//     the limit dropped, and a page is exactly what the batched read is for;
//   - more than one batch of ids: a small read stays as it was.
func readyWorkWholeRead(preds *readyWorkPredicates, idCount int) bool {
	return preds.limitSQL == "" && idCount > queryBatchSize
}

// getReadyIssuesWholeInTx is GetIssuesByIDsInTx for the ids of a whole ready
// list. A program that polls the ready list without a limit used to pay, per
// 200 ids, one check against wisps, one statement for the rows and one for the
// labels. Here it pays one statement for the rows and one for the labels, each
// keyed on the ready condition itself, plus one for the ids that exist in
// wisps too.
//
// The answer is the one GetIssuesByIDsInTx gives, in the order of ids:
//   - an id that is in both issues and wisps comes back with its wisps row and
//     its wisp_labels, whether or not the wisps row is itself ready (be-iabdi),
//     because the batched read routes every such id to wisps;
//   - the labels of an issue come out ordered by label;
//   - an issue without labels has none (nil).
//
// The rows are read before the labels. The condition holds a clock
// (defer_until against UTC_TIMESTAMP()) that only lets more rows in as time
// passes, so the label statement can match more rows than the row statement
// did, never fewer; a returned row never misses its labels.
//
//nolint:gosec // G201: preds.whereSQL is built from hardcoded fragments and ? placeholders; table names are fixed.
func getReadyIssuesWholeInTx(ctx context.Context, tx DBTX, preds *readyWorkPredicates, ids []string) ([]*types.Issue, error) {
	idSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		idSet[id] = struct{}{}
	}

	// Ids that are also in wisps. Both tables are read in full by id, so the
	// statement is the same whatever the ready condition is.
	shadowed := make(map[string]struct{})
	empty, err := wispsTableEmptyOrMissingInTx(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("get ready work: probe wisps: %w", err)
	}
	if !empty {
		rows, err := tx.QueryContext(ctx, `SELECT w.id FROM wisps w JOIN issues i ON i.id = w.id`)
		if err != nil {
			return nil, fmt.Errorf("get ready work: ids in both tables: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("get ready work: scan id in both tables: %w", err)
			}
			if _, ready := idSet[id]; ready {
				shadowed[id] = struct{}{}
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("get ready work: ids in both tables: rows: %w", err)
		}
	}

	// The rows, with no ORDER BY: the order is the id statement's, applied below.
	rowRows, err := tx.QueryContext(ctx, fmt.Sprintf(
		`SELECT %s FROM issues %s %s`,
		IssueSelectColumns, sqlbuild.LeaseJoin("issues"), preds.whereSQL), preds.whereArgs...)
	if err != nil {
		return nil, fmt.Errorf("get ready work: rows: %w", err)
	}
	byID := make(map[string]*types.Issue, len(ids))
	for rowRows.Next() {
		issue, scanErr := ScanIssueFrom(rowRows)
		if scanErr != nil {
			_ = rowRows.Close()
			return nil, fmt.Errorf("get ready work: scan: %w", scanErr)
		}
		if _, ready := idSet[issue.ID]; !ready {
			continue
		}
		byID[issue.ID] = issue
	}
	_ = rowRows.Close()
	if err := rowRows.Err(); err != nil {
		return nil, fmt.Errorf("get ready work: rows: %w", err)
	}

	// The labels, after the rows.
	labelMap, err := getLabelsForScope(ctx, tx, "labels", &resultScope{
		sql:  "SELECT id AS scope_id FROM issues " + preds.whereSQL,
		args: preds.whereArgs,
	})
	if err != nil {
		return nil, fmt.Errorf("get ready work: %w", err)
	}
	for id, issue := range byID {
		if labels, ok := labelMap[id]; ok {
			issue.Labels = labels
		}
	}

	// An id in both tables is the wisps row, with its wisp_labels.
	if len(shadowed) > 0 {
		shadowedIDs := make([]string, 0, len(shadowed))
		for _, id := range ids {
			if _, ok := shadowed[id]; ok {
				shadowedIDs = append(shadowedIDs, id)
			}
		}
		wispRows, err := GetIssuesByIDsInTx(ctx, tx, shadowedIDs, shadowed)
		if err != nil {
			return nil, err
		}
		for _, id := range shadowedIDs {
			delete(byID, id)
		}
		for _, issue := range wispRows {
			byID[issue.ID] = issue
		}
	}

	ordered := make([]*types.Issue, 0, len(ids))
	for _, id := range ids {
		if issue, ok := byID[id]; ok {
			ordered = append(ordered, issue)
		}
	}
	return ordered, nil
}
