//go:build cgo

package embeddeddolt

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
func (s *EmbeddedDoltStore) ReadChanges(ctx context.Context, fn func(storage.ChangeTx) error) error {
	return s.withConn(ctx, false, func(tx *sql.Tx) error {
		return fn(issueops.NewChangeReadTx(tx))
	})
}

var _ storage.ChangeReader = (*EmbeddedDoltStore)(nil)
