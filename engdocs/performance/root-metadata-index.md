# Release-line root metadata lookup index

The release-line membership lookup needs to keep the same result set as
`JSON_UNQUOTE(JSON_EXTRACT(metadata, '$."gc.root_bead_id"')) = ?` while
avoiding a JSON scan of closed history. This change is for
`baseline/her-551-v1.3.4`; it adds no command or configuration flag.

## Design and compatibility

Migration 0067 adds `issues.metadata_root_bead_id` and its secondary index.
Ignored migration 0027 independently adds the same shape to `wisps`, including
on fresh clones whose durable migration cursor arrives already current.
Each is a stored generated `VARCHAR(255)` with explicit `utf8mb4_bin`
collation and the expression `LEFT(JSON_UNQUOTE(JSON_EXTRACT(metadata,
'$."gc.root_bead_id"')), 255)`.

The bounded value is only an indexed candidate predicate. The original JSON
comparison remains as a residual predicate, so values sharing a 255-character
prefix cannot create false matches. Oversized historical strings, objects,
arrays, numbers, booleans, JSON null, absent keys, case and trailing spaces
keep their existing behavior. Has-key filters and all other metadata keys
retain their existing SQL.

At open, each store/provider reads the content hashes of migrations 67 and
27 from the two existing cursors and caches independent capability bits. A
matching version number in an unrelated release lineage cannot enable the
index: the hash must match the frozen SQL. Missing, NULL, mismatched or
unreadable hashes keep the JSON path. Transaction scopes share those bits
with the classic and repository query builders without catalog probes or
version reads during lookups. These are two extra small cursor reads at open. Checkout refreshes
or invalidates capabilities; switching a unit of work's database invalidates
them. Reopen stores after out-of-band schema changes.

The index is maintained by Dolt when metadata is inserted, replaced, merged,
updated or removed; no extra application write or schema field enters the
issue model, export or public API. DDL does not change issue timestamps.
Generated columns add storage and write work, and both index builds need a
coordinated migration window. Dolt DDL is not transactional across statements;
the separate column/index guards make replay safe after partial application.
The CLI fresh-schema bundle has a direct-DDL override for older Dolt CLIs.

Conflict resolution writes the underlying metadata and lets Dolt recompute
the generated value and its index. Both automatic field merging and row-level
`--theirs` exclude `metadata_root_bead_id` from explicit assignments: Dolt
includes it in conflict tables but rejects writes to it. Contested metadata
still requires operator resolution. Wisps remain local, ignored tables;
branch switching and issue conflict resolution do not merge their rows.
Conflict inspection omits the derived column from `ConflictRow.Fields` on
issues and wisps, including default and all-fields JSON/text output. The
underlying metadata, field order, row keys and side-existence flags remain
unchanged. A similarly named column on an unrelated table remains visible.

## Rollback

A binary rollback alone retains the generated columns and indexes. Older
conflict resolvers try to assign the generated column and can fail even when
ordinary reads and writes work. The old binary's forward-schema guard also
refuses the newer durable cursor by default. Follow the repository's normal
coordinated schema rollback procedure rather than bypassing that guard
silently; remove the generated columns before restoring an older resolver.

For a disposable fixture, the harness drops both generated columns and
indexes, removes exactly cursor rows 67 and 27, and proves old-schema JSON
lookups work again. This is evidence of the additive schema's reversibility,
not an automated production rollback command. Existing store handles must be
closed before changing schema. No release or deployment is part of this change.

## Repeatable evidence

Run only against a disposable Dolt 2.7.3 server with its own data directory,
loopback port other than 3307, and no production databases:

```sh
go run -tags gms_pure_go ./scripts/membership-bench \
  --port 18365 --server-pid <own-server-pid> --rows 100000 --reps 3 --bulk-load --relations
go run -tags gms_pure_go ./scripts/membership-bench \
  --port 18365 --server-pid <own-server-pid> --rows 100000 --reps 1 --history10x --bulk-load --relations
```

For bulk seeding, enable `local_infile` on that disposable server. Add
`--bd /absolute/path/to/bd` to measure CLI startup and command output too.
The harness creates a uniquely named database and drops it after a successful
run. An unexpected failure retains the fixture and prints its name for
inspection; finish by dropping only that owned database through SQL. It
serializes fixtures with a server advisory lock, since catalog scans can
race a concurrent fixture drop. Generated CLI workspaces remain in
`.scratch/cli-*` for inspection. It reconstructs schema 66 and ignored schema
26 from shipped SQL, seeds synthetic
issues and wisps (92% closed, eight members per root, 128 bytes of extra
metadata), upgrades through the real migration runner, replays the new DDL,
and checks prefix collisions, Unicode, absent keys, JSON null and typed
values. It also checks index updates and key removal. The history variant
keeps the active population constant and multiplies only closed history by ten.
With `--relations`, the base corpus carries 1.5 dependencies, one label and
0.1 comments per issue/wisp. Those side-table populations stay fixed in the
history variant, isolating metadata-history pressure while retaining real
hydration work. A few semantic-fixture rows supplement these populations.

It prints tree EXPLAIN plans, warmed SELECT latency, server CPU ticks,
classic and repository list/query storage-path times, migration time and
individual autocommit insert/update times before and after migration. The
list/query forms are `bd list --all --limit 0 --metadata-field
gc.root_bead_id=root-target` and `bd query --all
'metadata.gc.root_bead_id=root-target'`; full CLI startup is measured
separately when a built CLI is supplied. `bd list --all` keeps its normal
wisp suppression (eight matches), while `bd query --all` returns both tiers
(16 matches). Each command is compared with its own pre-migration output,
including every JSON field and array order when the control completes.
CLI probes keep the normal deadline. The release-line main CLI ignores the
existing pool-timeout override (follow-up `wbd-6eh`), so an unindexed control
may expire at ten seconds and exhaust its retries. Such an outcome is printed
as `TIMEOUT`, never as a passing latency or JSON comparison. Indexed CLI calls
must still succeed and return every expected member ID. When the old CLI
control completes, its full ordered JSON is compared after migration. Both
storage stacks compare complete ordered JSON under the fixture connection
without a read deadline. No application timeout default changes. CPU ticks
use Linux `/proc`; divide by the host's `getconf CLK_TCK` value for CPU
seconds. Timing on a shared host
is noisy, so compare plans and CPU as well as wall time.

## Recorded baseline

Dolt 2.7.3 on Linux, shared host; `CLK_TCK=100`. The final baseline used
100,000 durable issues and 10,000 wisps, approximately 92% closed, with
150,000/15,000 dependencies, 100,000/10,000 labels and 10,000/1,000 comments.
Three repetitions were used for each list/query path; raw SELECTs discarded
one warm-up. Times below are milliseconds; CPU is server milliseconds per
operation, derived from process ticks, so small indexed readings are coarse.

| Operation | JSON ms | Indexed ms | JSON CPU ms | Indexed CPU ms |
|---|---:|---:|---:|---:|
| Issues SELECT, median | 2613.287 | 12.277 | 3195.00 | 22.50 |
| Wisps SELECT, median | 683.985 | 7.407 | 547.50 | 20.00 |
| Classic list with counts, mean | 5568.688 | 164.975 | 5986.67 | 456.67 |
| Repository list with counts, mean | 3711.168 | 160.939 | 4796.67 | 136.67 |
| Classic query with counts, mean | 3397.390 | 96.828 | 4370.00 | 96.67 |
| Repository query with counts, mean | 3143.190 | 156.388 | 3926.67 | 140.00 |
| CLI list, mean | 1894.337 | 434.833 | 2283.33 | 63.33 |
| CLI query, mean | 1886.526 | 338.702 | 2420.00 | 100.00 |

Both table plans changed from `Table` to `IndexedTableAccess` on
`metadata_root_bead_id`, retaining the JSON residual. The old-store upgrade
through `MigrateUp` took 14.630 seconds, including cursor housekeeping in
the reconstructed legacy fixture. Both new DDLs replayed twice successfully.
Full ordered CLI JSON remained identical.

Forty individual autocommit writes per operation were measured before/after:

| Write | Before ms | After ms | Difference ms |
|---|---:|---:|---:|
| Issue insert | 15.816 | 14.736 | -1.080 |
| Issue metadata update | 10.006 | 13.156 | +3.150 |
| Wisp insert | 8.555 | 10.330 | +1.775 |
| Wisp metadata update | 7.227 | 9.206 | +1.979 |

These are short before/after samples on a shared host, not a statistical
estimate of index write cost; the negative insert difference demonstrates
noise. Raw SELECT CPU includes its warm-up; the reported median latency does not.
The generated-column/index work remains a real write/storage tradeoff.
The read plan and CPU changes are stronger evidence than a projected live
latency. No customer data or live store was used.

## Closed-history scaling

The second fixture has 928,000 durable issues and 92,800 wisps: 920,000 and
92,000 closed respectively, with the original 8,000/800 active rows retained.
Side-table populations stay at the baseline sizes. This run uses one timed
repetition per path to bound the expensive controls; raw SELECTs also have
one discarded warm-up. It is a scaling probe, not a statistical latency bound.

The real upgrade took 153.763 seconds and enabled both capabilities. Both
plans again changed from a table scan to `IndexedTableAccess`, with the JSON
residual retained. The warmed issue SELECT took 70,894.787 ms through JSON
and 4.571 ms through the index; wisps took 12,788.764 ms and 3.277 ms.
Server CPU per SELECT was 63,030/0 ms for issues and 6,410/5 ms for wisps;
the indexed issue sample fell below the CPU tick granularity, not zero work.

| Storage operation | JSON ms | Indexed ms | JSON CPU ms | Indexed CPU ms |
|---|---:|---:|---:|---:|
| Classic list with counts | 79208.151 | 366.596 | 66870 | 330 |
| Repository list with counts | 33458.758 | 107.500 | 46840 | 210 |
| Classic query with counts | 17863.031 | 60.546 | 26150 | 60 |
| Repository query with counts | 16281.366 | 68.577 | 24990 | 70 |

Both unindexed CLI controls exhausted their default read retries: list after
32,272.646 ms and query after 32,615.039 ms. These are failed controls, not
successful command latencies; their complete pre-migration JSON is unavailable.
The separate timeout-configuration defect is tracked in `wbd-6eh`.
Indexed CLI list completed in 363.354 ms (40 ms server CPU) with eight
expected IDs; query completed in 304.191 ms (110 ms CPU) with all 16 IDs.
Full ordered JSON parity passed for both storage stacks. CLI JSON parity
passed on the baseline corpus; the history corpus has only the indexed CLI
ID check because its pre-migration commands timed out.

Forty autocommit writes per operation gave these history-fixture means:

| Write | Before ms | After ms | Difference ms |
|---|---:|---:|---:|
| Issue insert | 27.949 | 14.608 | -13.341 |
| Issue metadata update | 22.934 | 11.096 | -11.838 |
| Wisp insert | 31.760 | 17.027 | -14.733 |
| Wisp metadata update | 22.467 | 8.873 | -13.594 |

The negative differences show the limitations of this short before/after
write sample on a shared host. They do not establish that the index is free
or improves writes. The harness verifies write and key-removal correctness;
a controlled long-duration throughput experiment would be needed to isolate
small write overhead. Both new DDLs replayed twice, timestamps were
preserved, and rollback restored generic capabilities and historical-value
semantics. The complete history run exited zero.

Replay, metadata updates and key removal, oversized-value preservation,
unchanged migration timestamps and the final old-schema rollback all passed
on the history fixture.

## Validation and provenance

The production implementation is at
`ff1d5118fcde5eb81513e8f663d4adb7e3f1e493`. The history probe, including
oversized stored values, bounded seed batches and explicit control-timeout
handling, is at
`f445b6f7d6425659b8ec7a1712db821ecbbe1dbe`; it changes no
production query or migration code. The graph baseline was measured with the
former, and the history run with the latter. The final documentation head and exact
handoff SHA are recorded on the work bead.

Available local validation:

- Canonical build/install passed, including the server-only build used by CLI
  probes: `CGO_ENABLED=0 make install SKIP_UPDATE_CHECK=1 INSTALL_DIR="$PWD/.scratch/bin"`.
  The update check is disabled because this task targets the release branch,
  rather than `origin/main`; it does not disable build or lint checks.
- `go vet -tags gms_pure_go` passed for `internal/storage/sqlbuild`,
  `issueops`, `domain/db`, `uow`, `dolt`, `embeddeddolt`, and the benchmark.
  This type-checks the added tests; it does not execute them.
- The full pinned v2.10.1 lint wrapper passed with zero findings:
  `PATH="$PWD/.scratch/bin:$PATH" BD_LINT_NEW_FROM_MERGE_BASE=origin/baseline/her-551-v1.3.4 make ci-pr-lint`.
  Formatting, native lint (28 seconds) and Windows cross-lint (231 seconds)
  passed. An earlier Windows package-loading attempt exceeded five minutes;
  the complete wrapper passed on retry. Every code commit also passed the
  repository's pre-commit lint hook.
- Migration hygiene and `git diff --check` passed.
- Disposable Dolt probes executed the real schema, generated-column/index
  DDL, both storage query stacks and the built CLI. They checked old schemas,
  unrelated migration identities, DDL replay, complete ordered CLI JSON,
  metadata writes and key removal, case/collation, null/type/long-value
  semantics, timestamps and rollback.

Unrun or incomplete gates remain explicit:

- `bazel test //... --config=ci` could not start: this host has no `bazel`,
  and the historical release branch has no Bazel BUILD files. The supplied
  Bazel-only agent rule prohibits substituting the branch's `go test` wrapper,
  so neither the Go test suites nor `make test` were run. Added Go tests are
  ready for the release branch's normal CI runner.
- Full proxied-server process startup and a live deployment were not benchmarked.
  The repository query path was exercised against the disposable SQL server;
  full CLI probes used direct server mode. CI and independent refinery review
  remain required before merge.

Validation outputs: [local gates](root-metadata-index-validation.txt).

Raw evidence: [100k fixture log](root-metadata-index-100k.txt) and
[10x closed-history log](root-metadata-index-history10x.txt).

Separate CLI deadline evidence: [unindexed timeout trace](root-metadata-index-timeout.txt),
tracked as `wbd-6eh` and reported to the mayor. This branch contains no fix
for that configuration defect.


## Conflict writeback repair evidence

The resolver repair is commit
`ac8116ef103509887845d276548a4e2356e5df8b`. It changes neither migration
SQL nor query routing. The previously measured lookup plans and timings
above are historical evidence; this repair was validated at the merge
writeback boundary rather than by repeating the large performance fixtures.

A standalone probe against four fresh full-schema embedded databases passed
automatic resolution, manual `theirs`, `theirs` when the root is unchanged,
and `ours`. Each scenario required a real issue conflict before calling the
production resolver and zero live conflicts afterward. It checked the
expected title, metadata and generated value, then used `FORCE INDEX` on
both issues and local wisps to check lookup, update and key removal. The
probe uses the pinned embedded driver v2.2.0, matching the independent
reviewer's failing reproduction; it does not use a live SQL server.

Affected-package vet passed and type-checked the new unit and opt-in
persistence tests. The pinned lint wrapper passed formatting, native lint
and Windows lint with zero findings (6, 87 and 107 seconds respectively),
and the commit hook passed. Migration hygiene and diff checks passed.
Commands and probe output are appended to the
[validation log](root-metadata-index-validation.txt).

The new Go tests were not executed in this repair session. The attempted
Bazel command exited 127 because Bazel is absent, and this historical branch
has no BUILD targets. The supplied Bazel-only agent rule prohibits the
branch's Go test wrapper, so `make test` remains unrun here. The refinery
must execute `TestEmbeddedRootMetadataIndexConflictResolution` with
`BEADS_TEST_EMBEDDED_DOLT=1`, the new versioncontrolops guards and its
applicable final gates. No test-suite pass, deployment or release is claimed.

## Conflict inspection compatibility repair

The conflict-row builder now excludes the generated root-index column for
issues and wisps, including accepted table-name casing variants. Actual
metadata stays visible and the writeback exclusions above remain intact.
The presentation tests compare indexed and unindexed rows, default/all-fields
JSON and text, and retain agreeing, differing, absent and deleted-side cases.
The existing real persistence test also checks inspection before resolution.

The independent reviewer's real embedded control reproduction was adapted to
require complete `GetConflictRows` equality before and after the exact shipped
migration. Both returned differing fields `title metadata updated_at`, and
the complete API rows matched. A fresh full-schema probe also passed all four
existing conflict-resolution modes and both tiers' index maintenance. The
canonical CLI was exercised as a separate process on real conflicts with
agreeing and differing roots. All eight combinations of default/all-fields
and text/JSON passed: conflict identity remained present, metadata remained
visible when requested or differing, and the derived field was absent.
The final pinned lint wrapper passed formatting, native and Windows checks with
zero findings (5, 55 and 5 seconds). The canonical embedded-capable install,
affected-package vet, migration hygiene and diff checks passed.

These are standalone production probes and static checks. The added Go tests
and `make test` remain unrun under the supplied Bazel-only agent rule: the
attempted Bazel command exited 127 because Bazel is absent, and this historical
release branch has no BUILD targets. The refinery must run
`TestBuildConflictRowRootMetadataIndexPreservesPresentation`,
`TestConflictOutputRootMetadataIndexCompatibility`, the explicitly enabled
embedded conflict test, and its applicable final gates. Prior full-suite
limitations remain separate; no all-green suite result is claimed.
Commands, results and retained probe paths are in the
[validation log](root-metadata-index-validation.txt).
