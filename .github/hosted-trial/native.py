"""Entry point for the opt-in native observation."""
import json
import os
import subprocess
import sys

import coverage_review as review
import identity
import observations
from identity import require
import run

WORKFLOW = identity.NATIVE_WORKFLOW
WORKFLOW_SHA256 = "45d91f237270427f611acc4de76eef8c60c3223725a5eb31f66adcb1bebe2eb0"
WINDOWS_JOBS = (identity.WINDOWS, *review.WINDOWS)

# Keep package-wide commands intact. Some tests are Unix-only, so demand
# native passes for the Windows contracts even when the package succeeds.
PACKAGES = {
    "liveness": "cmd/bd",
    "worktree-remove": "cmd/bd",
    "doltversion": "internal/doltversion",
    "dbproxy-server": "internal/storage/dbproxy/server",
    "doc-freshness": "scripts",
    "text-eol": "scripts/gitattributespolicy",
    "preflight": "scripts",
    "prebuilt": "scripts",
    "hook-and-fallback": "cmd/bd",
    "benchmark-env": "scripts/repro-dolt-prod-timeouts",
}
CASES = {
    **review.REQUIRED,
    "doltversion": ["TestResolveCompletesWindowsExeExtension"],
    "dbproxy-server": ["TestExternalDoltServer_DSN"],
    "doc-freshness": ["TestDocFreshnessDoesNotRequirePython"],
    "text-eol": ["TestRepositoryTextPolicyKeepsLFWithAutoCrlf"],
    "preflight": ["TestPRPreflightSupportsGitHubCLIWithoutClosingIssuesReferences"],
}


# These exact signal boundaries unconditionally skip on Windows. In
# particular, absence of Perl or coreutils is never an allowed skip.
HOOK = "TestGeneratedHookTimeoutProcessBoundary/"
PERL = HOOK + "real_Perl_supervisor_preserves_argv_and_status/"
WINDOWS_SKIPS = {
    HOOK + "real_Perl_supervisor_refuses_with_a_chained_gate",
    HOOK + "real_Perl_supervisor_stops_bd_and_the_child_it_waits_on",
    HOOK + "real_Perl_supervisor_kills_a_bd_that_survives_TERM",
    HOOK + "real_Perl_supervisor_forwards_signals_to_bd's_process_group",
    PERL + "death_by_SIGKILL_is_reported_as_137",
}
WINDOWS_PASSES = {
    HOOK + "backend_selection",
    HOOK + "positive_timeout_values",
    HOOK + "shell_options_preserve_argv_and_status",
    HOOK + "POSIX_sh_preserves_argv_and_status",
    HOOK + "reserved_statuses_are_backend_scoped",
    HOOK + "deadline_with_a_chained_gate_refuses",
    HOOK + "real_coreutils_timeout_refuses_with_a_chained_gate",
    HOOK + "real_coreutils_timeout_refuses_with_a_chained_gate/pre-push",
    HOOK + "real_coreutils_timeout_refuses_with_a_chained_gate/pre-commit",
    HOOK + "real_coreutils_timeout_stops_bd_and_the_child_it_waits_on",
    HOOK + "Windows_checkout_rejects_System32_timeout",
    PERL.rstrip("/"),
    PERL + "success_continues",
    PERL + "3_is_preserved",
    PERL + "other_status_is_preserved",
    PERL + "124_is_preserved",
    PERL + "142_is_reported_as_a_timeout",
}


def check_go(key, raw):
    package = "github.com/steveyegge/beads/" + PACKAGES[key]
    expected = set(CASES[key])
    allowed = WINDOWS_SKIPS if key == "hook-and-fallback" else set()
    if allowed:
        expected.update(WINDOWS_PASSES)
    events = {name: [] for name in expected | allowed | {None}}
    for line in raw.splitlines():
        row = json.loads(line)
        action, test = row["Action"], row.get("Test")
        require(row["Package"] == package and action != "fail", key)
        if action == "skip" and test and test not in allowed:
            require(key != "hook-and-fallback" and test.split("/")[0] not in expected, test)
        if test in events and action not in ("output", "pause", "cont", "attr", "bench"):
            events[test].append(action)
    require(events.pop(None) == ["start", "pass"], key)
    for name, actions in events.items():
        require(actions == ["run", "skip" if name in allowed else "pass"], name)


def main(args):
    job = os.environ["GITHUB_JOB"]
    if args == ["check"]:
        identity.check(WORKFLOW, WORKFLOW_SHA256, WINDOWS_JOBS)
    elif args == ["execute"]:
        run.execute(job, observe=observations.record)
    elif args == ["report"]:
        observations.report(job, PACKAGES)
    else:
        command, key, *flags = args
        require(command == "go" and key in review.WINDOWS[job] and "-count=1" in flags, job)
        require(sys.platform == "win32" and run.capture("go", "env", "GOHOSTOS", "GOOS", "GOARCH")
                .splitlines() == ["windows", "windows", "amd64"], "native Windows Go")
        result = subprocess.run(["go", "test", "-json", *flags], stdout=subprocess.PIPE,
                                text=True, encoding="utf-8")
        observations.record(key, result.stdout)
        result.check_returncode()
        check_go(key, result.stdout)


if __name__ == "__main__":
    main(sys.argv[1:])
