package docsync

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The root-metadata index (metadata_root_bead_id, migration "root metadata")
// is used only when the query runs on a pinned transaction that carries a
// lazily verified scope. A filter built any other way falls back to the JSON
// scan and returns the same rows, so reverting one product entry point leaves
// every behavioural test green and only makes the query slow again on a large
// database. issueops/metadata_indexes_test.go and uow/metadata_index_scope_test.go
// prove the mechanism; this test pins who must use it. Each row names a
// function that must call one of the three primitives:
//
//   - installs: ScopeMetadataIndexesTransaction, which gives a pinned
//     transaction its scope (every way the stores open a read or write tx);
//   - uses: BuildIssueFilterClausesInTx, the filter builder that reads the
//     scope (every search, count, ready and descendants path);
//   - invalidates: InvalidateMetadataIndexesTransaction, which drops the scope
//     before the transaction changes branch or database.
//
// Reverting any of them (calling the scope-blind BuildIssueFilterClauses, not
// installing the scope, not invalidating it) makes the matching row fail.
type indexEntryPoint struct {
	file string // slash path from the repo root
	fn   string // "Func" or "Recv.Method" (receiver without * or type arguments)
	call string // the primitive the function must call
	n    int    // how many calls of it the function makes
}

const (
	scopeInstall = "ScopeMetadataIndexesTransaction"
	scopeUse     = "BuildIssueFilterClausesInTx"
	scopeDrop    = "InvalidateMetadataIndexesTransaction"
)

var metadataIndexEntryPoints = []indexEntryPoint{
	// Dolt server store: slice searches, the issues iterator, read and write
	// transactions, and the explicit transaction's SearchIssues.
	{"internal/storage/dolt/iter_issues.go", "DoltStore.IterIssues", scopeUse, 1},
	{"internal/storage/dolt/transaction.go", "doltTransaction.SearchIssues", scopeUse, 1},
	{"internal/storage/dolt/store.go", "DoltStore.withReadTx", scopeInstall, 1},
	{"internal/storage/dolt/store.go", "DoltStore.withReadTxLongTimeout", scopeInstall, 1},
	{"internal/storage/dolt/store.go", "DoltStore.commitWriteTxOn", scopeInstall, 1},
	// Two calls: the regular connection and, when the journal is off, the
	// separate connection for the dolt-ignored tables.
	{"internal/storage/dolt/transaction.go", "DoltStore.runDoltTransactionRecording", scopeInstall, 2},

	// Embedded store: every read and write goes through commitConn.
	{"internal/storage/embeddeddolt/store.go", "EmbeddedDoltStore.commitConn", scopeInstall, 1},

	// Shared query layer: count, ready, search and the count-carrying search.
	{"internal/storage/issueops/count.go", "countTableInTx", scopeUse, 1},
	{"internal/storage/issueops/count.go", "countByColumnInTx", scopeUse, 1},
	{"internal/storage/issueops/count.go", "countByLabelInTx", scopeUse, 1},
	{"internal/storage/issueops/search_counts.go", "runFilterSearchQueryInTx", scopeUse, 1},
	{"internal/storage/issueops/ready_work.go", "queryReadyWispIssueIDPage", scopeUse, 1},
	{"internal/storage/issueops/search.go", "searchTableInTxT", scopeUse, 1},

	// Domain layer: search, search with counts, descendants, and the unit of
	// work that opens the pinned transaction.
	{"internal/storage/domain/db/issue_search.go", "issueSQLRepositoryImpl.buildUnionSubquery", scopeUse, 1},
	{"internal/storage/domain/db/issue_search.go", "issueSQLRepositoryImpl.searchTable", scopeUse, 1},
	{"internal/storage/domain/db/issue_search_counts.go", "issueSQLRepositoryImpl.searchTableWithCounts", scopeUse, 1},
	{"internal/storage/domain/db/issue_search_counts.go", "issueSQLRepositoryImpl.runFilterSearchQuery", scopeUse, 1},
	// Two calls: the issues level and the wisps level.
	{"internal/storage/domain/db/issue_descendants.go", "issueSQLRepositoryImpl.GetDescendants", scopeUse, 2},
	{"internal/storage/uow/dolt_sql_provider.go", "doltSQLProvider.BeginTx", scopeInstall, 1},

	// Invalidation before the branch or database can change under the scope.
	{"internal/storage/domain/db/dolt.go", "doltVersionControlSQLRepository.call", scopeDrop, 1},
	{"internal/storage/uow/uow.go", "baseUOW.SwitchDatabase", scopeDrop, 1},
}

func TestRootMetadataIndexEntryPointsUseTheScope(t *testing.T) {
	root := repoRoot()
	type parsed struct {
		fns map[string]map[string]int // function -> names it calls, with counts
		err error
	}
	files := map[string]parsed{}
	load := func(rel string) parsed {
		if p, ok := files[rel]; ok {
			return p
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, filepath.FromSlash(rel)), nil, 0)
		p := parsed{fns: map[string]map[string]int{}, err: err}
		if err == nil {
			for _, decl := range file.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				name := fd.Name.Name
				if fd.Recv != nil && len(fd.Recv.List) == 1 {
					name = receiverName(fd.Recv.List[0].Type) + "." + name
				}
				calls := map[string]int{}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						switch f := call.Fun.(type) {
						case *ast.SelectorExpr:
							calls[f.Sel.Name]++
						case *ast.Ident:
							calls[f.Name]++
						}
					}
					return true
				})
				p.fns[name] = calls
			}
		}
		files[rel] = p
		return p
	}

	for _, e := range metadataIndexEntryPoints {
		p := load(e.file)
		if p.err != nil {
			t.Errorf("%s: %v", e.file, p.err)
			continue
		}
		calls, ok := p.fns[e.fn]
		if !ok {
			var have []string
			for name := range p.fns {
				have = append(have, name)
			}
			sort.Strings(have)
			t.Errorf("%s no longer declares %s (renamed or moved?): update metadataIndexEntryPoints so the function that now does this work is pinned. Functions here: %s",
				e.file, e.fn, strings.Join(have, ", "))
			continue
		}
		want := e.n
		if calls[e.call] < want {
			t.Errorf("%s: %s calls %s %d time(s), want %d, so its queries lose the root-metadata index (or a scope outlives a branch or database switch) while every behavioural test stays green", e.file, e.fn, e.call, calls[e.call], want)
		}
	}
}

// receiverName returns the type name of a method receiver: *Store, Store and
// Store[T] all give "Store".
func receiverName(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.StarExpr:
		return receiverName(x.X)
	case *ast.IndexExpr:
		return receiverName(x.X)
	case *ast.IndexListExpr:
		return receiverName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}
