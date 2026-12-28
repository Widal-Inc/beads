# Writing migrations against Dolt

Migration files here are **frozen once merged** (`scripts/check-migration-hygiene.sh`
check C): editing one forks fresh clones from upgraded clones through the
recorded content hash. A migration that FAILS on drifted databases cannot be
fixed forward with a new migration either, because the failing file aborts the
pass before any higher version runs. The escape hatch is a **pre-migration
repair** in Go, keyed to the pending version — see the header of
`../migration_repairs.go` and the `preMigrationRepairs` registry.

A frozen migration that is correct but too slow to finish gets the second
escape hatch: an **execution plan** in `../migration_body_plans.go`
(`migrationBodyPlans`). A plan is registered for one exact source, file name and
SHA-256, keeps the text before and after a named anchor pair byte for byte, and
replaces only what lies between with equivalent SQL (optionally after indexing
tables the frozen body itself creates and drops). The cursor row still records
the frozen file's hash, `AllMigrationsSQL` still emits the frozen bytes, and a
plan that no longer matches its file fails the step before it touches anything.
Main 0059 and its twin ignored/0015 have one (#6520): their correlated
recompute did not finish in two hours on ~14k wisp dependencies.

## Measured Dolt behaviours

These were measured against real Dolt (2.1.2 and 2.2.3) and confirmed against
Dolt/GMS source while fixing migration 0058. Each one has already cost a
redesign; they are recorded here so the next author does not re-derive them.

**DDL is not transactional across statements.** Each DDL statement implicitly
commits, so `START TRANSACTION` … `ALTER` … `ROLLBACK` leaves the table altered.
A destructive multi-statement rebuild cannot be made atomic by wrapping it. Make
each step individually guarded and resumable instead.

**A foreign key on the base column of a stored generated column is rejected —
on `ADD` *and* at `CREATE TABLE` time.**

```
Error 1105 (HY000): Cannot add foreign key on the base column of a stored
generated column.
```

The restriction is asymmetric: key-then-generated-column is accepted,
generated-column-then-key is not. That asymmetry is the only reason a table can
legitimately hold both, and it dictates the order of any rebuild. This is what
blocked 0058, whose two `ADD CONSTRAINT`s target the columns feeding
`depends_on_id`'s `COALESCE`.

**Foreign key constraint names are database-scoped, not table-scoped.** Dolt
keeps a root-wide collection and duplicate-name lookup ignores the declaring
table, so two tables cannot hold the same constraint name even transiently. A
build-alongside-and-swap rebuild cannot reuse the real constraint names on its
replacement table.

**A foreign key holds its backing index hostage.**

```
Error 1553 (HY000): can't drop index 'PRIMARY': needed in foreign key
constraint fk_wisp_dep_issue
```

Drop the foreign keys before `DROP PRIMARY KEY` and re-add them last. On the
legacy `wisp_dependencies` shape the primary key is the only `issue_id`-leading
index, so `fk_wisp_dep_issue` alone blocks the rebuild.

Another index that leads with the same column does not help when the foreign key
was added while `FOREIGN_KEY_CHECKS` was 0. Dolt records no backing index for
such a key until a statement that has to check it runs, and until then it
refuses `DROP PRIMARY KEY` on the key's table whatever else is indexed. On the
2.6.0 engine any `UPDATE` of the parent or the child table records it as a side
effect. From 2.8.0 (go-mysql-server #4151) only these statements do: an `INSERT`,
`REPLACE` or upsert into the child table, an `UPDATE` of the child that changes
a column the key names, and a `DELETE`, an upsert or a key rename on the parent.
From 2.8.0 the plain `UPDATE`s of `issues` behind `bd update`, `bd close` and
`bd claim` do not record it, and the plain insert behind `bd create` never did. So
`fk_dep_issue` and `fk_dep_issue_target` stay as 0043 left them until one of
those statements runs, for example when the store gains a dependency or deletes
or renames an issue. The pre-0053 repair's primary-key swap
(`replaceDependenciesPrimaryKeyWithID`) can meet them that way, which is why it
drops and re-adds them in the same `ALTER TABLE`.

Re-add a dropped foreign key with `FOREIGN_KEY_CHECKS` on, so that it ends up
recorded, and delete the rows it refuses first: a checked re-add fails the whole
statement over one of them. A key re-added with checks off stays unrecorded and
blocks the next `DROP PRIMARY KEY` again. The pre-0058 repair and the pre-0053
primary-key swap both delete first.

**Updating a base column rewrites a stored generated column, and therefore any
key over it.** Nulling one target column to satisfy a "exactly one target" check
recomputes a `COALESCE` generated column, which can land the row on another
row's value in a composite primary key that includes it:

```
duplicate primary key given: [w2,external:e1]
```

Normalize *after* dropping the generated column and its key, not before. (0058
normalizes before, and reaches the abort on any store whose rows collide.)

**Restore any session variable you set, in the script that set it.** Six
migrations here clear `FOREIGN_KEY_CHECKS` and restore it (0041, 0043, 0047,
0050, 0053, 0058); keep that shape. Since wy-s8ytnw the steady-state open in
`uow.openAndInitSchema` hands the pool that ran the migration straight to the
provider for live queries, so a system session variable still changed when a
script reports success leaks into ordinary queries. Pairing the SETs inside one
script is what makes the success path safe: `initSchemaAttempt` pins one session
per attempt, so both statements land on the same session, and no caller can
restore what a successful script left changed.

A script that dies *between* its SETs cannot restore anything, and the caller
does not try to. Instead, a failed attempt discards its session: both
`uow.initSchemaAttempt` and `dolt.initSchemaOnDBWithBootstrapHeal` hand it back
as `driver.ErrBadConn`, so `database/sql` closes it rather than pooling it, and
neither the retry nor a live query can reuse it (gastownhall/beads#6504). An
open that fails for good also closes its whole pool. Session cleanup
therefore splits cleanly: on failure the session is thrown away; on success the
script itself must have restored every system session variable it changed.
Keep the paired SETs. User variables (`SET @sql`, `SET @needs_add`) are
exempt: nothing outside these scripts reads one, and each assigns before it
reads.

**The `dolt` CLI is not a safe harness for guarded migrations, twice over.**
`dolt sql -f`/`-q`/piped-stdin silently no-ops `PREPARE`/`EXECUTE`-driven
`ALTER TABLE` — every guarded migration here uses exactly that shape — and
`dolt sql -q "USE db; <stmt>"` exits **0** when the statement fails, so the
schema change is refused while the exit code reports success. Verify DDL
outcomes by reading `INFORMATION_SCHEMA`, never an exit code, and test guarded
migrations through the embedded (cgo) engine, where `PREPARE`/`EXECUTE` behaves
normally. See `internal/storage/embeddeddolt/migrate_frozen_guard_convergence_test.go`.

**Moving a tracked table onto the dolt_ignored plane loses its rows on every
clone but the one that migrates.** 0062 drops versioned `events`, commits the
drop, and recreates the table ignored, refilled from a temp copy. The commit
replicates; the refill does not. A clone that pulls the migration, or clones
after it, gets the drop and an empty table, while its rows still sit in its own
history at the drop commit's first parent (gastownhall/beads#7039). A future
flip must plan the refill for every clone, not only the migrator's, and that
refill cannot live in frozen SQL: the drop commit is only findable by its
frozen message, and the old rows are only readable `AS OF` its first parent
(`dolt_commit_ancestors.parent_hash` with `parent_index = 0`; the table's
`commit_hash` column names the child). Ignored 0031 is the shape to copy: an
inert marker whose Go repair (`../events_preflip_seed.go`) does the reads and
writes, with a header comment that names the table it writes so the raw-text
dirty-table guard still sees it (`migrationSQLTouchesTable` scans comments on
purpose). Never edit the frozen drop message; the repair matches it exactly.

**An UPDATE that does not assign `updated_at` stamps it.** `issues`, `wisps`,
`routes` and `federation_peers` declare `updated_at ... ON UPDATE
CURRENT_TIMESTAMP`, so any UPDATE that changes one of their rows overwrites its
last-modified time with the migration's wall clock (#5981: 0046/0047's
`is_blocked` recompute stamped every blocked issue on upgrade). Assign it
yourself in every UPDATE of those tables, `SET is_blocked = 0, updated_at =
updated_at`, as 0059 and ignored 0015 do; an explicit assignment suppresses the
clause. `TestMigrationUpdatesOfAutoStampedTablesKeepUpdatedAt` parses both
series and fails on an UPDATE that does not.

**So does an UPDATE that only joins one of those tables.** go-mysql-server,
unlike MySQL, applies the `ON UPDATE` clause of every table a multi-table
UPDATE joins, and writes the joined row back: 0041's `UPDATE dependencies d
JOIN issues i ON i.id = d.depends_on_id SET d.depends_on_issue_id = ...`
stamped every issue a dependency points at. Assign the joined table's
`updated_at` to itself as well (`SET d.x = ..., i.updated_at = i.updated_at`),
or test the other table with `IN (SELECT id FROM issues)` instead of joining
it. The census fails on a join that does neither.

The frozen migrations that predate these rules are listed in `updatedAtGuards`
(`../migration_updated_at_guard.go`). Main 0035, 0046, 0047 and 0053 and
ignored 0007 rewrite rows of an auto-stamped table: each entry names the one
column the step rewrites (`is_blocked` or `ephemeral`). Main 0041, 0047 and
0053 and ignored 0003 and 0011 join one: each entry lists it as
`joinStamped`. The runner snapshots `(id, updated_at, <column>)` of the step's
tables, plus a fingerprint of every other column of a `joinStamped` table,
before its pre-migration repair and body. After the body, before the step's
cursor row and commit, it writes the old `updated_at` back on the rows the
body rewrote: a row whose column changed, and on a `joinStamped` table a row
whose other columns are all unchanged. A row whose column shows the body left
it alone, and whose other columns changed, keeps whatever time another writer
gave it during the step. The census also fails if a guarded step's UPDATE
assigns anything but its registered column. That registry is closed: a new
migration self-assigns instead of joining it.

## Testing

`sqlmock` statement-echo tests cannot exercise any of the above; they assert the
statements you wrote, not what Dolt does with them. Anything touching generated
columns, constraint validation, or key rebuilds needs a real-Dolt test in
`internal/storage/embeddeddolt` (`BEADS_TEST_EMBEDDED_DOLT=1`, `-tags cgo`).

Assert the resulting **shape**, not `SHOW CREATE TABLE` text. A legacy table
healed by the shipped chain keeps its original column order and its original
secondary index names, because nothing reorders columns and Dolt reuses an
existing index to back a new foreign key rather than creating a
constraint-named one. Text equality against a fresh store fails on correctly
healed databases. Compare columns, primary key, unique keys, foreign keys with
their referenced tables and actions, checks, and index coverage — see
`migrate_wisp_dep_forward_repair_test.go`.

## Release branches

A release branch takes migrations only as cherry-picks of `main`'s, and the
runner's cursor is `MAX(version)`: a migration numbered below one a database
has already applied never runs. So in each series (main and ignored), a release
branch's migrations stay a byte-identical prefix of `main`'s. Backport a
migration only at the branch's next free number, only as `main`'s identical
file, and never renumber it. Once `main` has merged a higher-numbered
migration, a fix for the release line can't be a new migration file. A Go
pre-migration repair reaches only stores whose version is still pending; for
stores already at the branch's latest version, use an open-time repair gated
by its own `migrationWorkNeeded` term, as `ensureBackfilledCustomStatusesCustomTypes`
does, and make `main`'s migration tolerate the repaired shape. RELEASING.md
("Backports") has the full recipe.


## The root-metadata index: limits we accepted

The fork's root-metadata index (a generated column `metadata_root_bead_id`
with the index `idx_<table>_root_metadata`, on `issues` and on `wisps`) was
reviewed in full. These points were found, decided and left as they are,
because each fix would change behavior and the follow-up that recorded them holds docs, tests and CI
only. Change one in a separate, reviewed change that says so.

- **The shape check is byte-exact on purpose.** `RootMetadataIndexShapeSQL`
  compares Dolt's rendering of the generated expression byte for byte, and
  `root_metadata.go` reports "incompatible shape" when a table differs after
  the `ALTER` ran. The proof must never accept a shape it did not verify, so
  it fails closed. The supported floor is Dolt 2.6.0, the version the hermetic
  tests use. When the Dolt pin moves, run `TestIgnoredWispReplay` and the
  embedded root-metadata migration tests first; if the rendering changed,
  update the expression in `RootMetadataIndexShapeSQL` and in
  `extensions/root_metadata_*.sql` together.
- **Open cost.** A converged open makes about eight more round trips than the
  base release (four statements per tier, plus `SHOW COLUMNS` on
  `wisp_dependencies` when the cursor is read). Nobody has measured it. Measure
  it, on a large database, before arguing for a cheaper proof.
- **No forward-drift guard in two helpers.** `migrationWorkNeeded` and
  `migrateUpAfterReconcile` do not refuse a database whose version is above
  `LatestVersion()`, unlike the consent and remote gates. Every caller was
  traced and refuses earlier, so a newer database never reaches them. A new
  caller must go through the gated entry points, not call them directly.
- **The down file is documentation.** `extensions/root_metadata_issues.down.sql`
  is referenced by no code, like the `migrations/*.down.sql` files, which also
  run nowhere. It has no `wisps` counterpart because a counterpart would be as
  dead; we add none.
- **Names in generic code.** The column and index are named for the
  orchestration layer's `gc.root_bead_id` metadata key. That key is the one
  workflow lookup the index serves; a generic indexed-metadata mechanism would
  be a design change and is not planned. One comment in `historyoffequiv` also
  carries the tracker id of this work as a label, not as logic.
- **Consent on upgrade.** Every existing database already at the latest schema
  version is refused until the operator consents to the index migration. This
  needs a release note when the fork cuts a release, and the note should name
  the consent step.

## The root-metadata column and Dolt before 2.8.6

Dolt before 2.8.6 has a fault: when a table that has a computed column gets a
UNIQUE index (or a column's type changes), it no longer finds that table in an
`UPDATE` that gives it a short name (`UPDATE wisps w SET w.is_blocked = ...`),
not even as a joined table. The error is 1146, `table not found: wisps`. The
fault is written into the table and stays: dropping the index does not undo it,
and a newer Dolt does not heal a table that an older one damaged. A plain
index, a new column, a dropped or renamed column do no harm.

Our computed column `metadata_root_bead_id` is such a column, and main 0073 and
ignored 0029 add a UNIQUE index to `wisps` (`uk_wisps_arrival_seq`). A store that
already had our column when those steps ran is damaged. bd itself writes the
full table name in these statements, so bd works; a program that links
upstream's beads library (gc does) writes the short form and cannot write to
such a store. A store that this bd makes from scratch runs the numbered steps
first and our column last, so only a moved store is hit.

Decided:

- **`wisps` is made anew after the numbered steps** (`wisps_short_name_heal.go`).
  In every pass that migrates, and in an explicit `bd migrate schema` even when
  no numbered step is pending, bd asks whether `wisps` is still found under a
  short name, with an `UPDATE` that matches no row. On error 1146 it drops the
  index and the column and runs the root-metadata step again, which puts the
  column last, where a new store has it. `wisps` is a table Dolt ignores, so
  nothing is committed and nothing travels to another clone. A table that is
  right costs one read of the catalog and one `UPDATE` that matches no row and
  is never written. A run killed between the drops and the rebuild finishes
  with the next one: a missing column or index is a pending root-metadata step,
  and the same pass probes again afterwards. An ordinary open of a store that
  needs no migration issues no new statement.
- **`issues` is left alone.** The numbered steps after main 66 only add columns
  to it. Making its column anew would be a durable change that travels to other
  clones. `TestIssuesGetsNoUniqueIndexOrTypeChangeAfterMain66` fails as soon as
  a numbered step after main 66 puts a UNIQUE index on `issues` or changes the
  type of one of its columns, so the next refresh from upstream notices.
