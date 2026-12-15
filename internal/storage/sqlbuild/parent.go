package sqlbuild

import "strings"

// Keep the precedence of DepTargetExpr for rows predating the one-target check.
var parentTargetColumns = []string{"depends_on_issue_id", "depends_on_wisp_id", "depends_on_external"}

func parentTargetNullGuards(prefix string, n int) string {
	var b strings.Builder
	for _, col := range parentTargetColumns[:n] {
		b.WriteString(" AND " + prefix + col + " IS NULL")
	}
	return b.String()
}
