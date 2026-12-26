//go:build cgo

package beads_test

import (
	"github.com/steveyegge/beads"
	"github.com/steveyegge/beads/internal/storage/embeddeddolt"
)

// The embedded store has the change reader too.
var _ beads.ChangeReader = (*embeddeddolt.EmbeddedDoltStore)(nil)
