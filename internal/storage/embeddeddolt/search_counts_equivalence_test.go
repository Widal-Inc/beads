//go:build cgo

package embeddeddolt_test

import (
	"database/sql"
	"testing"

	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
	"github.com/steveyegge/beads/internal/storage/searchcountsequiv"
)

// TestSearchCountsIDsFirstMatchesPredicateForm_Embedded runs the counts-search
// equivalence scenarios (internal/storage/searchcountsequiv) on the embedded
// engine: a bounded page answered ids-first, and the by-IDs form on its own,
// must return the predicate form's rows (#7635).
func TestSearchCountsIDsFirstMatchesPredicateForm_Embedded(t *testing.T) {
	skipUnlessEmbeddedDolt(t)
	searchcountsequiv.Run(t, func(t *testing.T) *sql.DB {
		t.Helper()
		fixture := newPristineEmbeddedDoltFixture(t, "eq")
		t.Cleanup(func() { closeEmbeddedDoltStore(t, fixture.store) })
		// Upstream opens this connection through its statement-counting
		// connector (internal/storage/sqlcount), which 1.3.4 does not have.
		// The scenarios only need a connection, so OpenSQL serves; one
		// connection at most, as upstream's helper sets, so that every
		// statement of a scenario runs in the same embedded session.
		db, cleanup, err := embeddeddolt.OpenSQL(t.Context(), fixture.dataDir, fixture.database, "main")
		if err != nil {
			t.Fatalf("OpenSQL: %v", err)
		}
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		t.Cleanup(func() {
			if err := cleanup(); err != nil {
				t.Errorf("close embedded connection: %v", err)
			}
		})
		return db
	})
}
