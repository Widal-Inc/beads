package schema

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"

	"github.com/steveyegge/beads/internal/storage/issueops"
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
		present, err := issueops.RootMetadataIndexPresent(ctx, db, table)
		if err != nil {
			return nil, fmt.Errorf("reading root metadata migration for %s: %w", table, err)
		}
		if !present {
			pending = append(pending, table)
		}
	}
	return pending, nil
}

// A durable extension needs the same consent as numbered main DDL. Never
// synthesize a version for it. Clone-local work alone needs no consent.
//
// A database whose numbered version is ahead of this binary is refused by the
// forward-drift check that follows the gate, so it is not probed here: the
// refusal must come first and the gate must not add reads before it.
func durableRootMetadataPending(ctx context.Context, db DBConn, current int) (bool, error) {
	if current > LatestVersion() {
		return false, nil
	}
	present, err := issueops.RootMetadataIndexPresent(ctx, db, "issues")
	if err != nil {
		return false, fmt.Errorf("checking durable root metadata index: %w", err)
	}
	return !present, nil
}

func migrateRootMetadataIndexes(ctx context.Context, db DBConn, pending []string) (int, error) {
	for i, table := range pending {
		// The caller has already refused pre-existing dirt in either pending
		// tier, before running any numbered migration. Commit the durable
		// schema and its branch-specific marker together; a commit error must
		// not let the next open report convergence.
		body, err := RootMetadataMigrationSQL(table)
		if err != nil {
			return i, err
		}
		if err := execMigrationBody(ctx, db, body); err != nil {
			return i, fmt.Errorf("root metadata migration for %s: %w", table, err)
		}
		// Guarded DDL skips existing names, even if the expression is wrong.
		// Never certify such a column, including on the unversioned local tier.
		var matches bool
		if err := db.QueryRowContext(ctx, issueops.RootMetadataIndexShapeSQL(table)).Scan(&matches); err != nil {
			return i, fmt.Errorf("checking installed root metadata index for %s: %w", table, err)
		}
		if !matches {
			return i, fmt.Errorf("root metadata index for %s has an incompatible shape", table)
		}
		if _, err := db.ExecContext(ctx, "REPLACE INTO "+rootMetadataMarkerTable(table)+" (`key`, value) VALUES (?, '1')", rootMetadataMigrationKey(table)); err != nil {
			return i, fmt.Errorf("recording root metadata migration for %s: %w", table, err)
		}
		if table == "issues" {
			if err := commitScopedTablesChange(ctx, db, "schema: install root metadata index", "issues", "metadata"); err != nil {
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
