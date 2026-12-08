# Indexed parent traversal on the release line

The release-line parent listing now exposes bare dependency target columns to
Dolt's existing indexes. It changes SQL construction, without a schema change,
new command, or deployment. The target is `baseline/her-551-v1.3.4`.

## Paths and prior art

The deployed source `8069698ea7c90fe81f9291296430e94f79239170` and this change's
release base `ee9e56b3dc7c047c8f5f956730103b0893fb8c5f` use the same parent
predicates. The intervening membership-index work changes metadata capability
routing, but neither the JSON list dispatch nor parent SQL semantics.

`bd list --parent <id> --json` calls the issue reader's list role, then the
classic or repository counts search. Both construct `ParentID` clauses in
`internal/storage/sqlbuild/filter.go`. This is a direct child filter, including
the established dotted-ID fallback; it does **not** run `buildDescendantsCTE`.
`bd query 'parent=<id>'` sets the same `IssueFilter.ParentID`.
`SearchWispsPlaneInTx` uses that builder with `WispsFilterTables`, and repository
`SearchWispsPlane` delegates to it. Ordinary mixed-tier searches also reuse it.

The repository's hierarchical tree uses `buildDescendantsCTE` separately. Its
edge traversal resolves only issue and wisp targets. The direct filter also
resolves external targets. The two are deliberately kept different.

[Upstream issue #6250](https://github.com/gastownhall/beads/issues/6250)
identifies the recursive wrapped target. The indexed member shape and null
precedence guards build on
[merged contributor PR #6130](https://github.com/gastownhall/beads/pull/6130),
by a3ackerman. This backport does not replace that work.
[Open contributor PR #7081](https://github.com/gastownhall/beads/pull/7081)
was reviewed first: it changes the direct embedded pretty-tree API, row-cap
behavior, and cycle policy. Those changes are outside this release-line SQL
optimization and have not been copied or superseded.

## Semantics and plans

The direct filter splits its target subquery into three `UNION ALL` members.
Each compares a bare target column to a parameter, with `type='parent-child'`.
Later target columns require earlier columns to be SQL NULL, preserving
`COALESCE` precedence on historical rows even if several targets are populated.
An empty string remains a non-NULL target. Membership through `IN` retains
existing deduplication. The dotted `LIKE` and anti-membership expression is
unchanged, including wildcard behavior and suppression by any parent-child row.

The recursive query splits each edge anchor and recursive member into issue
and wisp target lookups for each participating tier. The recursive frontier is
the outer side of `JOIN_ORDER` / `LOOKUP_JOIN`, following the upstream pattern.
Dolt 2.7.3 plans those members with `IndexedTableAccess` keyed on
`(type, depends_on_issue_id)` or `(type, depends_on_wisp_id)`, followed by issue
primary-key hydration. The anchor can also choose the equivalent existing
single-target index. The direct filter uses indexed equality members for all
three target kinds. Exact plans are in the accompanying raw logs.

The CTE retains named filter CTEs, per-level filtering, `via` markers, dotted
expansion rules, `UNION ALL`, and existing hydration/deduplication. It adds no
cycle fix: the existing stored-cycle recursion-limit error is retained.
Ordering and pagination of JSON lists remain in the existing search/page code.
The CTE itself has no SQL ordering contract; tree membership is compared after
sorting IDs and the canonical wisp copy is preserved by existing hydration.

The dotted recursive LIKE branch still scans candidates and can dominate a
large historical graph. Likewise the JSON filter's dotted alternative and count
hydration retain their existing cost. Index usage is a demonstrated plan change,
not a promise of history-independent whole-command latency.

## Reproduction

Use an owned disposable Dolt 2.7.3 server on a separate loopback port and data
directory. The harness refuses port 3307, creates a unique database, and drops
only that database on exit. All fixture IDs and content are synthetic. It never
reads a live store. A failed process may leave its owned database; remove only
that fixture through SQL.

Build the release base CLI with the canonical `make install SKIP_UPDATE_CHECK=1
INSTALL_DIR=...`, and build the changed CLI the same way. The benchmark source
can be compiled against the base's two production files with Go's `-overlay`:
`internal/storage/sqlbuild/filter.go` and
`internal/storage/domain/db/issue_descendants.go`. This preserves the same
harness, fixture, and runtime across both sides without changing the checkout.
Run each executable serially for `--edges 5000` and `--edges 50000`:

```sh
go run -tags gms_pure_go ./scripts/parent-bench \
  --port 18526 --edges 5000 --reps 3 \
  --bd /absolute/path/to/canonically-installed/bd --output .scratch/after-5000
```

The fixture has 5,000 unrelated closed-history rows and parent edges per tier,
then 50,000 per tier in the tenfold variant. Its active graph remains fixed:
120 mixed-tier edge descendants, dotted children, an edge below a dotted child,
an explicitly reparented dotted ID, an external parent, overlapping IDs across
tiers, and a diamond with duplicate traversal paths. Timestamps and dependency
IDs are deterministic for complete JSON comparisons. Seeding and statistics
collection are excluded from timings.

Raw filter, counts, wisp-plane and CLI samples use one warm-up and three timed
repetitions. The small recursive tree uses its plan/result probe, one warm-up,
and one timed sample. To bound the expensive historical control, the 50,000-edge
recursive probe uses one sample including EXPLAIN and a 120-second deadline;
any timeout is explicitly reported as incomplete, never as a completed latency
or a parity pass. Small-fixture filtered-tree and cycle probes cover semantics
without repeating those expensive historical queries. These are shared-host
measurements, not a statistical latency bound.

The harness also compares the exact old direct-filter expression against all
64 combinations of three target columns (NULL, selected parent, other parent,
empty string), across seven parent values including LIKE wildcards and a quote.
Go regression tests pin bindings, target sets, null precedence, named filters,
mixed tiers, dotted traversal, and filtered-out intermediate nodes. The opt-in
`BenchmarkParentListing` covers JSON counts and recursive trees at both history
sizes on an explicitly selected disposable benchmark server.

## Validation

The final evidence records complete ordered JSON snapshots, tree ID hashes,
plans, timings, and command outcomes. The historical branch has no Bazel binary
or BUILD targets. The attempted `bazel test` exits 127. Under the supplied
Bazel-only agent instruction, no Go test substitution or `make test` (which
invokes the branch's Go test wrapper) is run. Added Go tests and the Go benchmark
are therefore unrun in this session; affected-package vet type-checks them.
Standalone Dolt SQL and canonical CLI probes are separate end-to-end evidence.
No full-suite pass, merge, deployment, or release is claimed.
