# bench-listing-replay

This directory exists only on Widal Inc's patch branch of bd. The branch
carries two upstream pull requests that are still open,
[gastownhall/beads#7643](https://github.com/gastownhall/beads/pull/7643) and
[gastownhall/beads#8233](https://github.com/gastownhall/beads/pull/8233), on
top of a bd release. Both change how a listing computes its per-row counts
(labels, dependencies, comments): a listing that returns few rows reads the
ids first and then computes the counts for those ids only.

`replay.py` tests that change on a store shaped like a small Gas City
deployment, with the bd calls Gas City was seen to make there. It answers
three questions:

1. **Same output.** Does every listing print the same bytes with the bd
   release and with the patched bd?
2. **Cost per listing.** What does each listing cost in wall time, in CPU of
   the bd process, and in CPU of the Dolt server?
3. **Dolt's CPU.** How much CPU does the Dolt server use over a timed replay
   of the call mix?

It asks them twice: on the store as measured, and on a store grown to ten
times as many closed beads.

**Every number this tool prints is synthetic.** The store is generated, and
part of its shape is assumed (see below). The results say how the two
binaries compare on that store. They do not say what a real deployment will
measure.

[RESULTS.md](RESULTS.md) holds the results of the last run.

## What is measured and what is assumed

The shape comes from one measurement of a small Gas City deployment on bd
1.3.4 (30 November 2026), whose service machine ran at full CPU.

Measured there, and reproduced exactly:

| Count | Value |
|---|---:|
| Rows in the wisps table | 8,325 |
| Closed order-run records among them (2,324 closed the day before, 4,934 on the day) | 7,258 |
| Wisp labels | 25,456 |
| Tickets whose steps the tracker sync lists | 270 |
| Orders | 21 |

Assumed, because the measurement does not give it:

| Assumption | Value |
|---|---:|
| Beads in the issues table ("a few thousand") | 3,000 |
| Tickets that are still open | 70 of 270 |
| Steps under the tickets | 2,160 (2 to 20 a ticket) |
| Workflows, each with 2 durable and 4 ephemeral steps | 150, of which 30 open |
| Other work beads | 120, of which 40 open |
| Order runs in flight | 21 |
| Mail and other runtime wisps | 446, of which 69 open |

`python3 replay.py shape` prints the row counts these give. The 1x store has
2,655 closed, 266 open and 79 in-progress issues, and 8,145 closed, 150 open
and 30 in-progress wisps.

Two of these assumptions decide a result, so read the results with them in
mind:

- The patched bd reads ids first only when a listing matches at most 200 rows
  in a table. A listing of open beads matches 266 issues and 150 wisps here:
  the issues side keeps its old cost, the wisps side gets the new one. With
  fewer than 200 open issues both sides would get it.
- How a store's cost splits between the two tables follows from how many
  labels, dependencies and comments each holds. Only the wisp labels were
  measured.

Descriptions and notes are made-up prose. Their length is set so that a
listing of every closed bead of the 1x store is about as large as the measured
one (8.6 MB).

The store's event tables are empty: no listing reads them. The rows are
loaded with SQL into the schema `bd init` creates, and `bd recompute-blocked`
then sets the `is_blocked` flags. Content hashes are made up, so this is a
store to read from, not one to write through.

### The grown store

`--closed-scale 10` adds nine more copies of the closed beads: older, under
tickets and workflows of their own. Open and in-progress beads stay as they
are. Nothing added is a child of a bead of the 1x store, so a listing that
asks for one ticket's steps or one workflow's steps returns the same rows on
both stores. That is what makes the two stores comparable: the question is
whether such a listing costs the same when the store around it is ten times
as large.

## The call mix

One 5-minute sample of the deployment's bd processes, by the caller that
started them:

| Caller | bd processes in 5 minutes | Commands |
|---|---:|---|
| Gas City supervisor | 1,304 | `bd show` (323); molecule lookups by `--metadata-field gc.root_bead_id=` and by `--parent`, each as a `bd list` and a `bd query` (about 430); listings by status |
| Tracker sync | 390 | `bd list --parent=<ticket> --all --include-ephemeral ... --limit 0`, one per ticket |
| Control dispatchers | 312 | `bd ready --include-ephemeral --limit 0`, and a listing of every closed bead about every 6 seconds |
| Short gc commands | about 180 | molecule lookups like the supervisor's |

The per-caller totals are the measured ones. The exact arguments are the ones
Gas City builds for these reads at the commit the deployment ran. The split
inside a caller is assumed where the sample names the commands but not their
counts: the supervisor's 551 listings by status are six commands in equal
shares (open, in progress, and closed order-run records, each as a `bd list`
and a `bd query`), and the molecule lookups are half by root and half by
parent. `python3 replay.py mix` prints every command with its count.

The mix only reads. The deployment also writes (orders create and close their
records all day), and the replay leaves that out so that the store stays the
same for both binaries.

## How to run it

It needs Linux, Python 3.10 or later (tested with 3.12), a `dolt` binary and the two `bd`
binaries to compare. It uses only the standard library. Build both binaries
the same way, from clean checkouts of the two commits:

```bash
make build BUILD_DIR=/path/to/bin/baseline   # in a checkout of the release
make build BUILD_DIR=/path/to/bin/patched    # in a checkout of the patch branch
```

Then, with `W` a new work directory, `B` and `P` the two binaries and
`T=scripts/bench-listing-replay/replay.py`:

```bash
python3 $T build   --work $W --dolt $(command -v dolt) --store s1  --bd $B
python3 $T build   --work $W --dolt $(command -v dolt) --store s10 --bd $B --closed-scale 10 --from s1
python3 $T compare --work $W --dolt $(command -v dolt) --store s1  --baseline $B --patched $P
python3 $T compare --work $W --dolt $(command -v dolt) --store s10 --baseline $B --patched $P --ids-per-listing 20
python3 $T timing  --work $W --dolt $(command -v dolt) --stores s1,s10 --baseline $B --patched $P
python3 $T replay  --work $W --dolt $(command -v dolt) --store s1  --bd $B --label baseline
python3 $T replay  --work $W --dolt $(command -v dolt) --store s1  --bd $P --label patched
python3 $T replay  --work $W --dolt $(command -v dolt) --store s10 --bd $B --label baseline
python3 $T replay  --work $W --dolt $(command -v dolt) --store s10 --bd $P --label patched
python3 $T report  --work $W
```

`build` takes a few minutes for the 1x store and longer for the grown one.
`replay` runs for `--minutes` (60 by default), plus the time its last calls
need. Every measuring phase serves a copy of the store of its own and removes
it afterwards, so phases can run side by side: give each a `--port` of its
own, and run several `timing --lane N` to sample more commands in the same
time. The tests start no bd and no Dolt:

```bash
python3 -m unittest discover -s scripts/bench-listing-replay
```

### Binaries built for different schemas

A bd built from a newer main than the release has more schema migrations,
and once it has migrated a store the release refuses that store. To compare
the two anyway, give each the same rows in the schema it was built for:
build the stores with the release, then let the newer bd migrate a copy of
each, the way an existing store is upgraded (`bd migrate schema`). `upgrade`
checks that every data table still holds as many rows:

```bash
python3 $T upgrade --work $W --dolt $(command -v dolt) --store h1  --from s1  --bd $N
python3 $T upgrade --work $W --dolt $(command -v dolt) --store h10 --from s10 --bd $N
```

`compare` and `replay` then take the store that fits each binary. `timing`
can time a third binary alongside the two it compares, on stores of its own:
`--reference $B --reference-stores s1,s10` next to `--stores h1,h10`.
`timing --probes` also times the `PROBES` commands, bounded pages of two
listings the mix runs unbounded, which are not part of the mix.

### bd's 10-second deadline

bd gives a query 10 seconds between two packets from the server. A query that
takes longer fails with `i/o timeout`, bd tries again, and after five failures
its circuit breaker fails the call. On a host that is busy with other work, a
query's wall time is several times its CPU time, and the listings of the grown
store cross that deadline with either binary. Nothing can then be measured
except that they fail.

bd has an override for this (`BEADS_DOLT_POOL_READ_TIMEOUT`), and the tool
sets it. In our runs it changed nothing on bd 1.3.4: the CLI opens a
server-mode store without reading it. To measure costs on that release, build
a second pair of binaries with that one default lifted and nothing else
changed. In each of the two checkouts:

```bash
sed -i -e 's/defaultPoolReadTimeout  = 10 \* time.Second/defaultPoolReadTimeout  = 30 * time.Minute/' \
       -e 's/defaultPoolWriteTimeout = 10 \* time.Second/defaultPoolWriteTimeout = 30 * time.Minute/' \
       internal/storage/dolt/store.go
grep -c '30 \* time.Minute' internal/storage/dolt/store.go   # 2
make build BUILD_DIR=/path/to/bin/baseline-lifted           # or patched-lifted
```

Say which binaries a result comes from. A cost measured without the deadline
is the cost of a call that bd as released may not let finish.

`compare --retry <earlier compare-<store>.json>` keeps the commands an earlier
comparison settled and runs only the ones that failed there, for example with
the second pair of binaries.

## What each phase does

**compare** runs every different command line of the mix (1,201 of them) with
both binaries and compares standard output by length and SHA-256, and the exit
codes. A command whose output differs is run again with both binaries, and
sorted into one of two kinds:

- *dependency order only*: the two outputs hold the same beads in the same
  order, and differ only in the order of the entries inside a bead's
  `dependencies` array. bd builds that array with `JSON_ARRAYAGG` and no
  `ORDER BY`, so its order is whatever order the server reads the dependency
  rows in, and the two ways of computing a listing's counts read them
  differently. Upstream's own equivalence tests compare that array as a set.
- *different*: anything else.

It also says how often each binary printed the same bytes on its second run,
and checks that the store's tables are the same before and after, by Dolt's
table hashes.

**timing** runs one call at a time. Each command runs on every store with both
binaries back to back, in an order that rotates, so that whatever else the
host is doing at that moment weighs on all of them alike. For each call it
records wall time, the CPU time of the bd process, and the CPU time the Dolt
server used meanwhile. With nothing else talking to that server, that is the
call's own cost. A listing that takes minutes a call gets fewer rounds
(`--class-seconds`, `--min-rounds`).

**replay** issues the mix on the clock: each call starts when it is due, or as
soon as one of the workers is free if that is later. At most 9 bd processes
run at once, as on the deployment. No call starts after the replay's time is
up, so a binary that cannot keep up completes fewer calls. Dolt's CPU is the
server's own CPU time (user plus system, from `/proc`) between the first call
and the last, the way it was measured on the deployment: CPU seconds divided
by elapsed seconds.

## Reading the numbers

- CPU seconds are the sturdy numbers. Wall time on a busy host mostly says how
  busy the host was.
- "Dolt CPU, % of one CPU" is CPU seconds over elapsed seconds. A server with
  several CPUs can go past 100%.
- When a replay falls behind, compare CPU per completed call, not totals.
- The report's "Dolt CPU an hour of the mix would need" is a sum (calls an
  hour times the median cost of a call), not a measurement.

## It never touches a live store

bd finds its workspace from the directory it runs in, and in a git worktree it
falls back to the main checkout's `.beads`. Run from inside a checkout whose
`.beads` is a live store, a bare `bd` would act on that store. So every bd
this tool starts gets:

- an environment built from nothing (no `BEADS_*` or Dolt setting of the
  caller is inherited), with usage metrics off;
- an explicit `BEADS_DIR` inside the work directory, and the server's host
  and port (`BEADS_DOLT_SERVER_HOST`, `BEADS_DOLT_SERVER_PORT`): without a
  port bd falls back to its default one, where a live Dolt may listen;
- a temporary directory inside the work directory, because bd keeps its
  circuit breaker's state under the temporary directory, in files every bd
  on the host would share;
- a working directory outside every git repository (`--neutral-cwd`, or a new
  temporary directory). The tool refuses a directory inside a repository.

Each phase starts its own `dolt sql-server` on a free port, refuses ports 3306
and 3307, and waits until the process it started holds the listening socket
(read from `/proc`), so it cannot talk to another server that took the port.
Before it measures anything it asks bd for the store's first ticket and checks
a reference that only a synthetic store holds.
