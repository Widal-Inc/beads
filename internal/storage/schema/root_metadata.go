package schema

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"errors"
	"fmt"

	"github.com/steveyegge/beads/internal/storage/dberrors"
)

// The release backport must not allocate upstream migration ordinals, in either
// series. Keep its idempotent bodies separate and record completion by content
// hash in existing metadata tables (durable for issues, clone-local for wisps).
// A clone with no local marker replays the guarded DDL, even when its numbered
// cursors are already current. The issues marker travels with its schema across
// branch switches; a clone-local issues marker could enable a nonexistent index
// after checking out an older branch.
//
//go:embed extensions/root_metadata_issues.sql extensions/root_metadata_wisps.sql
var rootMetadataMigrations embed.FS

// RootMetadataMigrationSQL returns the exact release-backport DDL for a tier.
// It is also the source for the standalone compatibility/benchmark fixtures.
func RootMetadataMigrationSQL(table string) (string, error) {
	if table != "issues" && table != "wisps" {
		return "", fmt.Errorf("unknown root metadata tier %q", table)
	}
	b, err := rootMetadataMigrations.ReadFile("extensions/root_metadata_" + table + ".sql")
	return string(b), err
}

func rootMetadataMigrationKey(table string) string {
	body, _ := RootMetadataMigrationSQL(table) // callers use only the two fixed tiers
	return fmt.Sprintf("schema.root_metadata.%s.%x", table, sha256.Sum256([]byte(body)))
}

func pendingRootMetadataMigrations(ctx context.Context, db DBConn) ([]string, error) {
	var pending []string
	for _, table := range []string{"issues", "wisps"} {
		var value string
		err := db.QueryRowContext(ctx, "SELECT value FROM "+rootMetadataMarkerTable(table)+" WHERE `key` = ?", rootMetadataMigrationKey(table)).Scan(&value)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !dberrors.IsTableNotExist(err) {
			return nil, fmt.Errorf("reading root metadata migration for %s: %w", table, err)
		}
		if err != nil || value != "1" {
			pending = append(pending, table)
		}
	}
	return pending, nil
}

func migrateRootMetadataIndexes(ctx context.Context, db DBConn, pending []string) (int, error) {
	for i, table := range pending {
		// The caller has already refused pre-existing dirt in either pending
		// tier, before running any numbered migration. Commit the durable
		// schema and its branch-specific marker together; a commit error must
		// not let the next open report convergence.
		var before map[string]dirtyTableState
		var err error
		if table == "issues" {
			before, err = dirtyTables(ctx, db, true)
			if err != nil {
				return i, err
			}
		}
		body, err := RootMetadataMigrationSQL(table)
		if err != nil {
			return i, err
		}
		if err := execMigrationBody(ctx, db, body); err != nil {
			return i, fmt.Errorf("root metadata migration for %s: %w", table, err)
		}
		if _, err := db.ExecContext(ctx, "REPLACE INTO "+rootMetadataMarkerTable(table)+" (`key`, value) VALUES (?, '1')", rootMetadataMigrationKey(table)); err != nil {
			return i, fmt.Errorf("recording root metadata migration for %s: %w", table, err)
		}
		if table == "issues" {
			if err := commitMigrationStep(ctx, db, "metadata", "root_metadata", before); err != nil {
				// Do not let an uncommitted marker suppress the retry after a
				// failed commit. The normal dirty-table guard still protects
				// any incomplete DDL left in the working set.
				_, _ = db.ExecContext(ctx, "DELETE FROM metadata WHERE `key` = ?", rootMetadataMigrationKey(table))
				return i, err
			}
		}
	}
	return len(pending), nil
}

func rootMetadataMarkerTable(table string) string {
	if table == "issues" {
		return "metadata"
	}
	return "local_metadata"
}
