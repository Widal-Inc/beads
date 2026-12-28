package schema

import (
	"context"
	"fmt"

	"github.com/steveyegge/beads/internal/debug"
	"github.com/steveyegge/beads/internal/storage/dberrors"
)

// wispsShortNameProbeSQL asks whether Dolt still finds `wisps` when an UPDATE
// gives it a short name. It matches no row, so it writes nothing and a table
// that is right is never touched. Upstream's beads library (which gc links)
// writes its is_blocked updates in exactly this form.
const wispsShortNameProbeSQL = "UPDATE wisps w SET w.is_blocked = w.is_blocked WHERE 1 = 0"

// Dolt before 2.8.6 has a fault: when a table that has a computed column gets
// a UNIQUE index (or a column's type changes), the table is no longer found in
// an UPDATE that gives it a short name, not even as a joined table. The error
// is 1146, "table not found: wisps". The fault is written into the table.
// Dropping the unique index does not undo it, and Dolt 2.8.6 and 2.9.1 fail on
// such a table too.
//
// Our root metadata step adds a computed column to wisps. A store that already
// had that column when the numbered steps (main 0073, ignored 0029) added the
// UNIQUE index uk_wisps_arrival_seq is damaged. bd itself writes the full table
// name in these statements, so bd works; a program that links upstream's
// library (gc) cannot write to such a store.
//
// The way out is to drop the computed column and its index and make them again
// after the unique index exists: that heals the table, and the generated values
// are right afterwards. A store that this bd makes from scratch runs the
// numbered steps first and our column last, so only a moved store needs it.
//
// wisps is a table that Dolt ignores: there is nothing to commit and nothing
// travels to another clone. issues is not touched; see
// TestIssuesGetsNoUniqueIndexOrTypeChangeAfterMain66.

// healWispsShortName makes the computed column of wisps anew when the table is
// no longer found under a short name. It reports whether it rebuilt the column.
// A table that is already right costs one read of the catalog and one UPDATE
// that matches no row; nothing is written.
//
// A run killed between the drops and the rebuild ends well with the next one:
// a missing column or index is a pending root metadata step, which the same
// pass runs and then probes again.
func healWispsShortName(ctx context.Context, db DBConn) (bool, error) {
	var hasColumn int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'wisps' AND COLUMN_NAME = 'metadata_root_bead_id'",
	).Scan(&hasColumn); err != nil {
		// A probe must never stop a migration: an unreadable catalog is not
		// this fault.
		debug.Logf("schema: reading the wisps computed column failed, skipping the short-name heal: %v\n", err)
		return false, nil
	}
	if hasColumn == 0 {
		// No computed column: the fault cannot be in the table. A pending root
		// metadata step (no column) adds it after the numbered steps.
		return false, nil
	}

	_, probeErr := db.ExecContext(ctx, wispsShortNameProbeSQL)
	if probeErr == nil {
		return false, nil
	}
	if !dberrors.IsTableNotExist(probeErr) {
		// Another failure (an old store without is_blocked, a lost connection)
		// is not this fault, and a probe must never stop a migration.
		debug.Logf("schema: wisps short-name probe failed with an error that is not table-not-found: %v\n", probeErr)
		return false, nil
	}

	fmt.Fprintln(stderr, "Making the computed root metadata column of wisps anew (Dolt lost the table under a short name)…")
	if err := dropRootMetadataColumn(ctx, db, "wisps", "idx_wisps_root_metadata"); err != nil {
		return false, err
	}
	if _, err := migrateRootMetadataIndexes(ctx, db, []string{"wisps"}); err != nil {
		return true, fmt.Errorf("making the root metadata column of wisps anew: %w", err)
	}
	if _, err := db.ExecContext(ctx, wispsShortNameProbeSQL); err != nil {
		if dberrors.IsTableNotExist(err) {
			// Nothing more to do from here, and bd works without it: say so
			// instead of refusing to open the store.
			fmt.Fprintf(stderr, "Warning: wisps is still not found under a short name after its computed column was made anew: %v\n", err)
			return true, nil
		}
		debug.Logf("schema: wisps short-name probe after the rebuild failed: %v\n", err)
	}
	return true, nil
}

// dropRootMetadataColumn drops the index and the computed column of a tier,
// in one statement when both exist (as root_metadata_issues.down.sql does) and
// one by one when a killed run left only one of them.
//
// table and index are concatenated into SQL, so they are only ever the
// constants of the caller (wisps and its own index), never user input.
func dropRootMetadataColumn(ctx context.Context, db DBConn, table, index string) error {
	var hasIndex, hasColumn int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM INFORMATION_SCHEMA.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '"+table+"' AND INDEX_NAME = '"+index+"'",
	).Scan(&hasIndex); err != nil {
		return fmt.Errorf("reading the root metadata index of %s: %w", table, err)
	}
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '"+table+"' AND COLUMN_NAME = 'metadata_root_bead_id'",
	).Scan(&hasColumn); err != nil {
		return fmt.Errorf("reading the root metadata column of %s: %w", table, err)
	}
	var stmt string
	switch {
	case hasIndex > 0 && hasColumn > 0:
		stmt = "ALTER TABLE " + table + " DROP INDEX " + index + ", DROP COLUMN metadata_root_bead_id"
	case hasIndex > 0:
		stmt = "ALTER TABLE " + table + " DROP INDEX " + index
	case hasColumn > 0:
		stmt = "ALTER TABLE " + table + " DROP COLUMN metadata_root_bead_id"
	default:
		return nil
	}
	if _, err := db.ExecContext(ctx, stmt); err != nil {
		return fmt.Errorf("dropping the root metadata column of %s: %w", table, err)
	}
	return nil
}

// HealWispsShortName is the explicit form of the heal, for `bd migrate schema`
// on a store with no numbered step pending: a store that an earlier release of
// the refreshed line moved is healed when somebody runs it. db must be one
// session held for the whole call, as for MigrateUp. It reports whether the
// computed column was made anew.
//
// It runs under suspendTransactionCommit, as the in-pass heal does: with
// @@dolt_transaction_commit on, the heal's UPDATE and ALTER would otherwise
// make a Dolt commit that sweeps uncommitted work in non-ignored tables into
// history. A session already at 0 is left alone.
func HealWispsShortName(ctx context.Context, db DBConn) (healed bool, err error) {
	restore, err := suspendTransactionCommit(ctx, db)
	if err != nil {
		return false, err
	}
	defer func() {
		err = joinRestoreError(err, restore())
	}()
	return healWispsShortName(ctx, db)
}
