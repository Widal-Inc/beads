package db

import (
	"context"
	"fmt"
	"strings"

	"github.com/steveyegge/beads/internal/storage/dberrors"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/types"
)

type predBundle struct {
	// matchesCTE is a named non-recursive CTE ("<name> AS (SELECT id FROM
	// <table> WHERE ...)") that the walk branches reference via snippet.
	// Hoisting the filter subquery out of the recursive branches is load-
	// bearing: inlining `id IN (SELECT id FROM issues WHERE ...)` into three
	// or more branches trips a dolt 2.1.6 analyzer bug ("unable to find
	// field with index N in row of M columns") on the recursive LIKE-join
	// branch. The named CTE keeps the semantics (same per-level filter) and
	// dodges the analyzer.
	matchesCTE string
	snippet    string
	args       []any
}

func buildDescendantsPred(table, alias, cteName string, clauses []string, args []any) predBundle {
	if len(clauses) == 0 {
		return predBundle{}
	}
	return predBundle{
		matchesCTE: fmt.Sprintf("%s AS (SELECT id FROM %s WHERE %s)",
			cteName, table, strings.Join(clauses, " AND ")),
		snippet: fmt.Sprintf(" AND %s.id IN (SELECT id FROM %s)", alias, cteName),
		args:    args,
	}
}

func (r *issueSQLRepositoryImpl) GetDescendants(ctx context.Context, rootID string, filter types.IssueFilter) ([]*types.Issue, error) {
	levelFilter := filter
	levelFilter.ParentID = nil
	levelFilter.Limit = 0
	levelFilter.Offset = 0

	issueWhereClauses, issueArgs, err := issueops.BuildIssueFilterClausesInTx(r.runner, "", levelFilter, issuesFilterTables)
	if err != nil {
		return nil, fmt.Errorf("descendants: issues filter: %w", err)
	}

	wispDepsExist, err := r.optionalTableExists(ctx, "wisp_dependencies")
	if err != nil {
		return nil, fmt.Errorf("descendants: wisp_dependencies probe: %w", err)
	}
	walkWisps := wispDepsExist && !filter.SkipWisps
	if walkWisps {
		empty, probeErr := r.wispsTableEmptyOrMissing(ctx)
		if probeErr != nil {
			return nil, fmt.Errorf("descendants: wisps table probe: %w", probeErr)
		}
		walkWisps = !empty
	}

	var wispWhereClauses []string
	var wispArgs []any
	if walkWisps {
		wispWhereClauses, wispArgs, err = issueops.BuildIssueFilterClausesInTx(r.runner, "", levelFilter, wispsFilterTables)
		if err != nil {
			return nil, fmt.Errorf("descendants: wisps filter: %w", err)
		}
	}

	issuePred := buildDescendantsPred("issues", "i", "issue_matches", issueWhereClauses, issueArgs)
	var wispPred predBundle
	if walkWisps {
		wispPred = buildDescendantsPred("wisps", "w", "wisp_matches", wispWhereClauses, wispArgs)
	}

	cte, allArgs := buildDescendantsCTE(rootID, walkWisps, issuePred, wispPred)

	rows, err := r.runner.QueryContext(ctx, cte, allArgs...)
	if err != nil {
		return nil, fmt.Errorf("descendants: query: %w", err)
	}
	page, err := scanIDSrcPage(rows)
	if err != nil {
		return nil, fmt.Errorf("descendants: %w", err)
	}

	issuesByID, err := r.fetchIssuesByIDs(ctx, page.issueIDs, issuesFilterTables, filter)
	if err != nil {
		return nil, fmt.Errorf("descendants: hydrate issues: %w", err)
	}

	var wispsByID map[string]*types.Issue
	if len(page.wispIDs) > 0 {
		wispsByID, err = r.fetchIssuesByIDs(ctx, page.wispIDs, wispsFilterTables, filter)
		if err != nil && !dberrors.IsTableNotExist(err) {
			return nil, fmt.Errorf("descendants: hydrate wisps: %w", err)
		}
	}

	return reassembleBySrc(page.ordered, issuesByID, wispsByID), nil
}

// buildDescendantsCTE walks parent-child edges AND the dotted-ID fallback the
// classic ParentID filter applies (issueops/filters.go): a row named
// <node>.<suffix> with no parent-child edge at all is a child of <node>.
// Rows carry a via marker: 'e' for edge-found, 'd' for dotted-found. Dotted
// recursion only fires from 'e' rows — a dotted node's own dotted
// descendants share its prefix and were already matched by whichever LIKE
// found it, so re-expanding them would only multiply duplicate rows.
// Filter predicates are hoisted into named matches CTEs (see predBundle) to
// dodge a dolt 2.1.6 analyzer bug.
//
// Split each edge into one lookup per typed target so Dolt can probe its
// index. Later targets exclude all earlier ones to match DepTargetExpr even
// for historical rows with multiple targets. Keep predicates in the named
// CTEs above so all sixteen members can share them on mixed-tier walks.
func buildDescendantsCTE(rootID string, walkWisps bool, issuePred, wispPred predBundle) (string, []any) {
	var b strings.Builder
	var args []any
	b.WriteString("WITH RECURSIVE ")
	if issuePred.matchesCTE != "" {
		b.WriteString(issuePred.matchesCTE)
		b.WriteString(",\n")
		args = append(args, issuePred.args...)
	}
	if walkWisps && wispPred.matchesCTE != "" {
		b.WriteString(wispPred.matchesCTE)
		b.WriteString(",\n")
		args = append(args, wispPred.args...)
	}
	b.WriteString("descendants AS (\n")

	// Edge members follow the typed-target lookup pattern from upstream #6130.
	type tier struct {
		table, deps, alias, depAlias, src string
		pred                              predBundle
	}
	tiers := []tier{{"issues", "dependencies", "i", "d", "i", issuePred}}
	if walkWisps {
		tiers = append(tiers, tier{"wisps", "wisp_dependencies", "w", "wd", "w", wispPred})
	}
	first := true
	member := func(q string) {
		if !first {
			b.WriteString("\n    UNION ALL\n")
		}
		first = false
		b.WriteString(q)
	}
	for _, recursive := range []bool{false, true} {
		for _, t := range tiers {
			guard := ""
			for _, col := range []string{"depends_on_issue_id", "depends_on_wisp_id", "depends_on_external"} {
				if recursive {
					member(fmt.Sprintf(`    SELECT /*+ JOIN_ORDER(p,%s,%s) LOOKUP_JOIN(p,%s) LOOKUP_JOIN(%s,%s) */ %s.id, '%s' AS src, 'e' AS via
    FROM descendants p
    JOIN %s %s ON %s.%s = p.id AND %s.type = 'parent-child'%s
    JOIN %s %s ON %s.issue_id = %s.id
    WHERE 1 = 1 %s`, t.depAlias, t.alias, t.depAlias, t.depAlias, t.alias,
						t.alias, t.src, t.deps, t.depAlias, t.depAlias, col, t.depAlias, guard,
						t.table, t.alias, t.depAlias, t.alias, t.pred.snippet))
				} else {
					member(fmt.Sprintf(`    SELECT %s.id, '%s' AS src, 'e' AS via
    FROM %s %s
    JOIN %s %s ON %s.issue_id = %s.id
    WHERE %s.type = 'parent-child' AND %s.%s = ?%s %s`,
						t.alias, t.src, t.table, t.alias, t.deps, t.depAlias, t.depAlias, t.alias,
						t.depAlias, t.depAlias, col, guard, t.pred.snippet))
					args = append(args, rootID)
				}
				guard += " AND " + t.depAlias + "." + col + " IS NULL"
			}
			if recursive {
				member(fmt.Sprintf(`    SELECT %s.id, '%s' AS src, 'd' AS via
    FROM %s %s
    JOIN descendants p ON %s.id LIKE CONCAT(p.id, '.%%')
    WHERE p.via = 'e'
      AND %s.id NOT IN (SELECT issue_id FROM %s WHERE type = 'parent-child')
      %s`, t.alias, t.src, t.table, t.alias, t.alias, t.alias, t.deps, t.pred.snippet))
			} else {
				member(fmt.Sprintf(`    SELECT %s.id, '%s' AS src, 'd' AS via
    FROM %s %s
    WHERE %s.id LIKE CONCAT(?, '.%%')
      AND %s.id NOT IN (SELECT issue_id FROM %s WHERE type = 'parent-child')
      %s`, t.alias, t.src, t.table, t.alias, t.alias, t.alias, t.deps, t.pred.snippet))
				args = append(args, rootID)
			}
		}
	}
	b.WriteString("\n)\nSELECT id, src FROM descendants\n")
	return b.String(), args
}
