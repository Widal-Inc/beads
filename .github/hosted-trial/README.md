# Observational hosted trial

The legacy `workflow.yml` template stays dormant. The separate
[native observation](#native-coverage-observation) uses helpers here.
The experiment asks whether a cold
GitHub-hosted run can provide the missing Linux and Windows coverage on the public fork.
Keep PR, PR Risk, native platforms, docs, package checks and branch protection
in place. This observation is not the PR gate and cannot satisfy it. What the
gate requires of the Linux Bazel lanes depends on where the pull request runs:
upstream, and any pull request that is not a same-repository pull request of
this fork, still requires remote execution (`BAZEL_REMOTE`). On a
same-repository pull request of this fork, `pr.yml` replaces `BAZEL_REMOTE` with
`FORK_FULL`, the result of the nine-cell `fork-full` matrix, and only when the
Bazel call reports mode `local` and every scope switch is on; anything else
leaves the gate red. See [COVERAGE.md](COVERAGE.md#what-the-gate-trusts).

## Legacy trial review and integration

1. Apply the source component to the reviewed refresh together with its
   runner selection. Keep this directory outside the workflows directory.
   Check the complete diff, especially the checkout, setup, build flags,
   package scripts, action pins, workflow allowlist and both gates.
2. From the repository root use Python 3.11+ with PyYAML to run
   `PYTHONDONTWRITEBYTECODE=1 python3 .github/hosted-trial/test_trial.py`,
   `bash -n .github/hosted-trial/setup.sh`, and
   `actionlint .github/hosted-trial/workflow.yml`. The offline fixtures use
   synthetic results. They cross-check the inventory against tracked BUILD
   files, the historical corpus and the release catalog. Review any graph or
   manifest drift independently before changing plan.json and its two SHA256
   pins. Never regenerate the expected set from observed test results.
3. After separate approval for source integration, budget and execution,
   copy workflow.yml byte for byte to
   `.github/workflows/hosted-trial.yml` alongside the template. Review that
   change on the exact candidate. Run actionlint on the installed copy and
   the repository policy suite including
   `bazel test //scripts:scripts_test //scripts:go_test_sources_test //scripts:shell_scripts_test --config=ci --test_output=all`.
   Confirm the tests ran without required skips, then run normal repository
   gates. Check the existing workflow and action policies before enabling.
4. Only an owner should opt in, after reviewing both commits. Set repository
   variable `HOSTED_TRIAL_PR_BASE_HEAD` to the decimal PR number, full base
   SHA and full reviewed head SHA joined with single colons in that order.
   A qualifying opened, synchronized or reopened non-draft PR runs both the
   ordinary workflows and this observation. Setting the variable alone
   triggers nothing. For an existing PR, pin the reviewed next head before
   the approved synchronization. Clear the variable after the run. The
   workflow accepts only attempt one, so a failure or base change requires
   fresh review and a complete new run. Remove the installed copy when done.
5. Inspect all actual job and step conclusions, runner identities, logs,
   action pins, merge parents, tree, workflow SHA and run identity independently.
   Verify the head and base have not moved. A skipped workflow or incomplete
   evidence proves nothing. Keep publication on hold pending independent
   review, a protected collector and an explicit policy decision.

Eligibility requires Widal-Inc/beads, numeric ID 1478909940 on the event and
both PR repositories, human sender and author, and target
`release/her-710-4c21dde` (a temporary release branch: when it is replaced, change it in
`identity.py`, `workflow.yml`, `coverage_review.py` and the tests that name it,
and re-render `native-ci.yml`). PR 9, which validated release
snapshots against another base and has merged, is excluded by number. There is
no dispatch, push,
queue, tag, release, privileged trigger or input-selected checkout. Every
worker checks out the event merge at depth two without persisting credentials.
The workflow uses contents read only, no secrets, no OIDC and no remote
execution or shared build cache. It requires public downloads.

## Limits per qualifying run

| Jobs | Count | Job minutes each | Work step minutes each |
| --- | ---: | ---: | ---: |
| Preflight | 1 | 15 | 10 for probe |
| Embedded partitions and proxied | 5 | 330 | 290 |
| Core, integration, server, storage, command, pure and cross | 7 | 240 | 195 |
| Package gates | 2 | 90 | 70 |
| Native Windows drive path | 1 | 30 | 20 |
| Observer | 1 | 5 | Within job limit |

The sum is **3,530 Linux and 30 Windows runner minutes** per event, up to
15 concurrent workers. A failed preflight limits work to 20 minutes including observation.
These are timeout ceilings. They exclude the existing CI runs and queue time.
Multiple events can multiply the cost. No billing rate, quota, concurrency or
free allowance has been verified. A single diagnostic bd artifact is retained
for one day. No job downloads it.

Every Linux build VM repeats the resource and isolation checks. Require at least
two CPUs in the affinity mask, 7 GiB available RAM, 14 GB free and 250,000
free inodes on each relevant filesystem. Bazel uses a 4 GiB JVM heap limit,
two jobs and one concurrent test. Each test runs once: the setup passes no
retry option, because the repository policy suite rejects any Bazel retry
option anywhere under `.github`, and Bazel's default is a single attempt for any
target not marked flaky (the run also refuses flaky targets). Require unprivileged user and network
namespaces and a loopback-only linux-sandbox probe. Never elevate privileges
or relax isolation to get a pass. This is test network isolation. Setup,
module fetches and package scripts need public network access. Only run a
reviewed revision. Actual disk peaks, cgroup limits, image restrictions,
download availability and cold timings remain unmeasured.

The Windows worker uses a fresh hosted x64 VM with at least two CPUs and
14 GB free. It follows the ordinary Windows small-package Go setup with
cgo disabled and checks the native drive-path test via uncached Go JSON
events. The Bazel test wrapper has no Windows Dolt distribution. Windows
has no Linux network sandbox. The Linux doltserver job also runs a focused
Bazel replay against a private pinned Dolt server within its existing time
limit. See [the coverage review](COVERAGE.md) for required independent
measurements, including Cygwin in the ordinary PR workflow.

## Evidence and limits of trust

The ten test jobs compare configured rules and shard counts from cquery with
the reviewed plan. All four embedded jobs check the full union. Integration
excludes the 16-shard bd_test only because cmd-dolt is mandatory. The plan
covers 734 fresh executions. Require a matching invocation, completed target,
configuration, uncached local action, passing summary and matching XML per
shard. The five Dolt tiers also run strict skip census checks, including both
proxied targets. The manifest checks retain both halves of the command suite.
Core additionally checks equivalence, packaging and BUILD drift. Pure checks
wasm, binary startup and the selected passing Go cases separately. Cross
builds all eight platforms. Both package jobs force applicability and run the
real make targets. The fixtures cannot qualify Bazel's actual cquery, sandbox,
BEP and XML formats or prove hosted execution.

The observer checks every direct job result plus a job-specific digest of the
run binding. It has no checkout or artifact input. The digest detects accidental
mixing and provides no authentication. The PR can modify its own workflow,
scripts, results and logs. A future enforcement decision needs an independently
protected collector with authoritative job and revision records and verifiable
evidence. This observation cannot authorize a merge or satisfy BAZEL_REMOTE or FORK_FULL.

## Native coverage observation

The installed `.github/workflows/native-ci.yml` puts all Linux and Windows work in one run. It uses
the original PR selectors and requires each job directly. It satisfies neither
`BAZEL_REMOTE` nor `FORK_FULL`. Leave the legacy workflow uninstalled.
Review from the repository root with Python 3.12, PyYAML 6.0.1 and actionlint 1.7.12.

```sh
python3 -B .github/hosted-trial/render_native.py | cmp - .github/workflows/native-ci.yml
actionlint .github/workflows/native-ci.yml
python3 -B .github/fork-ci/test_full.py
python3 -B .github/hosted-trial/test_native.py
python3 -B .github/hosted-trial/test_native_selection.py
python3 -B .github/hosted-trial/test_trial.py
python3 -B .github/hosted-trial/test_coverage_review.py
```

The first leg (`cmd`) of the `fork-full` job of `pr.yml` runs the byte check and
each of these test files on every same-repository pull request, so a stale pin
fails the gate there (`fork-full` is required through `FORK_FULL`): the shard
manifests under `.github/scripts` are pinned by digest in
`coverage_review.py`, and editing one means recomputing its digest with
`test_native_selection.py`.

The renderer reads pinned PR and trial YAML.
Review the generated bytes against the digest in native.py. The selector
test independently computes all six manifest hashes from source and invokes
the real list-only scripts at both ends of each partition. Set
`NATIVE_FULL_LISTS=1` for the slower shell sweep of every shard.

There are 20 fixed jobs, up to 18 workers at once. The total timeout ceiling
is 2,540 Linux and 150 Windows minutes per eligible event, plus ordinary CI.
The preflight and final result together allow 20 minutes. The full embedded
invocation runs 189 shards in one job with a 290-minute work step. Local
runtime, disk use, sandbox support, image capabilities, concurrency and free
capacity still need measurement. A resource or setup failure stops the run.

Only a `ready_for_review` transition on a non-draft PR within the public
fork targeting the release branch named above can qualify. PR 9 is excluded
(see above).
The sender and author must be users. The sender, actor and triggering
actor must agree. Only workflow run number 1, attempt 1 qualifies.
All jobs check both values, including workers reusing a preflight result.
Opening, reopening and synchronizing a PR never start this observation.

Before an authorized comparison, independently confirm the workflow has
never run. A different ready event can consume number 1 even when every job
skips. In that case stop for review. Do not rename or recreate the workflow
or relax the guard. Open a new draft with the variable absent.
Review the exact commit and confirm the base and head still match. The
coordinator sets `NATIVE_CI_PR_BASE_HEAD` to `<number>:<base SHA>:<head SHA>`
using the decimal PR number and full lowercase commit hashes. Mark it
ready once. Confirm acquisition on run 1, attempt 1 and remove
the variable immediately. Clear it on abort too. Never toggle draft while
armed. Record the authorized run ID and reject any duplicate or stale
observation. The limit concerns this workflow only. Other workflows
may also handle ready events.

Preflight binds the workers to that run. The final job reads the exact
`needs` set, including preflight, and rejects any missing or unsuccessful
result. It has no checkout, artifact input or permissions. Each worker checks
all its step outcomes. The bd upload is diagnostic only.

Linux uses all seven original Bazel test configurations with fresh actions.
The separate server and proxied lanes cover the dolt-race selection. Server
storage and cmd-dolt cover dolt-int. The integration exclusion depends on
cmd-dolt being mandatory. Keep strict census, managed-local, manifest and
replay checks. Pure, cross and both package jobs also run. Windows uses six
native PR legs plus the drive-path case. Native Make, MSYS2 and Cygwin
must all execute. Package-wide Go selections can contain Unix-only skips.
The JSON check requires the named Windows cases to run and pass exactly
once. The generated hook check requires the System32, coreutils, Perl
status and other native children. Exactly four Perl signal children and
one nested SIGKILL status case must report their explicit Windows skips.
A missing dependency, skipped parent or additional skip under a required
case still fails.

### Inspect the diagnostic reports

Each worker uploads one `native-cases-<run ID>-<attempt>-<job>` artifact
for one day after identity validation, including on command failure when
the runner can still report. Inspect `native-cases.json` as untrusted data.
Match its job and preflight pin to the run and compare `steps` with the
provider's step outcomes. For Bazel, compare each planned cell, label,
one-based shard, BEP and XML digest to independent records. Inspect every
case status, including skips among passing tests in core and pure.
The `direct` section covers the Python-wrapped Go and Wasm invocations.
For shell and PowerShell checks, package, Make and cross builds, inspect
the corresponding step outcomes and seek separate command evidence.

Each case has a top-level Go name when recognizable, a SHA-256 of the
full UTF-8 case name and a status. Hash expected names including subtests
to compare them. Dynamic suffixes, messages, raw events, XML, logs,
credentials and caches are excluded. A null case list means missing or
unreadable evidence. An empty list means no cases were recorded. A lost
runner, cancellation or timeout can prevent upload. Treat gaps, unknown
statuses and unexplained skips as unresolved. These reports cannot
establish skip parity or authenticate execution.

### Before relying on a result

Check workflow policies and run all repository gates on that final tree.
Use a fresh first attempt on the reviewed PR head and base. Never opt in
a different revision or use a rerun to fill missing jobs.

The observation runs PR-controlled code. Even a green direct result cannot prove
a malicious PR kept the checks. A protected verifier outside PR control must
independently bind the event, installed workflow and action bytes, head,
base, merge parents, tree, run ID, attempt, runner images and step records.
Require current pins at decision time. Invalidate on head or base movement.
Compare the configured graph, all build targets, uncached test actions,
per-shard XML, skips, command lines, package results and traces as described
in [COVERAGE.md](COVERAGE.md). Confirm the private pinned Dolt process and
replay, native Windows tests and actual Cygwin smoke output. Verify ordinary
PR, macOS and PR Risk results separately. The earlier two-run offline
verifier cannot authenticate this one-run graph. Missing evidence blocks
qualification. Any future fork-only policy decision requires separate owner
review. Keep BAZEL_REMOTE, FORK_FULL and all current checks intact.
