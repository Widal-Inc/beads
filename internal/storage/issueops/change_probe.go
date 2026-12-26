package issueops

import (
	"context"
	"fmt"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/types"
)

// TableHashes is declared in internal/storage, so the stores and the public
// package can name it without importing this one.
type TableHashes = storage.TableHashes

// TableHashesInTx reads the hash of the issues, dependencies and labels tables
// with a single statement, so the three describe one state of the database.
// Take them in the transaction that also reads the rows they vouch for: a hash
// read in another transaction can describe rows that have since changed.
func TableHashesInTx(ctx context.Context, tx DBTX) (TableHashes, error) {
	var h TableHashes
	err := tx.QueryRowContext(ctx,
		`SELECT dolt_hashof_table('issues'), dolt_hashof_table('dependencies'), dolt_hashof_table('labels')`,
	).Scan(&h.Issues, &h.Dependencies, &h.Labels)
	if err != nil {
		return TableHashes{}, fmt.Errorf("read table hashes: %w", err)
	}
	return h, nil
}

// ChangeReadTx answers "did anything change" inside one transaction: the
// hashes of the big tables, and the one read the hashes do not cover, the
// wisps tables. Both read the same snapshot, so a caller that compares the
// hashes with its last look and reads the wisps only when it must sees one
// state of the database, not two.
//
// It is valid only inside the callback it was passed to.
type ChangeReadTx struct {
	tx DBTX
}

// NewChangeReadTx wraps an open transaction.
func NewChangeReadTx(tx DBTX) *ChangeReadTx { return &ChangeReadTx{tx: tx} }

// TableHashes returns the hashes of the issues, dependencies and labels tables.
func (c *ChangeReadTx) TableHashes(ctx context.Context) (TableHashes, error) {
	return TableHashesInTx(ctx, c.tx)
}

// SearchWispsPlane searches the wisps tables alone, every row they hold
// (no-history rows included), and never the issues table. See
// SearchWispsPlaneInTx.
func (c *ChangeReadTx) SearchWispsPlane(ctx context.Context, query string, filter types.IssueFilter) ([]*types.Issue, error) {
	return SearchWispsPlaneInTx(ctx, c.tx, query, filter)
}
