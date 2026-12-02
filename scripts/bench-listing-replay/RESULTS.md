# Results: bd 1.3.4 with and without the two carried patches

Run of 1 and 2 December 2026. [README.md](README.md) says what the tool does
and how the store and the call mix were made.

**Every number here is synthetic.** The store is generated. Part of its shape
is assumed. Nothing here was measured on a real deployment.

## What was compared

- **Release:** bd v1.3.4 (`7ef2fd05e`).
- **Patched:** the same release plus
  [gastownhall/beads#7643](https://github.com/gastownhall/beads/pull/7643) and
  [gastownhall/beads#8233](https://github.com/gastownhall/beads/pull/8233)
  (`1186f60c9`). Both binaries were built the same way from clean exports of
  the two commits.
- **Server:** `dolt sql-server` 2.7.3 with its default settings. bd runs in
  server mode, one process a call, as Gas City runs it.
- **1x store:** 3,000 issues (2,655 closed) and 8,325 wisps (8,145 closed, of
  which 7,258 order-run records), with 25,456 wisp labels, 1,763 issue labels,
  4,257 dependency rows and 1,005 comments.
- **10x store:** ten times the closed beads: 26,895 issues and 81,630 wisps,
  with 248,557 wisp labels. The open and in-progress beads are the same 525.
- **Mix:** 2,186 calls in 5 minutes, 26,232 an hour, 1,201 different command
  lines.

### The host, and what that does to the numbers

The host has 18 CPUs and is shared. Its load average was between 75 and 175
throughout, from other work and from this run's own phases, several of which
ran at the same time. Two things follow.

- **Read the ratios, not the absolute times.** A call's wall time here is
  several times its CPU time. CPU seconds are inflated too: the sample the mix
  comes from implies about 0.14 seconds of Dolt CPU for an average call on
  that deployment, and the release binary needed about 1.5 here.
- **bd's 10-second deadline decides what can be measured.** bd gives a query
  10 seconds between two packets from the server. With the binaries as built,
  most listings of the 10x store and the large listings of the 1x store
  crossed it and failed, with either binary. So the costs below come from a
  second pair of binaries with that one default lifted and nothing else
  changed (README, "bd's 10-second deadline"). Each table says which pair it
  used.

## In short

1. **Same beads, not always the same bytes.** Of 1,201 commands, 765 printed
   the same bytes with both binaries. The other 436 printed the same beads in
   the same order, with the entries inside a bead's `dependencies` array in
   another order. Nothing else differed.
2. **About 30% less Dolt CPU for this mix on the 1x store.** Three
   measurements agree: 28% less when the cost of each call is summed over the
   mix, and 31% and 27% less Dolt CPU for a call in the two hour replays.
3. **Narrow listings get much cheaper, wide ones do not change.** A listing
   that returns a few rows costs 28% to 76% less Dolt CPU. `bd ready --limit 0`
   and the listings of closed beads cost the same as before. After the patches
   they are about half of what is left.
4. **On the 10x store, most listings still cost several times more.** Only
   `bd show` and the listings by status that match fewer than 200 rows a table
   cost about what they cost on the 1x store. A listing by parent or by a
   metadata field costs 5 to 7 times more Dolt CPU with the patches,
   though 58% to 83% less than without them.

## 1. Same output

Every different command line of the mix, on the 1x store, with both binaries.

| Listing | Commands | Byte for byte identical | Same beads, `dependencies` entries in another order | Different otherwise |
|---|---:|---:|---:|---:|
| Tracker sync: steps of one ticket | 270 | 182 | 88 | 0 |
| Molecule lookup by root, `bd list` | 150 | 50 | 100 | 0 |
| Molecule lookup by root, `bd query` | 150 | 78 | 72 | 0 |
| Molecule lookup by parent, `bd list` | 150 | 50 | 100 | 0 |
| Molecule lookup by parent, `bd query` | 150 | 78 | 72 | 0 |
| One bead, `bd show` | 323 | 323 | 0 | 0 |
| Open and in-progress beads, `bd list` and `bd query` | 4 | 0 | 4 | 0 |
| Ready work, `bd ready --limit 0` | 1 | 1 | 0 | 0 |
| Closed beads (three listings) | 3 | 3 | 0 | 0 |
| **All** | **1,201** | **765** | **436** | **0** |

21.4 MB of output were compared. The store's tables had the same Dolt hashes
before and after, so nothing the commands did changed it.

1,053 of the commands were settled with the binaries as built. The other 148
failed there, nearly all on the 10-second deadline and mostly with the release
binary, and were compared again with the second pair of binaries.

On the 10x store a sample was compared, with the pair of binaries that has the deadline lifted: 68 commands (10 ids for each listing that takes one). 38 were byte for byte identical, 30 held the same beads with the `dependencies` entries in another order, 0 differed otherwise and 0 failed. 133 MB of output were compared, and the store's tables were unchanged afterwards.

### The one difference

bd builds a bead's `dependencies` array with `JSON_ARRAYAGG` and no
`ORDER BY`. The order of its entries is the order in which the server reads
the bead's dependency rows. The release reads them in one pass over the
dependency table. The patched bd, for a listing it answers ids-first, reads
them by the listing's ids, and the server returns them in another order. A
bead with one dependency is not affected. A bead with two or more is, which
here means a step that both has a parent and waits on another step.

In this comparison each binary printed the same bytes again on a second run,
for all 436 commands. In a separate run by hand, the patched binary printed
one of these listings in two different orders. So the order is not something
to rely on with either binary.

Who this matters to: a reader that treats `dependencies` as a set sees no
change. A reader that compares or hashes bd's JSON output, or that prints the
entries in the order given, sees one. Gas City at the commit the deployment
runs compares dependencies as a set. Upstream's own equivalence tests for
these pull requests compare them as a set too, so they pass.

## 2. Cost of each listing

One call at a time, the same command on both stores with both binaries back to
back. Dolt's CPU is the server's own CPU time during the call. Binaries: the
pair with the deadline lifted. Medians.

| Listing | Calls an hour | Rows returned, 1x / 10x | 1x release | 1x patched | Change | 10x release | 10x patched | Change |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Tracker sync: steps of one ticket (`bd list --parent=T`) | 4,680 | 10 / 10 | 1.36 | 0.97 | -28% | 11.2 | 4.75 | -58% |
| Molecule by root (`bd list --metadata-field gc.root_bead_id=R`) | 1,836 | 6 / 6 | 2.65 | 1.19 | -55% | 22.4 | 8.87 | -61% |
| Molecule by root (`bd query metadata.gc.root_bead_id=R`) | 1,836 | 4 / 4 | 1.02 | 0.26 | -75% | 7.75 | 1.31 | -83% |
| Molecule by parent (`bd list --parent R`) | 1,824 | 6 / 6 | 1.74 | 0.69 | -60% | 15.0 | 4.96 | -67% |
| Molecule by parent (`bd query parent=R`) | 1,824 | 4 / 4 | 0.95 | 0.51 | -47% | 8.34 | 2.88 | -65% |
| In-progress beads (`bd list --status=in_progress`) | 1,104 | 109 / 109 | 1.48 | 0.54 | -64% | 10.6 | 0.42 | -96% |
| In-progress wisps (`bd query status=in_progress`) | 1,104 | 30 / 30 | 0.71 | 0.17 | -76% | 4.67 | 0.21 | -96% |
| Open beads (`bd list --status=open`) | 1,104 | 416 / 416 | 1.33 | 1.15 | -13% | 9.89 | 5.71 | -42% |
| Open wisps (`bd query status=open`) | 1,104 | 129 / 129 | 0.78 | 0.34 | -55% | 4.71 | 0.49 | -90% |
| One bead (`bd show`) | 3,876 | 1 / 1 | 0.22 | 0.23 | +7% | 0.53 | 0.58 | +10% |
| Ready work (`bd ready --limit 0`) | 3,144 | 344 / 344 | 1.78 | 1.91 | +7% | 15.9 | 14.9 | -6% |
| Closed order-run records (`bd list --label=order-tracking --status=closed`) | 1,104 | 7,258 / 72,580 | 4.52 | 4.66 | +3% | 45.9 | 48.2 | +5% |
| Closed order-run wisps (`bd query label=order-tracking AND status=closed`) | 1,092 | 0 / 0 | 0.43 | 0.31 | -29% | 3.21 | 1.85 | -42% |
| Every closed bead (`bd list --status=closed --all`) | 600 | 10,800 / 108,000 | 5.67 | 5.15 | -9% | 58.5 | 62.6 | +7% |

Dolt CPU seconds for one call. Calls timed for each store and binary: 11 for the listings by ticket, root and parent, 12 for `bd show`, 8 for the other small listings, 4 for the two large listings of closed beads.

An idle server used under 1% of a CPU.

What the table shows:

- **Narrow listings, 1x store.** The listings by ticket, root and parent, and
  the listings of in-progress beads, cost 28% to 76% less Dolt CPU with the
  patches.
- **`bd ready --limit 0` does not change.** The patches answer a bounded
  `bd ready` ids-first, and an unbounded `bd list`. An unbounded `bd ready`
  keeps the release's query. It is 12% of the calls here, and its cost grows
  8 to 9 times on the 10x store although it returns the same 344 beads.
- **Listings of closed beads do not change**, and cost what they return: ten
  times the rows, ten times the cost.
- **The listing of open beads changes on one side only.** It matches 266
  issues and 150 wisps. The patches read ids first for up to 200 matches in a
  table, so the wisps side gets cheaper and the issues side keeps its cost.
- **`bd show` costs about the same**, and about twice as much on the 10x
  store with either binary.

### The 10x store

The question of the growth test: with the patches, does a listing take at
most 1.5 times as long on the 10x store as on the 1x store?

| Listing | Rows returned, 1x / 10x | Dolt CPU: release, 10x ÷ 1x | Dolt CPU: patched, 10x ÷ 1x | bd plus Dolt CPU: patched, 10x ÷ 1x | At most 1.5? | Wall: release, 10x ÷ 1x | Wall: patched, 10x ÷ 1x |
|---|---:|---:|---:|---:|---|---:|---:|
| Tracker sync: steps of one ticket (`bd list --parent=T`) | 10 / 10 | 8.2 | 4.9 | 3.33 | no | 3.6 | 3.3 |
| Molecule by root (`bd list --metadata-field gc.root_bead_id=R`) | 6 / 6 | 8.5 | 7.4 | 5.05 | no | 5.1 | 3.4 |
| Molecule by root (`bd query metadata.gc.root_bead_id=R`) | 4 / 4 | 7.6 | 5.1 | 2.24 | no | 4.5 | 2.0 |
| Molecule by parent (`bd list --parent R`) | 6 / 6 | 8.6 | 7.2 | 4.08 | no | 5.3 | 3.1 |
| Molecule by parent (`bd query parent=R`) | 4 / 4 | 8.8 | 5.7 | 3.17 | no | 3.8 | 3.3 |
| In-progress beads (`bd list --status=in_progress`) | 109 / 109 | 7.2 | 0.8 | 0.84 | yes | 4.2 | 0.7 |
| In-progress wisps (`bd query status=in_progress`) | 30 / 30 | 6.5 | 1.2 | 1.00 | yes | 2.5 | 0.9 |
| Open beads (`bd list --status=open`) | 416 / 416 | 7.4 | 4.9 | 3.26 | no | 3.9 | 2.7 |
| Open wisps (`bd query status=open`) | 129 / 129 | 6.1 | 1.4 | 1.13 | yes | 3.4 | 1.3 |
| One bead (`bd show`) | 1 / 1 | 2.4 | 2.5 | 1.35 | yes | 1.9 | 1.5 |
| Ready work (`bd ready --limit 0`) | 344 / 344 | 8.9 | 7.8 | 5.77 | no | 5.3 | 3.8 |
| Closed order-run records (`bd list --label=order-tracking --status=closed`) | 7,258 / 72,580 | 10.2 | 10.4 | 8.89 | no | 10.1 | 6.6 |
| Closed order-run wisps (`bd query label=order-tracking AND status=closed`) | 0 / 0 | 7.5 | 6.1 | 2.49 | no | 2.5 | 2.2 |
| Every closed bead (`bd list --status=closed --all`) | 10,800 / 108,000 | 10.3 | 12.1 | 10.05 | no | 8.6 | 9.4 |

Measured as the CPU of bd plus Dolt for a call, it holds for 4 of the
14 listings: the listing of in-progress beads (0.84), the listing of in-progress wisps (1.00), the listing of open wisps (1.13), `bd show` (1.35). Those are `bd show` and listings by status that
match fewer than 200 rows a table, which the patches answer ids-first. It does
not hold for the others:

- **By parent, by metadata field.** These listings return the same few rows on
  both stores, and with the patches cost 2 to 5 times more CPU on the 10x
  store. The patches removed the cost of counting, which grew with the store.
  What is left is the cost of finding the rows, and that grows with the store
  too: the parent filter matches on an expression no index serves, so it
  reads every parent-child edge, and a metadata filter reads every row's
  metadata.
- **`bd ready --limit 0`.** Unchanged by the patches (above).
- **Closed beads.** They return ten times the rows.

Wall times say the same, more noisily (the last two columns).

## 3. An hour of the mix

The replay issues the mix on the clock, with at most 9 bd processes at once.
On this host neither binary kept up with the clock, on either store: every
replay ran flat out for its hour and completed a small part of the 26,232
calls that were due. So the totals say how much CPU the host gave each
server. The numbers to compare are the calls done and the CPU for a call.

| Store | Binary | Calls done in the hour | Of them failed | Dolt CPU seconds | Dolt CPU seconds a call | Dolt CPU, % of one CPU |
|---|---|---:|---:|---:|---:|---:|
| 1x | release, as built | 1,846 | 175 | 3,450 | 1.87 | 95 |
| 1x | patched, as built | 2,405 | 160 | 3,120 | 1.30 | 86 |
| 1x | release, deadline lifted | 1,330 | 3 | 2,388 | 1.80 | 66 |
| 1x | patched, deadline lifted | 1,652 | 4 | 2,173 | 1.32 | 60 |
| 10x | release, deadline lifted | 257 | 1 | 4,424 | 17.22 | 113 |
| 10x | patched, deadline lifted | 389 | 1 | 4,269 | 10.98 | 108 |

- **1x, binaries as built:** the patched bd completed 30% more calls, with
  31% less Dolt CPU a call. About 1 call in 10 failed with the release binary
  and 1 in 15 with the patched one: nearly every listing of closed beads
  crossed the 10-second deadline.
- **1x, deadline lifted:** 24% more calls, 27% less Dolt CPU a call. (These
  two replays shared the host with the two 10x replays, so they completed
  fewer calls than the pair above.)
- **10x, deadline lifted:** 51% more calls, 36% less Dolt CPU a call. A call
  costs 8 to 10 times what it costs on the 1x store, with either binary.

Each replay left its store's tables unchanged.

### By caller

The patches change what a call costs, not how many calls a caller makes. The
mix is the same before and after: in 5 minutes, 1,304 calls from the
supervisor, 390 from the tracker sync, 312 from the control dispatchers and
180 from short gc commands. What changes is how many of them the same hour
serves:

| Store | Binary | Supervisor | Tracker sync | Control dispatchers | Short gc commands |
|---|---|---:|---:|---:|---:|
| | *due in an hour* | 15,648 | 4,680 | 3,744 | 2,160 |
| 1x | release, as built | 1,102 | 329 | 263 | 152 |
| 1x | patched, as built | 1,436 | 430 | 343 | 196 |
| 1x | release, deadline lifted | 794 | 238 | 190 | 108 |
| 1x | patched, deadline lifted | 986 | 295 | 235 | 136 |
| 10x | release, deadline lifted | 155 | 46 | 36 | 20 |
| 10x | patched, deadline lifted | 232 | 70 | 55 | 32 |

### What every call of the hour would cost

Calls an hour times the median Dolt CPU of a call (section 2), summed over the
listings. This is a sum, not a measurement.

| Store | Release: Dolt CPU seconds | Patched: Dolt CPU seconds | Change |
|---|---:|---:|---:|
| 1x | 38,075 | 27,337 | -28% |
| 10x | 324,766 | 204,685 | -37% |

After the patches, about half of the Dolt CPU on the 1x store goes to calls
the patches do not change: `bd ready --limit 0` (22%) and the two
large listings of closed beads (30%). The tracker sync's listings by
parent are the next largest (17%).

## 4. bd's 10-second deadline

With the binaries as built, on this host:

- On the 1x store, in the hour replay, 175 of the release binary's 1,846
  calls failed and 160 of the patched binary's 2,405. Nearly all were
  listings of closed beads.
- On the 10x store, one call at a time: the release binary failed all 22
  listings by ticket, root or parent that were tried. The patched binary
  failed 9 of 21: all 6 by-root `bd list`, 3 of 6 by ticket, and none of the
  6 by-root `bd query` and 3 by-parent `bd list`.

A failed call is not free. bd tries again several times before it gives up,
and the server works on each try.

How much of this a deployment would see depends on how busy its server is.
Two things do not depend on that:

- `BEADS_DOLT_POOL_READ_TIMEOUT`, bd's setting to lift the deadline, changed
  nothing in these runs. The CLI of 1.3.4 opens a server-mode store without
  reading it.
- bd keeps its circuit breaker's state in files under the temporary
  directory, keyed by server address. All bd processes that share a temporary
  directory and a server share it: once five calls fail, the next calls to
  that server fail at once for a few seconds, whoever makes them.

## Limits

- **Synthetic store.** The wisp table's size, the order-run records, the wisp
  labels and the number of tickets were measured. The rest is assumed
  (README). How many beads are open decides whether the listing of open beads
  gets cheaper.
- **Assumed split.** The calls of each caller were measured. Which commands
  the supervisor's 551 listings by status are was not.
- **Reads only.** The deployment also writes. The replay does not.
- **A busy host.** See the top.
- **Few samples for some listings.** The listings that have one command line
  each were timed 4 to 8 times a store and binary; the others 11 or 12 times.
- **10x comparison is a sample.** On the 10x store, 68 commands were compared
  (10 ids for each listing that takes one), not all 1,201.
