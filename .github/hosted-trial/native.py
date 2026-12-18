"""Entry point for the opt-in native observation."""
import json
import os
import subprocess
import sys

import coverage_review as review
import identity
from identity import require
import run

WORKFLOW = identity.NATIVE_WORKFLOW
WORKFLOW_SHA256 = "a2e89309912dfe046a8a79dca65a2f93dc9336332d16b6961139ddb94e504829"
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


def check_go(key, raw):
    package = "github.com/steveyegge/beads/" + PACKAGES[key]
    expected = set(CASES[key])
    events = {name: [] for name in expected | {None}}
    for line in raw.splitlines():
        row = json.loads(line)
        action, test = row["Action"], row.get("Test")
        require(row["Package"] == package and action != "fail", key)
        if action == "skip" and test:
            require(test.split("/")[0] not in expected, test)
        if test in events and action not in ("output", "pause", "cont", "attr", "bench"):
            events[test].append(action)
    require(events.pop(None) == ["start", "pass"], key)
    for name, actions in events.items():
        require(actions == ["run", "pass"], name)


def main(args):
    job = os.environ["GITHUB_JOB"]
    if args == ["check"]:
        identity.check(WORKFLOW, WORKFLOW_SHA256, WINDOWS_JOBS)
    elif args == ["execute"]:
        run.execute(job)
    else:
        command, key, *flags = args
        require(command == "go" and key in review.WINDOWS[job] and "-count=1" in flags, job)
        require(sys.platform == "win32" and run.capture("go", "env", "GOHOSTOS", "GOOS", "GOARCH")
                .splitlines() == ["windows", "windows", "amd64"], "native Windows Go")
        result = subprocess.run(["go", "test", "-json", *flags], stdout=subprocess.PIPE,
                                text=True, encoding="utf-8")
        print(result.stdout)
        result.check_returncode()
        check_go(key, result.stdout)


if __name__ == "__main__":
    main(sys.argv[1:])
