package issueops

import (
	"context"
	"sync"

	"github.com/steveyegge/beads/internal/types"
)

// MetadataIndexes describes the independent durable and clone-local migrations.
// Cache this at store open; a store opened on an older schema simply keeps JSON
// predicates. A failed cursor read also falls back without changing results.
type MetadataIndexes uint32

const (
	IssuesRootMetadataIndex MetadataIndexes = 1 << iota
	WispsRootMetadataIndex
)

// LoadMetadataIndexes reads existing migration cursors once when a store opens.
// A missing or unreadable cursor leaves that tier on generic JSON predicates.
func LoadMetadataIndexes(ctx context.Context, db DBTX) MetadataIndexes {
	var c MetadataIndexes
	var version int
	if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM schema_migrations").Scan(&version); err == nil {
		if version >= 67 {
			c |= IssuesRootMetadataIndex
		}
	}
	if err := db.QueryRowContext(ctx, "SELECT MAX(version) FROM ignored_schema_migrations").Scan(&version); err == nil {
		if version >= 27 {
			c |= WispsRootMetadataIndex
		}
	}
	return c
}

// Tables enables only the index belonging to the queried tier.
func (c MetadataIndexes) Tables(t FilterTables) FilterTables {
	t.RootMetadataIndex = (t.Main == "issues" && c&IssuesRootMetadataIndex != 0) || (t.Main == "wisps" && c&WispsRootMetadataIndex != 0)
	return t
}

// Match the transaction-scoped journal/recheck pattern: scopes never outlive
// their transaction and a bare DBTX deliberately uses portable SQL.
var metadataIndexTransactions sync.Map // map[DBTX]MetadataIndexes

// ScopeMetadataIndexesTransaction shares cached capabilities with query builders
// for one transaction; callers must invoke the returned cleanup function.
func ScopeMetadataIndexesTransaction(tx DBTX, caps MetadataIndexes) func() {
	metadataIndexTransactions.Store(tx, caps)
	return func() { metadataIndexTransactions.Delete(tx) }
}

// BuildIssueFilterClausesInTx applies a scoped index capability, if present.
// It does not query the database to discover columns or indexes.
func BuildIssueFilterClausesInTx(tx DBTX, query string, filter types.IssueFilter, tables FilterTables) ([]string, []any, error) {
	if c, ok := metadataIndexTransactions.Load(tx); ok {
		tables = c.(MetadataIndexes).Tables(tables)
	}
	return BuildIssueFilterClauses(query, filter, tables)
}

// InvalidateMetadataIndexesTransaction discards a capability when a unit of
// work switches databases. Its existing scope cleanup remains safe to call.
func InvalidateMetadataIndexesTransaction(tx DBTX) { metadataIndexTransactions.Delete(tx) }
