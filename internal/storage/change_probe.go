package storage

import (
	"context"

	"github.com/steveyegge/beads/internal/types"
)

// TableHashes are the content hashes of the three tables whose rows make up
// the durable part of a database, taken from dolt_hashof_table.
//
// A hash covers the working set, so a change that has not been committed yet
// moves it, and a change to any other table (the wisps tables above all) does
// not. Two equal hashes of one table mean the table holds the same rows.
type TableHashes struct {
	Issues       string
	Dependencies string
	Labels       string
}

// Equal reports whether none of the three tables changed between h and other.
func (h TableHashes) Equal(other TableHashes) bool { return h == other }

// ChangeTx is what a program that polls the database for changes reads in one
// transaction: the hashes of the issues, dependencies and labels tables, and
// the wisps tables, which the hashes do not cover. Both reads see the same
// snapshot, so the program compares the hashes with its last look and reads
// the wisps without a second view of the database in between.
//
// A ChangeTx is valid only inside the callback it was passed to.
type ChangeTx interface {
	// TableHashes returns the hashes of the issues, dependencies and labels
	// tables, taken with one statement.
	TableHashes(ctx context.Context) (TableHashes, error)
	// SearchWispsPlane searches the wisps tables alone, whatever each row's
	// ephemeral, no_history or wisp_type values (no-history rows included), and
	// never the issues table.
	SearchWispsPlane(ctx context.Context, query string, filter types.IssueFilter) ([]*types.Issue, error)
}

// ChangeReader runs a callback inside one read transaction and hands it a
// ChangeTx. The callback may run more than once when the store retries a
// transient failure, so it must not keep results from an earlier attempt.
//
// It is an optional surface, not part of Storage: a store that cannot take a
// table hash (a served city reached over the wire) does not have it.
type ChangeReader interface {
	ReadChanges(ctx context.Context, fn func(ChangeTx) error) error
}
