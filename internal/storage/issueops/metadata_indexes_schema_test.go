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
	}{
		{"issues", issueops.RootMetadataIssuesMigrationHash},
		{"wisps", issueops.RootMetadataWispsMigrationHash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, err := schema.RootMetadataMigrationSQL(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			if got := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); got != tc.hash {
				t.Fatalf("capability hash %q does not match embedded migration %q", tc.hash, got)
			}
		})
	}
}
