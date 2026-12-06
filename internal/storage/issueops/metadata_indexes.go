package issueops

import (
	"context"
	"sync"

	"github.com/steveyegge/beads/internal/types"
)

// MetadataIndexes describes independent durable and clone-local migrations.
// Cache this at store open; a store opened on an older schema simply keeps JSON
// predicates. A failed marker read also falls back without changing results.
type MetadataIndexes uint32

const (
	IssuesRootMetadataIndex MetadataIndexes = 1 << iota
	WispsRootMetadataIndex
)

// The backport records content-addressed completion in existing metadata,
// leaving upstream numbered migration space untouched. Hashes are pinned to the
// embedded extension SQL by the schema compatibility test.
const (
	RootMetadataIssuesMigrationHash = "2a4188063ab2a11e380309f2b79a76388beee068cbe868a02c5191808d05a746"
	RootMetadataWispsMigrationHash  = "968e9c968616591902bc2e8e3459e40ca0e8fad2ba61088c5f33b9a7b781d480"
)

// LoadMetadataIndexes reads existing migration markers once when a store opens.
// A missing or unreadable marker leaves that tier on generic JSON predicates.
func LoadMetadataIndexes(ctx context.Context, db DBTX) MetadataIndexes {
	var c MetadataIndexes
	var hash string
	if err := db.QueryRowContext(ctx, "SELECT value FROM metadata WHERE `key` = ?", "schema.root_metadata.issues."+RootMetadataIssuesMigrationHash).Scan(&hash); err == nil && hash == "1" {
		c |= IssuesRootMetadataIndex
	}
	if err := db.QueryRowContext(ctx, "SELECT value FROM local_metadata WHERE `key` = ?", "schema.root_metadata.wisps."+RootMetadataWispsMigrationHash).Scan(&hash); err == nil && hash == "1" {
		c |= WispsRootMetadataIndex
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
