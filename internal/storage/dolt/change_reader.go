package dolt

import (
	"context"
	"database/sql"

	"github.com/steveyegge/beads/internal/storage"
	"github.com/steveyegge/beads/internal/storage/issueops"
)

// ReadChanges runs fn in one read transaction and hands it the two reads a
// program that polls the database for changes needs from a single snapshot:
// the hashes of the issues, dependencies and labels tables, and the wisps
// tables. See storage.ChangeTx.
//
// fn may run more than once if the store retries a transient failure.
func (s *DoltStore) ReadChanges(ctx context.Context, fn func(storage.ChangeTx) error) error {
	return s.withReadTx(ctx, func(tx *sql.Tx) error {
		return fn(issueops.NewChangeReadTx(tx))
	})
}

var _ storage.ChangeReader = (*DoltStore)(nil)
