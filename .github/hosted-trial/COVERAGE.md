# Offline review of hosted coverage

The observer accepts receipts computed from public values. A PR can emit
them without starting Bazel. A protected job that simply rehashes the
upload has the same problem.

`coverage_review.py` checks consistency against a **separately authenticated,
current collector record**. No such collector or evidence channel exists
here. No workflow calls the verifier. Even exit zero conveys no CI result,
release permission or equivalence decision. Keep the trial dormant and
retain every existing check, including BAZEL_REMOTE and FORK_FULL, the native
jobs and PR Risk. This review covers only the trial's same-fork PR route.

## What the gate trusts

On a same-repository pull request of this fork the PR gate does not ask for
remote execution. `pr.yml` swaps `BAZEL_REMOTE` for `FORK_FULL`, the result of
the nine `fork-full` cells, each of which runs one lane under a fresh private
Bazel and has `.github/fork-ci/full.py` and `verify.py` check the build event
stream, the executed shards and the case inventory. That is the same kind of
trust as the receipts above, not an authenticated record: `pull_request` runs
`pr.yml`, `full.py`, `verify.py` and `plan.json` from the pull request's own
merge ref, so an author who changes the verifier and the plan together can
make the cells pass. The controls are the review of every change under
`.github/fork-ci`, `.github/hosted-trial` and `.github/workflows` (the
refinery's fresh full-diff review before a merge) and the harness tests that
the `fork-full` job runs, not a protected collector. `.github/CODEOWNERS`
names only upstream's teams, which do not exist in this organization, so it
does not route these paths to a reviewer here.

## Reproduce offline

From the reviewed source root with Python 3.11 or later, run
`python3 -B .github/hosted-trial/test_coverage_review.py`. The fixtures use
synthetic identities, command hashes, traces and results. They read the
tracked BUILD files and test selectors. They supply the nine storage
additions when testing the runner component alone. Recheck actual source
discovery on the combined tree before relying on any inventory.

`test_trust_boundary` changes an execution trace and recomputes the
transport digest. The independent measurement rejects it. Replacing that
measurement also fails against the original collector pin. Giving the
forger control of **both** inputs makes the forgery indistinguishable
from consistent evidence.

For a future protected review, use an immutable copy of the reviewed
verifier and its pinned inventory files outside any PR checkout. Run with
isolated Python and no PR code, environment, tools, writable state or imports.

```sh
python3 -I .github/hosted-trial/coverage_review.py \
  --control-sha256 "$CURRENT_PROTECTED_PIN" --current "$LIVE_BINDING" \
  /collector/control.json /reports
```

Obtain the pin from a protected source. Independently resolve
`LIVE_BINDING` from current provider records as
`PR:BASE:HEAD:MERGE:TREE:TRIAL_ID:PR_RUN_ID` with full Git IDs and decimal
PR and run numbers. Both runs must be on attempt one. Deriving this value
from the control or reports would allow replay. Reject superseded pins and
runs even for the same head. The offline command cannot query live refs,
authenticate its caller or detect replay of all trust inputs together. Never grant it credentials or run a PR version of
this code as a required check.

## Collector contract

The synthetic fixture in `test_coverage_review.py` shows the complete format.
Inputs are UTF-8 JSON with unique keys and integer numeric fields. Canonical
bytes use Python `json.dumps` with sorted keys, ASCII escaping and compact
separators. All digests are lowercase SHA256. The collector must do the
following outside PR control.

1. Authenticate the repository and immutable event. Check the sender, author,
   public head and base repositories, explicit opt-in, action and eligibility.
   Resolve the current base, reviewed head, synthetic merge, ordered parents
   and tree from trusted Git objects. Confirm them at collection and again
   before using a result. Bind these to `subject`. Revoke the pin on any
   movement, rerun, cancellation or new attempt.
2. Resolve `runs` and `jobs` from authoritative workflow and runner records.
   Check workflow paths, bytes, commits, action pins, permissions, setup,
   toolchains, raw step outcomes and job conclusions. Require fresh, isolated
   standard hosted machines, measured images, a clean checkout of the exact
   merge and no private execution or result cache. The trial and ordinary
   PR runs have separate IDs. The Windows supplement belongs to the trial
   run. Measure the exact bytes of every file in `subject.sources` at the
   merge and compare against the protected verifier's `SOURCES`. Check the
   installed trial against the same pin as its template. A runner label
   supplied by the job proves nothing.
3. Derive `core_builds` and each job's `expected` map independently from the
   reviewed revision before looking at results. Include every configured
   non-test target in `go` or `other`, every shard and every selected case
   and subtest. Key each action as in `inventory()`. Pin the exact command
   and effective inputs in `command_sha256` and the configuration digest in
   `configuration`. For each case require `pass`, or an individually
   reviewed `exempt` entry for an expected platform or census skip. Never
   infer exemptions from actual skips. Check strict census reasons and
   reject unknown cases, ambiguous names, duplicates, omissions and retries
   before normalizing to maps. Empty probes establish startup only.
4. Obtain independent observations from outside the PR process. Reconcile
   invocations, configured graph, build completions, execution logs, BEP,
   XML, test logs, summaries, exit status and actual command lines. Require
   fresh execution once per selected action, including shell and package
   steps. Keep raw evidence and bind each action's `trace_sha256` to it.
   Check package binary origin, artifact contents and checksums. Derive
   `measured_sha256` from the collector's **own** canonical reconstruction
   of the job identity and actions. A PR-controlled log, result flag,
   signature over an unverified payload or BEP alone cannot supply that
   measurement. Missing independent observation blocks proof.
5. Fetch only the specified immutable artifact IDs from the matching jobs
   and attempts. Verify provider metadata, owner, expiration, archive and
   file digests independently. Stage only regular JSON files in a read-only
   directory. Reject extra entries, links and unsafe paths before staging.
   Each `<job>.json` contains `identity` and `actions`. Its exact byte hash
   is `artifact_sha256`. Each action carries its expected fields and the
   observed status, exit, attempt, run count, cache flag and trace digest.
   Pin the complete collector JSON (64 MiB maximum). Each report is limited
   to 16 MiB. The verifier handles no archives and executes no report content.

## Coverage and remaining gaps

The verifier checks all ten planned partitions (734 test actions).
Embedded combines cmd, store, HTTP and backend. Integration excludes bd_test
only with cmd-dolt present. Proxied includes all three managed-local shards.
Doltserver plus proxied and server-storage plus cmd-dolt cover the two
combined remote selections. Prewarm and repository cache maintenance are
outside the PR test graph. Verify actual transitions and flags before
claiming parity.

The pinned inventories cover 180 literal Go builds, 152 targets on each of
eight cross platforms, pure builds and startup, wasm, integration nogo, both
package gates and six ordinary Windows legs. macOS and unrelated checks
stay under their existing gates. Require independent observations for
three actions, using the exact fields in `OBSERVATIONS`.

- On the trial's Windows worker require the native amd64 Go process and
  the exact run and pass of `TestDirToFileURLWindowsDrivePathCanonical`
  in versioncontrolops. The ordinary Windows jobs omit it.
- In the trial's doltserver job verify a separate fresh invocation of
  schema_test after the normal lane. Reconcile its BEP, execution log,
  profile, test log and XML for `TestIgnoredWispReplay` alone. Verify the
  pinned Linux amd64 Dolt archive and binary, the private child SQL server,
  loopback connection and cleanup. The default CI skip cannot count.
- In the ordinary PR run require the actual `cygwin-test` step of
  `windows-make-shell`. Verify the Cygwin GNU Make host, invocation, exit
  and smoke output. An installer, a skipped step or a green parent job
  alone cannot prove execution.

Retain each raw trace with the exact job, step and run identity. Recheck
the current binding and revocation status immediately before use.

Regenerate the six name digests by running the reviewed list-only selectors
through `tools/bazel/check_shard_coverage.py`'s `listed_tests` for the two
50-shard cmd halves, 40 storage, 34 proxied and 16 server-storage shards.
Include the three shards in `cmd/bd/managed_local_shards.txt`. Hash the
canonical list of sorted name lists in shard order separately per label.
The core Go digest covers sorted literal go_library and go_binary labels.
A change to any inventory needs independent review.

Static inventories cannot establish all expanded targets, runtime cases,
legitimate skips, real platform support, resource fit or timings. The
fixtures stand in for the remaining catalog. The trial currently emits
only receipts and a diagnostic bd artifact. It lacks the protected records,
raw evidence transport and measured supplemental results. Actual hosted
coverage remains unverified and the existing local-only gate remains red.
