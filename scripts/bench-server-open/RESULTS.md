# Direct-open measurement, 6 December 2026

The fixture used Dolt **2.7.3**, one synthetic issue, and five interleaved
baseline/patched runs per command. The baseline was
`8069698ea7c90fe81f9291296430e94f79239170` (`v1.3.4-widal.1`). Both binaries
were built with `make install`, the release Makefile's `gms_pure_go` tag, and
private build/install directories. No timeout defaults were changed.

Every sample had the following counts:

| Command | Build | TCP connections | MySQL login attempts | SQL requests | `SHOW DATABASES` | MySQL pings |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| `show <id> --json` | baseline | 3 | 2 | 38 | 1 | 2 |
| `show <id> --json` | patched | 2 | 1 | 36 | 0 | 2 |
| `list --json` | baseline | 3 | 2 | 24 | 1 | 2 |
| `list --json` | patched | 2 | 1 | 22 | 0 | 2 |

The eliminated session accounts for `SHOW DATABASES` and the MySQL driver's
`SELECT @@max_allowed_packet`. The remaining TCP-only connection is the
pre-existing server liveness probe; this patch does not change it. These
request counts include driver SQL and exclude pings, authentication packets,
and disconnects. They are not estimates of total shared-server throughput.

All twenty measured commands succeeded. For each command, every stdout was
byte-identical across both binaries and all repetitions. The hashes of the
fixture's user-data tables were unchanged after the read workload.

The same isolated server also passed these checks:

- Missing-database reads failed without issuing `CREATE DATABASE` with either binary.
- A mismatching local project identity was refused by both binaries.
- Both binaries refused a schema cursor ahead of the binary.
- With the cursor regressed and uncommitted user edits present, both binaries
  refused a writable open without shared-migration consent. Explicit
  `migrate schema` then reached and preserved the dirty-table refusal, without
  changing user-data table hashes.
- The patched binary initialized a separate missing database and then created
  an issue there successfully.

The harness stops its own Dolt process on success or failure. No live database,
release, or deployment was changed.

## Validation and limits

`make ci-pr-lint` passed: gofmt plus the native and Windows non-CGO lint passes,
both with **0 issues**. `git diff --check` and Python compilation passed.
The isolated run used the command in [README.md](README.md), with distinct
private baseline and patched binaries and a fresh `--work` directory.

The supplied contributor instructions permit only Bazel test execution, but
`bazel test //internal/storage/dolt:all --config=ci` could not run because
`bazel` is not installed. This release base also has no Bazel definitions;
its `make test` still calls the prohibited legacy Go-test runner, so it was
not executed. The added `TestOpenServerConnectionCreationFacts` and the existing
Go regression suites were **not executed**. The lint pass type-checked the Go
test source; it is not evidence that those tests ran. CI and independent review
remain required before merge.

The work bead and PR handoff record the full validated head SHA, commands,
binary checksums, and retained raw measurements. Timing is deliberately not
used as evidence: this small fixture and its counting relay establish the
per-open structural saving, not production latency or CPU savings.
