# Direct server-open backport

This release-line backport removes the redundant database-less connection from
`internal/storage/dolt.openServerConnection` when the requested database already
exists. The named connection proves existence. It reports `alreadyExisted=true`
and leaves both creation and fresh-bootstrap healing authority false, including
when `CreateIfMissing` is true. Project identity verification therefore still
runs before any migration. Database-name validation and the production-server
test-database guard still run before the shortcut.

Any connection failure falls through to the previous existence/creation path.
That path still owns database-not-found errors, explicit first-use creation,
creation-race arbitration, and fresh-bootstrap authority. Read-only opens still
skip migrations. Gateway routing and its session-database assertion are unchanged.

## Sources and scope

The base is `v1.3.4-widal.1`, commit
`8069698ea7c90fe81f9291296430e94f79239170`, on
`baseline/her-551-v1.3.4`. It already carries the listing fixes from upstream
[#7643](https://github.com/gastownhall/beads/pull/7643) and
[#8233](https://github.com/gastownhall/beads/pull/8233).

| Upstream work | Release-line finding and decision |
| --- | --- |
| [#6122](https://github.com/gastownhall/beads/pull/6122) | The direct-open shortcut is missing. Carry only its `dolt/store.go` changes, from `37294d4e351d4f1e401ca0809eb3ff3a3ef538fd` and review fix `d04d3ddcbb6d2fdc68e74b3ca3139d31d77f3040` (merge `f56632adcfabed7da6ed0aabe4e760066b472c46`). Update the facts comment for direct connection as another existence proof. No prerequisite cherry-picks or migrations are needed. |
| [#7592](https://github.com/gastownhall/beads/pull/7592) | The column sentinel still uses `schemaColumnExists`. Defer the guarded `SHOW COLUMNS` change; it changes schema-probe behavior. |
| [#7596](https://github.com/gastownhall/beads/pull/7596) | The release carries its `showTableExists` helper for the updated-at migration guard, but the open-path sentinel still uses `INFORMATION_SCHEMA.TABLES`. Defer rewiring the probes; the complete upstream change builds on #7592 and #7409. |
| [#7657](https://github.com/gastownhall/beads/issues/7657) | The broader 1.3.x backport request covers schema, recompute, deadline, and pool-limit changes. This patch addresses only the redundant direct-open session. |

The other portions of #6122 (proxy adoption and reusing the unit-of-work
migration pool) are deferred. In particular, this release has extra read-only,
proxied-mode, and session-database assertion behavior in the unit-of-work open;
carrying that pool reuse would require a separate compatibility review. There is
no cache, schema, timeout, release-version, or deployment change here.

Open PRs reviewed for overlap included upstream #8235 (schema-probe batching),
#6349 (open retry configuration), and fork #4 (root metadata indexing). Their
changes are separate from this shortcut.

## Reproduce the measurement

Build the unmodified base and the backport with the same release Makefile,
using `make install SKIP_UPDATE_CHECK=1 INSTALL_DIR=<private-bin-dir>
BUILD_DIR=<private-build-dir>` in each checkout. Use distinct directories and
do not install either binary over the live `bd`.

```sh
python3 scripts/bench-server-open/measure.py \
  --baseline /absolute/path/to/baseline/bd \
  --patched /absolute/path/to/patched/bd \
  --dolt /absolute/path/to/dolt \
  --work /absolute/path/to/new-fixture > measurement.json
```

The script uses Python's standard library and the existing listing replay
harness. It starts and stops its own loopback Dolt process, verifies ownership
of its listening port, rejects production ports, and scrubs the subprocess
environment. It initializes a synthetic database with one issue. It never uses
the caller's workspace or database. The work directory must be new; logs and
the stopped fixture remain there for inspection.

Five interleaved rounds of `bd show <id> --json` and `bd list --json` compare
stdout byte for byte and verify unchanged table hashes. A transparent relay
counts TCP connections (including handshake-only liveness probes), client MySQL
login packets, SQL requests (`COM_QUERY` or `COM_STMT_PREPARE`), and pings
separately. Login counts are connection attempts, not a count of successful
authentications; steady-state measurements use successful connections only.
An SQL request can contain multiple statements, so the metric counts wire
requests rather than individual SQL statements in a migration script.

The script requires one fewer login and fewer SQL requests in every patched
sample, and requires removal of `SHOW DATABASES`. It also checks missing-database
refusal without creation, foreign-project refusal, forward-schema refusal,
shared-migration consent refusal, dirty-migration refusal without changing user tables, and patched first-use
creation followed by a write. The Go regression
`TestOpenServerConnectionCreationFacts` covers the returned creation facts and
pool lifetime for first-use, normal, init-existing, and read-only opens.

These are structural measurements on a small local fixture, not a throughput
prediction for a shared or remote server. The remaining TCP liveness probe and
all schema checks are outside this change. See [RESULTS.md](RESULTS.md) for the
recorded run and validation gaps.
