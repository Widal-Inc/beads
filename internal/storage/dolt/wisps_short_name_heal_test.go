package dolt

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/steveyegge/beads/internal/storage/dberrors"
	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/storage/schema"
)

// Dolt before 2.8.6 loses a table that has a computed column and then gets a
// UNIQUE index: an UPDATE that gives it a short name answers 1146, "table not
// found". Upstream's beads library, which gc links, writes its is_blocked
// updates that way. Our root metadata step adds such a column to wisps, and
// main 0073 / ignored 0029 add the unique index afterwards on a store that
// already had the column. These tests run the real thing on a real Dolt
// server; the version CI pins (2.6.0) has the fault.

const shortNameUpdate = "UPDATE wisps w SET w.is_blocked = w.is_blocked WHERE w.id = 'moved-wisp'"

// newForkStore is a store as the previous release line of this fork leaves it:
// main 66 and ignored 26, with the computed root metadata column on both
// tables, one wisp in it.
func newForkStore(t *testing.T, ctx context.Context) *planTestDB {
	t.Helper()
	d := newPlanTestDB(t, ctx)
	if _, err := schema.MigrateUpTo(ctx, d.conn, 66); err != nil {
		t.Fatalf("migrate main to 66: %v", err)
	}
	if _, err := schema.MigrateIgnoredUpTo(ctx, d.conn, 26); err != nil {
		t.Fatalf("migrate ignored to 26: %v", err)
	}
	for _, tier := range []struct{ table, marker, hash string }{
		{"issues", "metadata", issueops.RootMetadataIssuesMigrationHash},
		{"wisps", "local_metadata", issueops.RootMetadataWispsMigrationHash},
	} {
		body, err := schema.RootMetadataMigrationSQL(tier.table)
		if err != nil {
			t.Fatal(err)
		}
		d.exec(body)
		d.exec("REPLACE INTO "+tier.marker+" (`key`, value) VALUES (?, '1')", "schema.root_metadata."+tier.table+"."+tier.hash)
	}
	d.exec("INSERT INTO wisps (id, title, description, design, acceptance_criteria, notes, status, priority, issue_type, created_at, updated_at, metadata) " +
		"VALUES ('moved-wisp', 'fixture', '', '', '', '', 'open', 2, 'task', NOW(), NOW(), JSON_OBJECT('gc.root_bead_id', 'root-1'))")
	d.exec("CALL DOLT_ADD('-A')")
	d.exec("CALL DOLT_COMMIT('-m', 'test: fork store at main 66 and ignored 26')")
	return d
}

// moveWithoutHeal runs the numbered steps the way a bd without the heal did.
func (d *planTestDB) moveWithoutHeal() {
	d.t.Helper()
	if _, err := schema.MigrateUpTo(d.ctx, d.conn, schema.LatestVersion()); err != nil {
		d.t.Fatalf("migrate main to latest: %v", err)
	}
	if _, err := schema.MigrateIgnoredUpTo(d.ctx, d.conn, schema.LatestIgnoredVersion()); err != nil {
		d.t.Fatalf("migrate ignored to latest: %v", err)
	}
}

// requireFault skips when this Dolt does not have the fault: the test would
// prove nothing there. CI pins a Dolt that has it.
func (d *planTestDB) requireFault() {
	d.t.Helper()
	_, err := d.conn.ExecContext(d.ctx, shortNameUpdate)
	if err == nil {
		d.t.Skip("this Dolt keeps wisps under a short name after the unique index; the fault is not here")
	}
	if !dberrors.IsTableNotExist(err) {
		d.t.Fatalf("precondition: short-name update failed with something else: %v", err)
	}
}

func (d *planTestDB) requireShortNameWorks() {
	d.t.Helper()
	if _, err := d.conn.ExecContext(d.ctx, shortNameUpdate); err != nil {
		d.t.Fatalf("wisps is not found under a short name: %v", err)
	}
}

func (d *planTestDB) requireWispsShapeIsAFreshStores() {
	d.t.Helper()
	ok, err := issueops.RootMetadataIndexPresent(d.ctx, d.conn, "wisps")
	if err != nil || !ok {
		d.t.Fatalf("RootMetadataIndexPresent(wisps) = %v, %v", ok, err)
	}
	fresh := newPlanTestDB(d.t, d.ctx)
	if _, err := schema.MigrateUp(d.ctx, fresh.conn); err != nil {
		d.t.Fatalf("migrate a fresh store: %v", err)
	}
	if got, want := d.wispsDefinition(), fresh.wispsDefinition(); got != want {
		d.t.Fatalf("wisps differs from a new store's\n got: %s\nwant: %s", got, want)
	}
	var last string
	if err := d.conn.QueryRowContext(d.ctx, "SELECT COLUMN_NAME FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'wisps' ORDER BY ORDINAL_POSITION DESC LIMIT 1").Scan(&last); err != nil || last != "metadata_root_bead_id" {
		d.t.Fatalf("last column of wisps = %q, %v; a new store has the computed column last", last, err)
	}
	var root string
	if err := d.conn.QueryRowContext(d.ctx, "SELECT metadata_root_bead_id FROM wisps WHERE id = 'moved-wisp'").Scan(&root); err != nil || root != "root-1" {
		d.t.Fatalf("generated value after the rebuild = %q, %v", root, err)
	}
}

// wispsDefinition is the columns and the indexes of wisps, which is what "the
// same as a new store" means. The columns are sorted: where is_blocked sits
// depends on the order the numbered steps ran in, which differs between a
// moved store and a new one and has nothing to do with this fix. The computed
// column is checked to be last in requireWispsShapeIsAFreshStores.
func (d *planTestDB) wispsDefinition() string {
	d.t.Helper()
	var parts []string
	rows, err := d.conn.QueryContext(d.ctx, "SELECT CONCAT_WS(' ', COLUMN_NAME, COLUMN_TYPE, IFNULL(GENERATION_EXPRESSION, '')) FROM INFORMATION_SCHEMA.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'wisps' ORDER BY COLUMN_NAME")
	if err != nil {
		d.t.Fatalf("read columns of wisps: %v", err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			d.t.Fatal(err)
		}
		parts = append(parts, s)
	}
	_ = rows.Close()
	idx, err := d.conn.QueryContext(d.ctx, "SELECT CONCAT_WS(' ', INDEX_NAME, NON_UNIQUE, SEQ_IN_INDEX, COLUMN_NAME) FROM INFORMATION_SCHEMA.STATISTICS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'wisps' ORDER BY INDEX_NAME, SEQ_IN_INDEX")
	if err != nil {
		d.t.Fatalf("read indexes of wisps: %v", err)
	}
	for idx.Next() {
		var s string
		if err := idx.Scan(&s); err != nil {
			d.t.Fatal(err)
		}
		parts = append(parts, "index "+s)
	}
	_ = idx.Close()
	return strings.Join(parts, "\n")
}

func healTestContext(t *testing.T) context.Context {
	t.Helper()
	acquireTestSlot()
	t.Cleanup(releaseTestSlot)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// A store as the previous release line of this fork leaves it, moved by this bd, takes the short-name
// update, has the definition a new store has, and a second run changes nothing.
func TestServerMovedStoreTakesShortNameUpdate(t *testing.T) {
	skipIfNoDolt(t)
	ctx := healTestContext(t)
	d := newForkStore(t, ctx)

	if _, err := schema.MigrateUp(ctx, d.conn); err != nil {
		t.Fatalf("move: %v", err)
	}
	d.requireShortNameWorks()
	d.requireWispsShapeIsAFreshStores()

	before := d.wispsDefinition()
	if n, err := schema.MigrateUp(ctx, d.conn); err != nil || n != 0 {
		t.Fatalf("second move = %d, %v", n, err)
	}
	healed, err := schema.HealWispsShortName(ctx, d.conn)
	if err != nil || healed {
		t.Fatalf("heal of a store that is right = %v, %v", healed, err)
	}
	if after := d.wispsDefinition(); after != before {
		t.Fatalf("a second run changed wisps\nbefore: %s\n after: %s", before, after)
	}
}

// A store that an earlier release moved (no numbered step is pending) stays
// as it is on an ordinary open and is healed by an explicit migrate. Its first
// step is also the control of the tests here: the numbered steps alone leave
// wisps damaged on this Dolt, which is what makes them prove something.
func TestServerExplicitMigrateHealsAnAlreadyMovedStore(t *testing.T) {
	skipIfNoDolt(t)
	ctx := healTestContext(t)
	d := newForkStore(t, ctx)
	d.moveWithoutHeal()
	d.requireFault()

	if _, err := schema.MigrateUp(ctx, d.conn); err != nil {
		t.Fatalf("an ordinary open of a converged store: %v", err)
	}
	if _, err := d.conn.ExecContext(ctx, shortNameUpdate); err == nil {
		t.Fatal("an ordinary open of a converged store must not touch wisps")
	}

	n, err := schema.MigrateUpWithLock(ctx, d.conn, d.name, schema.WithWispsShortNameHeal())
	if err != nil {
		t.Fatalf("explicit migrate: %v", err)
	}
	if n == 0 {
		t.Fatal("the heal must report a change, so the caller rebuilds its pool")
	}
	d.requireShortNameWorks()
	d.requireWispsShapeIsAFreshStores()

	n, err = schema.MigrateUpWithLock(ctx, d.conn, d.name, schema.WithWispsShortNameHeal())
	if err != nil || n != 0 {
		t.Fatalf("second explicit migrate = %d, %v", n, err)
	}
}

// The explicit heal (the step that `bd migrate schema` adds after the numbered
// steps) makes no Dolt commit of its own, even with automatic
// transaction commits on and uncommitted work in a table that Dolt tracks: it
// runs with the setting suspended, as the numbered steps do.
func TestServerExplicitHealMakesNoDoltCommit(t *testing.T) {
	skipIfNoDolt(t)
	ctx := healTestContext(t)
	d := newForkStore(t, ctx)
	d.moveWithoutHeal()
	d.requireFault()
	d.exec("SET @@SESSION.dolt_transaction_commit = 0")
	d.exec("INSERT INTO config (`key`, value) VALUES ('test.heal-dirty', 'uncommitted')")
	d.exec("SET @@SESSION.dolt_transaction_commit = 1")
	commits := func() int {
		var n int
		if err := d.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM dolt_log").Scan(&n); err != nil {
			t.Fatalf("count commits: %v", err)
		}
		return n
	}
	before := commits()

	if healed, err := schema.HealWispsShortName(ctx, d.conn); err != nil || !healed {
		t.Fatalf("explicit heal = %v, %v", healed, err)
	}
	d.requireShortNameWorks()
	if after := commits(); after != before {
		t.Fatalf("the heal made %d Dolt commit(s) with dolt_transaction_commit on", after-before)
	}
	var dirty int
	if err := d.conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM dolt_status WHERE table_name = 'config' AND NOT staged").Scan(&dirty); err != nil || dirty == 0 {
		t.Fatalf("uncommitted work in config after the heal: %d, %v; it must stay uncommitted", dirty, err)
	}
	var enabled int
	if err := d.conn.QueryRowContext(ctx, "SELECT @@SESSION.dolt_transaction_commit").Scan(&enabled); err != nil || enabled != 1 {
		t.Fatalf("the session setting after the heal = %d, %v; it must be restored", enabled, err)
	}
}

// A run killed between the drops and the rebuild ends well with the next one,
// wherever it was killed.
func TestServerKilledHealEndsWellWithTheNextRun(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"index dropped only", "ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata"},
		{"index and column dropped", "ALTER TABLE wisps DROP INDEX idx_wisps_root_metadata, DROP COLUMN metadata_root_bead_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			skipIfNoDolt(t)
			ctx := healTestContext(t)
			d := newForkStore(t, ctx)
			d.moveWithoutHeal()
			d.requireFault()
			d.exec(tc.stmt)

			if n, err := schema.MigrateUp(ctx, d.conn); err != nil || n == 0 {
				t.Fatalf("run after the kill = %d, %v", n, err)
			}
			d.requireShortNameWorks()
			d.requireWispsShapeIsAFreshStores()
		})
	}
}
