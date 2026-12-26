# Cheap opens, cheap listings, and "did anything change" for embedding programs

A program that embeds the library and polls the database pays for three things
on every look: opening the store, listing the issues with their labels and
edges, and finding out whether anything changed at all. This note records what
the library does about each, and why.

## Opening a store that is already current

A writable open used to ask `INFORMATION_SCHEMA.TABLES` and
`INFORMATION_SCHEMA.COLUMNS` whether tables and columns existed about a dozen
times. Dolt scans its whole catalog for each such question, so a program that
opens the database again and again paid for it every time.

This line no longer does. The open's probes ask `SHOW TABLES` (one listing,
shared by the read-only converged check through `withTableListing`) and
`SHOW COLUMNS ... LIKE` (about a millisecond, and only after the table is known
to exist: a failing statement pins a Dolt session to its old catalog snapshot,
so a probe must not be the statement that fails). The only `INFORMATION_SCHEMA`
reads left are of `schemata`, which lists databases and not tables.

`TestSecondOpenOfACurrentDatabaseAsksFewSchemaQuestions` keeps that true. It
counts the statements a second open of a current database sends to a real
server and fails when one reads `INFORMATION_SCHEMA.TABLES` or `.COLUMNS`, or
when the `schemata` reads or the `SHOW` forms grow past a bound set just above
what the open sends now.

Of the options considered, skipping the repair checks when versions look
current was rejected: it trusts a version number to vouch for a layout, and the
repairs exist for the cases where it does not. A read-only open was rejected
because the programs in question write.

The embedded store's own open and the proxied path are not changed here.

## Listing everything

A search with no limit and no id list used to read the labels of its rows 200
ids at a time, and its dependency edges the same way, one statement per batch.
When the search is the whole matching set and holds more than one batch of
rows, each relation is now read once, joined to the search's own condition
(`SELECT DISTINCT <main>.id ... <the same FROM and WHERE>`). Rows, labels, label
order and edges are unchanged. A search with a limit, or with an id list, keeps
the batched read, so it never reads the relations of rows the limit dropped.

## Did anything change

`beads.ReadChanges` (or `AsChangeReader`) runs a callback in one read
transaction and hands it:

- `TableHashes`: `dolt_hashof_table` of `issues`, `dependencies` and `labels`,
  taken with a single statement. The hash covers the working set, so an
  uncommitted change moves it.
- `SearchWispsPlane`: a read of the wisps tables alone, no-history rows
  included, never the issues table.

The wisps tables are outside the three hashes by design, so a program compares
the hashes with its last look and reads the wisps tables itself. Both reads see
one snapshot. The database-wide hash is not used, because it moves with every
table, wisps included.

Both stores that have a direct SQL connection implement it. A store reached
over the wire does not, and `ReadChanges` answers `*ErrUnsupported` there: fall
back to listing. The callback may run more than once if the store retries a
transient failure, so it must not keep results from an earlier attempt.
