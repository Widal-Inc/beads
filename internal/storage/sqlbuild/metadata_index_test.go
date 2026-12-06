package sqlbuild

import (
	"reflect"
	"strings"
	"testing"

	"github.com/steveyegge/beads/internal/types"
)

func TestRootMetadataIndexKeepsJSONSemanticsAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name, key          string
		enabled, wantIndex bool
	}{
		{"old schema", "gc.root_bead_id", false, false},
		{"known key", "gc.root_bead_id", true, true},
		{"case sensitive key", "GC.root_bead_id", true, false},
		{"other key", "sample.key", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tables := IssuesFilterTables
			tables.RootMetadataIndex = tc.enabled
			value := strings.Repeat("界", 300)
			where, args, err := BuildIssueFilterClauses("", types.IssueFilter{MetadataFields: map[string]string{tc.key: value}}, tables)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(strings.Join(where, " AND "), "metadata_root_bead_id = LEFT(?, 255)"); got != tc.wantIndex {
				t.Fatalf("index=%v want %v: %v", got, tc.wantIndex, where)
			}
			if where[len(where)-1] != "JSON_UNQUOTE(JSON_EXTRACT(metadata, ?)) = ?" {
				t.Fatalf("lost residual JSON predicate: %v", where)
			}
			want := []any{`$."` + tc.key + `"`, value}
			if tc.wantIndex {
				want = append([]any{value}, want...)
			}
			if !reflect.DeepEqual(args, want) {
				t.Fatalf("args = %#v, want %#v", args, want)
			}
		})
	}
}
