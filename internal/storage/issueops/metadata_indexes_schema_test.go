package issueops_test

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/steveyegge/beads/internal/storage/issueops"
	"github.com/steveyegge/beads/internal/storage/schema"
)

func TestRootMetadataCapabilitiesMatchFrozenMigrationIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, hash string
		ignored    bool
	}{
		{"0067_index_root_metadata.up.sql", issueops.RootMetadataIssuesMigrationHash, false},
		{"0027_index_root_metadata.up.sql", issueops.RootMetadataWispsMigrationHash, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var text string
			var err error
			if tc.ignored {
				text, err = schema.IgnoredMigrationSQL(tc.name)
			} else {
				text, err = schema.MigrationSQL(tc.name)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); got != tc.hash {
				t.Fatalf("capability hash %q does not match embedded migration %q", tc.hash, got)
			}
		})
	}
}
