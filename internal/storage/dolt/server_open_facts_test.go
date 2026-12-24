package dolt

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/types"
)

// The direct-connect shortcut must report prior existence, even on an init
// open. Otherwise the caller skips project identity verification or grants
// fresh-bootstrap healing authority over pre-existing data (GH#4637/#5042).
func TestOpenServerConnectionCreationFacts(t *testing.T) {
	skipIfNoServer(t)
	ctx := t.Context()
	cfg := &Config{
		ServerHost:      "127.0.0.1",
		ServerPort:      testServerPort,
		ServerUser:      "root",
		Database:        uniqueTestDBName(t),
		CreateIfMissing: true,
	}

	t.Cleanup(func() { dropTestDatabase(t, testServerPort, cfg.Database) })
	db, _, facts, err := openServerConnection(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.created || facts.alreadyExisted || facts.bootstrapHeal == nil {
		t.Errorf("first-use facts = %+v, want creation with fresh-bootstrap authority", facts)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name     string
		create   bool
		readOnly bool
	}{
		{name: "normal"},
		{name: "init existing", create: true},
		{name: "read only", readOnly: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg.CreateIfMissing, cfg.ReadOnly = tc.create, tc.readOnly
			pool, _, facts, err := openServerConnection(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			if facts.created || !facts.alreadyExisted || facts.bootstrapHeal != nil {
				t.Fatalf("existing database facts = %+v, want prior existence without healing authority", facts)
			}
			if err := pool.PingContext(ctx); err != nil {
				t.Fatalf("returned pool was closed: %v", err)
			}
		})
	}
}

// Check the actual Dolt rendering of both migrated tables and the transaction
// wiring used by direct reads. A JSON fallback also returns correct rows, so
// assert the presence of the indexed predicate explicitly.
func TestRootMetadataDirectRead(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()
	filter := types.IssueFilter{MetadataFields: map[string]string{"gc.root_bead_id": "root"}}
	err := store.withReadTx(ctx, func(tx *sql.Tx) error {
		for _, tables := range []issueops.FilterTables{issueops.IssuesFilterTables, issueops.WispsFilterTables} {
			where, args, err := issueops.BuildIssueFilterClausesInTx(tx, "", filter, tables)
			if err != nil {
				return err
			}
			if !strings.Contains(strings.Join(where, " "), "metadata_root_bead_id") {
				t.Errorf("%s: canonical index not recognized: %v", tables.Main, where)
			}
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+tables.Main+" WHERE "+strings.Join(where, " AND "), args...).Scan(&n); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
