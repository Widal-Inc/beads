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
or a parity pass. Small-fixture filtered-tree probes cover traversal semantics. Cycle probes
have a separate 15-second bound after removing unrelated history; a deadline
is reported as incomplete and is not a recursion-error parity pass. These are shared-host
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

## Recorded small fixture

Production query source: `5eff971b13df44fe8192780b782a66342778339b`.
The bounded probe repairs are `21ad17911dd5b948da56886acd4519f0b6447469` and
`6d30f5d960480904b6820f1f2f207efe3a27e554`; they change neither production
SQL nor the completed timing samples.

All 13 complete ordered JSON snapshots match: two raw tier filters, four
classic/repository counts variants, the wisp plane, a tree-membership digest,
and five real CLI variants (default, mixed tiers, priority-sorted limit two,
status filter, another parent). Both tree walks return 124 unique IDs with
hash `55e975f6ee04169388dfe39e4f4b9e65ea94913fbaa6cadf9cfcb353433fe76b`.
Their filtered walks also match, including the six rows reachable with wisps
suppressed. Both direct-filter reference grids pass 64 × 7 comparisons.

Times are milliseconds. The recursive entry is one warmed sample; other
entries are medians of three timed calls. Changes within these noisy samples
are not proof of an improvement for every mode.

| Operation | Before | Indexed targets |
|---|---:|---:|
| Issue filter | 86.447 | 77.098 |
| Wisp filter | 101.893 | 81.711 |
| Classic counts, mixed tiers | 565.620 | 493.160 |
| Repository counts, mixed tiers | 318.073 | 242.183 |
| Classic counts, durable only | 251.761 | 291.979 |
| Repository counts, durable only | 303.267 | 243.658 |
| Wisp plane | 216.610 | 187.021 |
| Recursive tree | 50376.092 | 20475.707 |
| CLI default parent JSON | 894.757 | 795.735 |
| CLI mixed tiers, unlimited | 1007.476 | 1170.724 |
| CLI mixed tiers, sorted limit 2 | 1310.123 | 894.385 |

The recursive sample improves substantially with indexable edge joins, while
some complete CLI/counts modes are unchanged or slower in this sample. The
unchanged fallback and hydration work still scale with unrelated history.

The original control's final cycle query was cancelled after 612 seconds on
its owned server connection, after all measurements and parity snapshots had
completed. That aborted run is **not** a whole-harness pass. A separate small
control and the indexed small fixture each hit the final cycle probe's
15-second bound after removing unrelated history. The existing `UNION ALL`
cycle policy is unchanged, but runtime recursion-limit-error parity remains
unverified. The regression tests were type-checked, not executed.

Exact plans and raw outcomes: [control](parent-traversal-before-5k.txt),
[indexed targets](parent-traversal-after-5k.txt).

## Tenfold historical edges

The larger fixture has 50,000 unrelated closed-history edges per tier with
the active graph unchanged. All 12 available complete ordered JSON snapshots
match, including the five actual CLI variants. Both recursive tree probes
hit their 120-second deadlines, so historical tree result parity and completed
latency are **not** established. Their full plans still show the intended
indexed edge members on the changed source.

| Operation | Before | Indexed targets |
|---|---:|---:|
| Issue filter | 851.140 | 1285.417 |
| Wisp filter | 932.088 | 874.285 |
| Classic counts, mixed tiers | 5249.496 | 6950.345 |
| Repository counts, mixed tiers | 2158.126 | 2085.824 |
| Classic counts, durable only | 2585.600 | 2747.582 |
| Repository counts, durable only | 4033.508 | 3013.198 |
| Wisp plane | 2048.918 | 2034.991 |
| CLI default parent JSON | 797.918 | 1207.196 |
| CLI mixed tiers, unlimited | 2852.488 | 2264.316 |
| CLI mixed tiers, sorted limit 2 | 2678.564 | 2641.251 |

These results demonstrate the index plan and unchanged outputs, but do not
establish a general JSON listing speedup. Some modes are slower. Remaining
fallback, counts and hydration costs need separate profiling before projecting
live throughput. No release or deployment is authorized by these measurements.

The first control completed its SQL/storage measurements and censored tree,
then its connection replacement lost the fixture's disabled FK setting and
stopped at the historical-row insert. The probe repair restores that session
setting. Its subsequent control repeat skips the already censored tree and
completes the CLI/reference comparisons. SQL timings above use the first
control; CLI timings use that repeat, so their cache/probe ordering differs.
The indexed run completes those comparisons after its own censored tree.
Only the owned disposable server was changed; no production settings or
schema migrations were modified.

Exact plans and raw outcomes: [first control](parent-traversal-before-50k.txt),
[indexed targets](parent-traversal-after-50k.txt),
[control repeat](parent-traversal-control-50k-repeat.txt).
[Complete snapshot comparison](parent-traversal-parity.txt) and
[validation commands, binary hashes and gaps](parent-traversal-validation.txt)
provide the audit trail. No full-suite, cycle-error or completed historical-tree
parity pass is claimed.
