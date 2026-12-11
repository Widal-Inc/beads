# OpenTelemetry Data Model

Last reviewed: 2026-12-08

Freshness source: `internal/telemetry/`, `cmd/bd/command_telemetry.go`,
`internal/storage/dolt/store.go`, `internal/storage/dolt/transaction.go`,
`internal/compact/haiku.go`, `cmd/bd/find_duplicates.go`, and hook execution
code under `internal/hooks/`.

Reference for Beads' instrumented spans and metrics. The signals are separate:

1. **Span** (→ stdout/console only, when `OTEL_TRACES_EXPORTER=console`; the legacy `BD_OTEL_STDOUT=true` translates to that — no remote/OTLP trace backend is wired) with full structured attributes
2. **Metrics** (counters, histograms and gauges) aggregate operations. Export requires a configured OTLP metrics endpoint or the console selector; no remote destination is installed merely by enabling telemetry. VictoriaMetrics is one supported OTLP receiver.

Not every span has a matching metric: hooks and duplicate detection are
span-only. The tables below distinguish registered instruments from those
whose values are actually recorded.

Telemetry is hard opt-in: nothing is emitted unless `BD_OTEL_ENABLED=true` is set (a legacy `BD_OTEL_*` variable also activates it); standard `OTEL_*` variables on their own do not.

All command spans automatically carry `bd.command`, `bd.version`, `bd.args` from startup context; `bd.actor` is added after actor resolution.

---

## Metric Naming Convention

OTel SDK names use **dot notation** internally. Prometheus-compatible backends (VictoriaMetrics, Prometheus) export these as **underscore-separated** names, appending type suffixes:

| Code name (SDK) | Exported name (Prometheus/VM) |
|-----------------|-------------------------------|
| `bd.storage.operations` | `bd_storage_operations_total` |
| `bd.storage.operation.duration` | `bd_storage_operation_duration_ms` |
| `bd.storage.errors` | `bd_storage_errors_total` |
| `bd.issue.count` | `bd_issue_count` |
| `bd.db.retry_count` | `bd_db_retry_count_total` |
| `bd.db.lock_wait_ms` | `bd_db_lock_wait_ms` |
| `bd.db.circuit_trips` | `bd_db_circuit_trips_total` |
| `bd.db.circuit_rejected` | `bd_db_circuit_rejected_total` |
| `bd.ai.input_tokens` | `bd_ai_input_tokens_total` |
| `bd.ai.output_tokens` | `bd_ai_output_tokens_total` |
| `bd.ai.request.duration` | `bd_ai_request_duration_ms` |

---

## Event Index

| Event | Category | Status |
|-------|----------|--------|
| `bd.command` | CLI | ✅ Implemented |
| `storage.<Method>` | Storage (direct) | ✅ Implemented |
| `storage.<Role>.<Method>` | Storage (issueops surface) | ✅ Implemented |
| `dolt.*` | Dolt Backend | ✅ Implemented |
| `doltserver.*` | Server Lifecycle | 🔲 Roadmap (Tier 1) |
| `hook.exec` | Hooks | ✅ Implemented (span only) |
| `anthropic.messages.new` | AI | ✅ Implemented |

---

## 1. Identity Hierarchy

### 1.1 Instance

The OTel resource identifies the process. It combines service defaults, host
and process detectors, then environment-provided resource attributes. The
working directory is not an instance identifier supplied by this setup.

| Attribute | Type | Description |
|---|---|---|
| `host.name` | string | Host detector's hostname |
| `service.name` | string | `bd` by default; configurable through `OTEL_SERVICE_NAME` |
| `service.version` | string | Version passed at telemetry initialization |
| `process.*` | mixed | Process detector attributes |

### 1.2 Command

Each `bd` command execution generates a span with full context.

| Attribute | Type | Source |
|---|---|---|
| `bd.command` | string | Subcommand name (`create`, `list`, `show`, etc.) |
| `bd.version` | string | Current bd version string |
| `bd.args` | string | Arguments with secret-flag values and DSN userinfo scrubbed |
| `bd.actor` | string | Actor identity — set after actor resolution (may lag span start) |

---

## 2. CLI Command Events

### `bd.command.<name>`

Emitted once per `bd` subcommand execution. Anchors all subsequent events for that command. The span name is `bd.command.` + command name (e.g. `bd.command.create`).

| Attribute | Type | Description |
|---|---|---|
| `bd.command` | string | Subcommand name |
| `bd.version` | string | bd version |
| `bd.args` | string | Full arguments passed to command, scrubbed via `scrubArgsForTelemetry` (secret-flag values and DSN userinfo redacted) |
| `bd.actor` | string | Actor identity (set after actor resolution) |

---

## 3. Storage Events

Core storage operations and the guarded issueops role methods are instrumented:
decorators in `internal/telemetry/` emit `storage.<Method>` and
`storage.<Role>.<Method>` spans (e.g. `storage.IssueReader.Ready`,
`storage.ReadyClaimer.ClaimNext`, `storage.Sweeper.Sweep`), feeding the same
`bd.storage.*` metrics with `db.operation` as the label. Capability methods
such as version control and history pass through the storage wrapper; Dolt
operations have their own `dolt.*` spans. The tables below are representative
examples, followed by the instrumented operation inventory.

### `storage.CreateIssue`

Emitted when an issue is created.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"CreateIssue"` |
| `bd.issue.type` | string | Issue type (`task`, `epic`, `merge-request`, etc.) |
| `bd.actor` | string | Actor creating the issue |

### `storage.UpdateIssue`

Emitted when an issue is updated.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"UpdateIssue"` |
| `bd.issue.id` | string | Issue ID being updated |
| `bd.update.count` | int | Number of fields being updated |
| `bd.actor` | string | Actor updating the issue |

### `storage.GetIssue`

Emitted when an issue is retrieved.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"GetIssue"` |
| `bd.issue.id` | string | Issue ID being retrieved |

### `storage.SearchIssues`

Emitted when searching for issues.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"SearchIssues"` |
| `bd.query` | string | Search query string |
| `bd.result.count` | int | Number of results returned |

### `storage.GetReadyWork`

Emitted when querying for ready work.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"GetReadyWork"` |
| `bd.result.count` | int | Number of ready issues returned |

### `storage.GetBlockedIssues`

Emitted when querying for blocked issues.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"GetBlockedIssues"` |
| `bd.result.count` | int | Number of blocked issues returned |

### `storage.RunInTransaction`

Emitted when executing a transaction.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"RunInTransaction"` |
| `db.commit_msg` | string | Commit message |

### Naming rule and complete inventory

Every storage span is named `storage.` + the operation name, and carries that
same bare name in the `db.operation` attribute
(`internal/telemetry/storage.go`, `InstrumentedStorage.op`). The sections above
detail the highest-traffic spans; the rest follow the identical shape, so they
are inventoried here rather than repeated.

There are two families.

**Direct storage operations** — `storage.<Method>`, one per instrumented method
(72 spans):

```
AddDependency AddIssueComment AddLabel CloseIssue CloseIssueChecked
CountDependencies CountDependents CountEvents CountIssueComments CountIssues
CountIssuesByGroup CreateIssue CreateIssues DeleteIssue GetAllConfig
GetAllEventsSince GetBlockedIssues GetConfig GetDependencies
GetDependenciesWithMetadata GetDependencyTree GetDependents
GetDependentsWithMetadata GetEpicsEligibleForClosure GetEvents GetIssue
GetIssueByExternalRef GetIssueComments GetIssueCommentsPage GetIssuesByIDs
GetIssuesByLabel GetLabels GetLocalMetadata GetProvenanceByRef
GetProvenanceEvents GetReadyWork GetReadyWorkWithCounts GetStatistics
IterAllEventsSince IterBlockedIssues IterDependenciesWithMetadata
IterDependentsWithMetadata IterEvents IterIssueComments IterIssues
IterReadyWork IterWisps ListWisps MergeMetadata MergeSlotAcquire
MergeSlotCheck MergeSlotCreate MergeSlotRelease RecordProvenanceEvent
RemoveDependency RemoveLabel ReopenIssue RunInIssueLifecycleTransaction
RunInTransaction SearchIssueIDs SearchIssues SearchIssuesWithCounts SetConfig
SetLocalMetadata SlotClear SlotGet SlotSet UnclaimIssue UnclaimIssueIfAssignee
UpdateIssue UpdateIssueChecked UpdateIssueType
```

**Issueops role operations** — `storage.<Role>.<Method>`, emitted when a caller
goes through the guarded issueops surface instead of calling storage directly
(43 spans):

```
BatchApplier.ApplyBatch BatchCloser.CloseBatch BatchCreator.CreateBatch
BlockingAnnotator.AnnotateBlocking Bootstrapper.Bootstrap Commenter.AddComment
Counter.Count Counter.CountByGroup CycleDetector.DetectCycles Deleter.Delete
DependencyEditor.AddDependencies DependencyEditor.RemoveDependency
EdgeReader.ReadEdges GraphCounter.CountEdges InitVerifier.VerifyIdentity IssueClaimer.Claim
IssueOperations.Close IssueOperations.Create IssueOperations.Reopen
IssueOperations.Update IssueReader.Get IssueReader.List IssueReader.Ready
IssueRelations.Related Memories.Forget Memories.List Memories.Recall
Memories.Remember MetadataCAS.CompareAndSetKey Querier.Query
ReadyClaimer.ClaimNext ReadyCounter.CountReady Releaser.Release
StatsReporter.AssigneeStats StatsReporter.Stats Sweeper.Sweep
TreeWalker.WalkTree VersionReconciler.ReconcileVersion
VersionReconciler.RecordedVersion WorkspaceConfig.GetSetting
WorkspaceConfig.ListSettings WorkspaceConfig.SetSetting
WorkspaceConfig.UnsetSetting
```

The two families do **not** double-count. The role decorators wrap the
*uninstrumented* store (`InstrumentedStorage.IssueLifecycle` calls `Unwrap()`
before wrapping), so one logical operation through the issueops front door emits
its role span only — not a second `storage.<Method>` span beneath it. A create
via issueops is one `storage.IssueOperations.Create`; a create via direct
storage is one `storage.CreateIssue`. Counters and duration histograms are
therefore comparable across both paths.

---

## 4. Dolt Backend Events

**Shared attributes**: every `dolt.*` SQL span carries the fixed attribute set from `doltSpanAttrs()` — `db.system` (string, `"dolt"`), `db.readonly` (bool, whether the store is read-only), and `db.server_mode` (bool, currently always `true`). The tables below list only each span's additional attributes.

### `dolt.query`

Emitted for each SQL read query via `queryContext()`.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"query"` |
| `db.statement` | string | SQL statement (first 300 bytes plus an ellipsis when truncated) |

### `dolt.exec`

Emitted for each SQL write statement via `execContext()`.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"exec"` |
| `db.statement` | string | SQL statement (first 300 bytes plus an ellipsis when truncated) |

### `dolt.query_row`

Emitted for single-row queries via `queryRowContext()`.

| Attribute | Type | Description |
|---|---|---|
| `db.operation` | string | `"query_row"` |
| `db.statement` | string | SQL statement (first 300 bytes plus an ellipsis when truncated) |

### `dolt.commit`

Emitted for DOLT_COMMIT operations. Carries only the shared `doltSpanAttrs()` (see the note at the top of this section) — the commit message does not appear on this span. It is recorded as `db.commit_msg` on the `storage.RunInTransaction` / `storage.RunInIssueLifecycleTransaction` spans.

### `dolt.push`

Emitted for DOLT_PUSH operations. The span name is `dolt.push`, or `dolt.force_push` for force pushes.

| Attribute | Type | Description |
|---|---|---|
| `dolt.remote` | string | Remote being pushed to |
| `dolt.branch` | string | Branch being pushed |

### `dolt.pull`

Emitted for DOLT_PULL operations.

| Attribute | Type | Description |
|---|---|---|
| `dolt.remote` | string | Remote being pulled from |
| `dolt.branch` | string | Branch being pulled |

### `dolt.merge`

Emitted for DOLT_MERGE operations.

| Attribute | Type | Description |
|---|---|---|
| `dolt.merge_branch` | string | Branch being merged |
| `dolt.conflicts` | int | Conflict count (set when conflicts are detected) |

### `dolt.merge_with_strategy`

Emitted for `bd vc merge --strategy` merges (pinned-connection merge/resolve/commit sequence).

| Attribute | Type | Description |
|---|---|---|
| `dolt.merge_branch` | string | Branch being merged |
| `dolt.merge_strategy` | string | Conflict-resolution strategy |

### `dolt.branch`

Emitted for DOLT_BRANCH operations.

| Attribute | Type | Description |
|---|---|---|
| `dolt.branch` | string | Branch name |

### `dolt.checkout`

Emitted for DOLT_CHECKOUT operations.

| Attribute | Type | Description |
|---|---|---|
| `dolt.branch` | string | Branch being checked out |

---

## 5. Dolt Server Events (Roadmap — not yet implemented)

`internal/doltserver/` has no OTel imports. The events below are planned for Tier 1.

### `doltserver.start` *(planned)*

| Attribute | Type | Description |
|---|---|---|
| `port` | int | Port server is listening on |
| `data_dir` | string | Path to Dolt data directory |
| `pid` | int | Process ID of server |

### `doltserver.stop` *(planned)*

| Attribute | Type | Description |
|---|---|---|
| `pid` | int | Process ID of stopped server |
| `reason` | string | Stop reason (`graceful`, `forced`, `idle_timeout`, `crash`) |

---

## 6. Hooks Events

### `hook.exec`

Emitted for hook execution. **Span only** — no metric counters or histograms exist for hooks. Duration aggregation is a Tier 3 roadmap item.

| Attribute | Type | Description |
|---|---|---|
| `hook.event` | string | Event type (`create`, `update`, `close`, `delete`, etc.) |
| `hook.path` | string | Absolute path to hook script |
| `bd.issue_id` | string | ID of triggering issue |

Stdout/stderr are added as span **events** (not attributes):
- `hook.stdout` event: `output` (string, truncated), `bytes` (int, original size)
- `hook.stderr` event: `output` (string, truncated), `bytes` (int, original size)

---

## 7. AI Events

Emitted by the compaction engine (`bd compact`) via `internal/compact/haiku.go`, and by duplicate detection (`bd find-duplicates --method ai`) via `cmd/bd/find_duplicates.go`. Both use the Anthropic SDK with Anthropic-compatible credentials from `ANTHROPIC_API_KEY`, `MINIMAX_API_KEY`, or `ai.api_key`.

> **Note**: Only `compact/haiku.go` records to the `bd.ai.*` OTel metric instruments. `find_duplicates.go` records token counts and duration as span attributes only.

### `anthropic.messages.new`

One span per compaction or duplicate-detection request. Compaction retries
share that request's span. The `bd.ai.operation` attribute distinguishes the
two callers.

| Attribute | Type | Description |
|---|---|---|
| `bd.ai.model` | string | Model used (e.g. `"claude-haiku-4-5"`) |
| `bd.ai.operation` | string | `"compact"` or `"find_duplicates"` |
| `bd.ai.input_tokens` | int | Input tokens consumed |
| `bd.ai.output_tokens` | int | Output tokens generated |
| `bd.ai.attempts` | int | Number of attempts, including retries (`compact` only) |
| `bd.ai.batch_size` | int | Candidate pairs evaluated (`find_duplicates` only) |
| `bd.ai.duration_ms` | float | Request duration in ms (`find_duplicates` only; `compact` records the `bd.ai.request.duration` metric instead) |

**Retry policy** (compact only; `find_duplicates` makes a single unretried call): exponential backoff, up to 4 attempts (1 initial + up to 3 retries, `maxRetries = 3`), on HTTP 429, 5xx, and network timeout errors.

---

## 8. Metrics Reference

| Metric (code name) | Type | Labels | Status |
|--------|------|--------|--------|
| `bd.storage.operations` | Counter | `db.operation` | ✅ Implemented |
| `bd.storage.operation.duration` | Histogram (ms) | `db.operation` | ✅ Implemented |
| `bd.storage.errors` | Counter | `db.operation` | ✅ Implemented |
| `bd.issue.count` | Gauge | `status` | ✅ Implemented |
| `bd.db.retry_count` | Counter | — | ✅ Implemented |
| `bd.db.lock_wait_ms` | Histogram | — | 🔲 Registered, not recorded |
| `bd.db.circuit_trips` | Counter | — | ✅ Implemented |
| `bd.db.circuit_rejected` | Counter | — | ✅ Implemented |
| `bd.db.serialization_errors` | Counter | — | ✅ Implemented |
| `bd.write_retries_total` | Counter | `type` (`serialization` \| `connection`) | ✅ Implemented |
| `bd.db.post_tx_commit_dropped` | Counter | — | ✅ Recorded when the SQL transaction landed but its Dolt history commit was abandoned after retries |
| `bd.db.ignored_tx_fresh_pool` | Counter | — | ✅ Recorded when an ignored-table transaction needs a dedicated connection pool |
| `bd.db.conn_acquire_ms` | Histogram | — | ✅ Implemented |
| `bd.db.pool_wait_count` | Counter | — | ✅ Implemented |
| `bd.db.pool_wait_ms` | Histogram | — | ✅ Implemented |
| `bd.db.pool_open` | Observable gauge | — | ✅ Open connections, from `sql.DB.Stats()` |
| `bd.db.pool_in_use` | Observable gauge | — | ✅ Connections in use |
| `bd.db.pool_idle` | Observable gauge | — | ✅ Idle connections |
| `bd.db.pool_max_open` | Observable gauge | — | ✅ Configured maximum open connections |
| `bd.claim_verify_lost_total` | Counter | `op` (`claim` \| `unclaim` \| `guarded-update` \| `ready-claim`) | ✅ Implemented |
| `bd.claim_verify_recovered_total` | Counter | `op`, `outcome` | 🔲 Registered, not recorded |
| `bd.ai.input_tokens` | Counter | `bd.ai.model` | ✅ Implemented (compact only) |
| `bd.ai.output_tokens` | Counter | `bd.ai.model` | ✅ Implemented (compact only) |
| `bd.ai.request.duration` | Histogram (ms) | `bd.ai.model` | ✅ Implemented (compact only) |

---

## 9. Recommended Indexed Attributes

```
host.name, service.name, service.version, bd.command, bd.version, bd.actor, db.operation, db.statement,
bd.issue.id, bd.issue.type, hook.event, hook.path, bd.ai.model, bd.ai.operation
```

---

## 10. Configuration and Backend

Environment variables, backend compatibility, Dolt system tables, and roadmap are documented in [otel-architecture.md](otel-architecture.md) to avoid duplication.

Key variables: `BD_OTEL_ENABLED=true` (master switch) plus the standard SDK vars — `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`, `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT`, `OTEL_TRACES_EXPORTER`/`OTEL_METRICS_EXPORTER=console`, `OTEL_SDK_DISABLED`. The legacy `BD_OTEL_METRICS_URL`/`BD_OTEL_LOGS_URL`/`BD_OTEL_STDOUT` trio is deprecated but still honored: each is translated to its `OTEL_*` equivalent with a stderr deprecation warning (commit `1cf7490c7`, #3859).

---

## Appendix: Source Reference Audit

Reviewed against release baseline
`ee9e56b3dc7c047c8f5f956730103b0893fb8c5f`. Source symbols below replace
line numbers from an older main-branch snapshot. This is a source review;
it does not claim that an exporter or remote telemetry backend was exercised.

### Instrument registration and recording

| Signal group | Registration and recording source |
|---|---|
| `bd.storage.*`, `bd.issue.count` | `internal/telemetry/storage.go`: `WrapStorage`, `op`, `done`, `GetStatistics`; issueops decorators in the same directory share these instruments. |
| `bd.db.retry_count`, `bd.db.serialization_errors`, `bd.write_retries_total` | `internal/storage/dolt/store.go`: instrument `init` and retry paths. |
| `bd.db.lock_wait_ms`, `bd.claim_verify_recovered_total` | Registered in `store.go`; no recording call on this release line. |
| `bd.db.circuit_trips`, `bd.db.circuit_rejected` | Registered and recorded in `store.go` circuit-breaker paths. |
| `bd.db.post_tx_commit_dropped` | Registered in `store.go`; recorded by post-transaction commit handling there and in `issue_operations_tx.go`. |
| `bd.db.ignored_tx_fresh_pool` | Registered in `store.go`; recorded in `transaction.go`. |
| `bd.db.conn_acquire_ms`, `bd.db.pool_wait_count`, `bd.db.pool_wait_ms` | Registered in `store.go`; recorded in `transaction.go`. |
| `bd.db.pool_open`, `bd.db.pool_in_use`, `bd.db.pool_idle`, `bd.db.pool_max_open` | `store.go`: `registerPoolGauges` callbacks read `sql.DB.Stats()`. |
| `bd.claim_verify_lost_total` | Registered in `store.go`; recorded in `claim_verify.go` and `issues.go`. |
| `bd.ai.input_tokens`, `bd.ai.output_tokens`, `bd.ai.request.duration` | `internal/compact/haiku.go`: `initAIMetrics` and `callWithRetry`. Duplicate detection records span attributes instead. |

Paths without a directory in this table are under `internal/storage/dolt/`.

### Span and attribute sources

| Span | Source |
|---|---|
| `bd.command.<name>` | `cmd/bd/command_telemetry.go`: `commandSpanAttrs` and `startCommandSpan`; actor is added after resolution in `cmd/bd/main.go`. |
| `storage.<op>`, `storage.<Role>.<Method>` | `internal/telemetry/storage.go`: `op` prefixes the operation and adds `db.operation`; role decorators supply their own operation names. |
| `dolt.query`, `dolt.exec`, `dolt.query_row` | `store.go`: `queryContext`, `execContext`, `queryRowContext`; `spanSQL` truncates SQL, `doltSpanAttrs` supplies shared attributes. |
| `dolt.commit` | `store.go`: `commitWorkingSet`; shared attributes only. |
| `dolt.push`, `dolt.force_push`, `dolt.pull` | `store.go`: `PushRemote`, `PullRemote`; remote and branch attributes. |
| `dolt.branch`, `dolt.checkout` | `store.go`: `Branch`, `Checkout`; branch attribute. |
| `dolt.merge`, `dolt.merge_with_strategy` | `store.go`: `Merge`, `MergeWithStrategy`; branch, conflict and strategy attributes as described above. |
| `hook.exec`, `hook.stdout`, `hook.stderr` | `internal/hooks/hooks_unix.go` and `hooks_otel.go`: execution span and output events. |
| `anthropic.messages.new` | `internal/compact/haiku.go`: `callWithRetry`; `cmd/bd/find_duplicates.go`: duplicate-detection request span. |

Paths without a directory in this table are under `internal/storage/dolt/`.
