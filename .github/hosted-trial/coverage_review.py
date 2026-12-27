"""Offline consistency check. Run with -I from a protected checkout only."""
import argparse
import hashlib
import json
from pathlib import Path
import re

ROOT = Path(__file__).resolve().parents[2]
REPO = "Widal-Inc/beads"
REPO_ID = 1478909940
PLAN = "880a5435ebee1f07765dc2ccff446585996765646bd5cd0acdd6434e2360e772"
TRIAL = "0319c5b6c0452091bbf16df393b70ad2715bbacc24c06eda344380ce28103773"
PR = "25f2d9360262ce21eecab393779dd1f0fe3cbb38eb648eab242d334e12b44845"
# Pins in the protected verifier, independent of the PR and collector inputs.
SOURCES = {
    ".github/hosted-trial/workflow.yml": TRIAL,
    ".github/hosted-trial/identity.py": "991f2ec32249806ccbf8e8381674daf140319bb4b0d4fa20aeeaa65c88507edf",
    ".github/hosted-trial/run.py": "68adbf0574ab39b910aa9277ba48dc0e4eb7ddb0a56f0ef7a3587ec6815dc8af",
    ".github/hosted-trial/verify.py": "6a894c57d9b7d29f172d69a56889abc3d3e6db067ebda999515a9a272207756b",
    ".github/hosted-trial/setup.sh": "cd0d089cbb7ea68e6821d424c6dcd0767b100df62f4b95946076128008917905",
    ".github/workflows/pr.yml": PR,
    "tools/bazel/dolt.bzl": "a95329f5131a74db23143331ed310be744cbe03ab974a67d86414026f42a598d",
    "tools/bazel/test_env.sh": "8bb3e5f57e2d8816753a4e0e9f08be5d64e51b89bde61d0d799f3bf04e1dd3d0",
}
CONFIGS = {
    "test": "ci", "integration": "integration", "doltserver": "doltserver",
    "cmd": "embedded", "store": "embedded", "http": "embedded", "backend": "embedded",
    "proxied": "doltserver-proxied", "server-storage": "doltserver-integration",
    "cmd-dolt": "doltserver-cmd",
}
PLATFORMS = ("linux_amd64", "linux_arm64", "android_arm64", "freebsd_amd64",
             "darwin_amd64", "darwin_arm64", "windows_amd64", "windows_arm64")
START = ("//internal/storage/embeddeddolt:embeddeddolt_test", "//internal/tracker:tracker_test")
BD = "//cmd/bd:bd_test"
WINDOWS = {
    "test-windows-liveness": ["prime-override", "liveness"],
    "test-windows-small": ["doltversion", "dbproxy-server"],
    "worktree-remove-windows": ["worktree-remove"],
    "check-doc-freshness-platforms": ["doc-freshness", "text-eol"],
    "pr-preflight-platforms": ["preflight", "user-config", "prebuilt", "hook-and-fallback",
                               "init-gateway", "credentials", "benchmark-env", "env-helpers"],
    "windows-make-shell": ["native", "msys2", "cygwin"],
}
# This case skips on Linux and none of pr.yml's Windows jobs selects it.
SUPPLEMENT = "windows-versioncontrolops"


def require(ok, where):
    if not ok:
        raise ValueError(where)


def sha(data):
    return hashlib.sha256(data).hexdigest()


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), allow_nan=False).encode()


def exact(got, want, where):
    # Python considers True, 1 and 1.0 equal.
    require(canonical(got) == canonical(want), where)


def unique(pairs):
    result = dict(pairs)
    require(len(result) == len(pairs), "duplicate JSON key")
    return result


def read(path, digest, limit):
    require(not path.is_symlink() and path.is_file(), path)
    with path.open("rb") as stream:
        raw = stream.read(limit + 1)
    require(0 < len(raw) <= limit and sha(raw) == digest, path)
    return raw.decode("utf8")


def decode(raw):
    def invalid(value):
        raise ValueError("invalid number")
    return json.loads(raw, object_pairs_hook=unique, parse_constant=invalid, parse_float=invalid)


def inventory(core):
    """Fixed lower bound plus the independent configured non-test build set."""
    plan = decode(read(ROOT / ".github/hosted-trial/plan.json", PLAN, 65536))
    exact(sorted(plan), sorted(CONFIGS), "lane drift")
    jobs = {"preflight": ["identity", "resources", "network-isolation"], "observe": ["observe"]}
    for job, config in CONFIGS.items():
        checks = ["configured-graph", "bep", "execution-log", "profile"]
        checks += [f"test {config} {label} {i}" for label, n in plan[job].items()
                   for i in range(1, n + 1)]
        if job == "test":
            # All literal go_library and go_binary targets in the reviewed tree.
            require(set(core) == {"go", "other"} and sha(canonical(core["go"])) ==
                    "1e4dd956a176a662e2da3eb45b49383a32a37c18030f6f5e3350599f73ddc4e2",
                    "core Go target drift")
            core = core["go"] + core["other"]
            require(len(core) == len(set(core)) and
                    all(re.fullmatch(r"//[\w./-]*:[\w.+-]+", label) for label in core),
                    "configured core builds")
            checks += ["build ci " + label for label in core]
            checks += ["go mod verify", "package-bazel-bd", "upload-bd", "critpath",
                       "equivalence", "bazel-sync-check", "bazel-sync", "clean-tree"]
        elif job == "integration":
            checks += ["check_testcases", "build integration race nogo_fix //internal/testutil/integration:integration"]
        else:
            checks += ["no-flaky", "strict-skip-census"]
            if job in ("cmd", "store", "proxied", "server-storage"):
                checks += ["check_shard_coverage"]
            if job == "server-storage":
                checks += ["shard_budget"]
        jobs[job] = checks

    jobs["pure"] = ["build js-wasm //internal/hooks:hooks_test", "wasm-hook", "bd version",
                    *["build pure " + t for t in ("//cmd/bd:bd", BD, *START)],
                    *["startup pure " + t for t in START], "test pure " + BD + " 1"]
    build = read(ROOT / "tools/bazel/BUILD.bazel",
                 "7f14bc139fdbeeb6d36acbcb2201ff44ca5636db840ef375c87c85848eab4f03", 131072)
    block = build.split("# --- begin release_cross ")[1].split("# --- end release_cross")[0]
    targets = [("//tools/bazel" + t if t.startswith(":") else t)
               for t in re.findall(r'^        "([^"]+)",$', block, re.M)]
    require("//tools/bazel:pure_bd_has_no_cgo_only_deps" in targets and "//cmd/bd:bd" in targets,
            "release targets")
    jobs["release-cross"] = ["query-packages", "build //tools/bazel:release_cross",
                             *[f"build {p} {t}" for p in PLATFORMS for t in targets]]
    for package, steps in (("mcp", ["uv sync", "ruff", "mypy", "pytest", "uv build"]),
                           ("npm", ["npm install", "npm run test:all", "npm pack --dry-run"])):
        jobs["package-" + package] = ["force-both-gates", "go mod verify", "build ./cmd/bd",
                                     "make ci-package-" + package, *steps]
    for job, checks in jobs.items():
        if job not in ("preflight", "observe"):
            checks.extend(["identity", "resources", "network-isolation", "seal"])
    jobs["doltserver"].extend(["wisp-replay", "replay-bep", "replay-execution-log", "replay-profile"])
    jobs[SUPPLEMENT] = ["identity", "resources", "setup-go", "drive-path", "seal"]
    return {**jobs, **WINDOWS}


def positive(n):
    return type(n) is int and n > 0


def hexid(value, size=64):
    return isinstance(value, str) and re.fullmatch("[a-f0-9]{%d}" % size, value) and value != "0"*size


def validate_subject(subject):
    number = subject["pr"]
    base, head, merge, tree = (subject[k] for k in ("base", "head", "merge", "tree"))
    require(positive(number) and number != 9 and all(hexid(x, 40) for x in (base, head, merge, tree))
            and len({base, head, merge, tree}) == 4, "PR revision")
    require(subject["action"] in ("opened", "synchronize", "reopened"), "PR action")
    exact(subject, dict(sender_type="User", author_type="User", action=subject["action"],
                        repo=REPO, repo_id=REPO_ID, head_repo_id=REPO_ID, base_repo_id=REPO_ID,
                        private=False, event="pull_request", pr=number, draft=False,
                        ref=f"refs/pull/{number}/merge", target="release/her-710-4c21dde",
                        opt_in=f"{number}:{base}:{head}", parents=[base, head], base=base, head=head,
                        merge=merge, tree=tree, plan=PLAN, sources=SOURCES), "source or eligibility")


def validate_runs(runs, subject):
    require(isinstance(runs, dict) and set(runs) == {"trial", "native"}, "workflow set")
    ids = set()
    for role, (filename, digest) in {
        "trial": ("hosted-trial.yml", TRIAL), "native": ("pr.yml", PR),
    }.items():
        run = runs[role]
        require(positive(run["id"]) and run["id"] not in ids and hexid(digest), "workflow identity")
        ids.add(run["id"])
        exact(run, dict(id=run["id"], attempt=1, sha=subject["merge"], sha256=digest,
                        ref=f"{REPO}/.github/workflows/{filename}@{subject['ref']}"), role)


# SHA256 of sorted top-level names per shard, in shard order. Regenerate
# independently with the four list-only selectors and managed_local_shards.txt.
# A pin can also be rebuilt from the source tree alone, with no list-only
# output of a run. From the root of a clean checkout:
#   python3 -B - <<'EOF'
#   import sys
#   sys.path.insert(0, '.github/hosted-trial')
#   import coverage_review as r
#   from test_coverage_review import shard_cases
#   for label, shards in shard_cases(synthetic=False).items():
#       now = r.sha(r.canonical(shards))
#       print('same' if now == r.MANIFESTS.get(label) else 'CHANGED', label, now)
#   EOF
# A line that prints CHANGED gives the value to pin. Every new, renamed or
# moved top-level test in these targets changes one.
MANIFESTS = {
    "//cmd/bd:bd_embedded_test": "48143f4691d0fe7fb8557aa57ebee88854fc5fa06a2c9f254b96d0d4472fda62",
    "//cmd/bd:bd_embedded_part2_test": "e3969a4c46c87c07d9b1f03da39964a8b00ca22a62c0588c9f6784c49b3861bf",
    "//internal/storage/embeddeddolt:embeddeddolt_embedded_test":
        "6d47fe35e8d46395cfd5ffce2f80928c50df4e20d1aec6763282c20d34898065",
    "//cmd/bd:bd_proxied_test": "d833e6071f93a2fa1857d2eca0105f1a63cc86120948466036c9055857a89610",
    "//internal/storage/dolt:dolt_server_full_test":
        "522c7575d784a8805fa0844f33df57301b330e64840d677523677f1e850f8bd8",
    "//cmd/bd:bd_managed_local_test": "de0941eefbc93085aae2846e4440662d26134b7a5f592816b90d7e65fb8b226f",
}
# A second floor for newly introduced, non-manifest cases. Shards for
# ordinary Go tests come from the protected discovery, not a PR report.
CORE_CASES = {
    BD: {"TestConflictOutputRootMetadataIndexCompatibility"},
    "//internal/storage/domain/db:db_test": {"TestDescendantsIndexedBindings", "TestDescendantsWithoutWisps"},
    "//internal/storage/issueops:issueops_test": {
        "TestRootMetadataCapabilitiesMatchFrozenMigrationIdentity",
        "TestMetadataIndexesIndependentCursorsAndScopedFallback", "TestMetadataIndexesUnavailableCursorsUseJSON",
        "TestMetadataIndexesLazyTier", "TestMetadataIndexesRejectAmbiguousDDL"},
    "//internal/storage/schema:schema_test": {
        "TestIgnoredJoinPlanDriftBeforeMutation", "TestRootMetadataBackportDoesNotAllocateOrdinals",
        "TestRootMetadataCompletionIsIndependentAndContentAddressed", "TestRootMetadataCursorReadFailureRefusesMigration",
        "TestRootMetadataMissingMarkerNeedsConsent", "TestRootMetadataRefusesIncompatibleShapeBeforeMarker"},
    "//internal/storage/sqlbuild:sqlbuild_test": {
        "TestRootMetadataIndexKeepsJSONSemanticsAndFallback", "TestParentFilterIndexedTargetsAndBindings"},
    "//internal/storage/uow:uow_test": {"TestMetadataIndexScopeEndsWithUnitOfWork"},
    "//internal/storage/versioncontrolops:versioncontrolops_test": {
        "TestMergeIssuesConflictRow_RootMetadataGeneratedColumn",
        "TestBuildConflictRowRootMetadataIndexPreservesPresentation",
        "TestTheirFieldsExcludesKeyMetadataAndGeneratedColumn", "TestConflictMixedCaseRootMetadata"},
}
REQUIRED = {
    "wisp-replay": ["TestIgnoredWispReplay"],
    "drive-path": ["TestDirToFileURLWindowsDrivePathCanonical"],
    "prime-override": ["TestPrimeBinaryPortfolio/TestPrime_HookJSON_GlobalPrimeOverride"],
    "liveness": ["TestIsServerProbablyRunningReportsDeadPIDWithLingeringHandle"],
    "worktree-remove": ["TestWorktreeRemoveWindowsE2ELaneAndLaneSiblingIdentity",
                        "TestWorktreeRemoveWindowsE2EFinalBoundaryDisappearanceAndIgnoreCaseFlip"],
    "credentials": ["TestProtocol", "TestCommandSourceRealShell", "TestCredentialCommandFixtureProtocol",
                    "TestApplyGatewayCredentialCommand", "TestApplyGatewayCredentialJSONEnvelope",
                    "TestApplyGatewayCredentialFailsClosed", "TestApplyGatewayCredentialPresetWins",
                    "TestApplyGatewayCredentialRejectsBadCharToken", "TestApplyResolvedConfigGatewayCredential"],
    "benchmark-env": ["TestCleanEnvUsesHostKeySemantics", "TestBenchmarkCommandBuildersStripDoltEnvOverrides"],
    "prebuilt": ["TestTestScriptPrebuiltBinaryContract"],
    "hook-and-fallback": ["TestGeneratedHookTimeoutProcessBoundary", "TestGOMODCACHENotUnderTestHome",
                          "TestGoBuildBDCommandIsCWDIndependent"],
    "wasm-hook": ["TestRunHookReportsUnsupportedExecution"],
}
CASE_STEPS = set(REQUIRED) | {"doltversion", "dbproxy-server", "doc-freshness", "text-eol",
                              "preflight", "pytest", "npm run test:all"}


def check_cases(key, cases, manifests):
    require(isinstance(cases, dict) and all(name.strip() and state in ("pass", "exempt")
                                           for name, state in cases.items()), key)
    passed = {name for name in cases if cases[name] == "pass"}
    require(set(REQUIRED.get(key, [])) <= passed, key)
    if key.startswith("test "):
        _, config, label, shard = key.split()
        if label in MANIFESTS:
            if label.endswith(":bd_managed_local_test"):
                require(passed == cases.keys(), "managed-local skip")
            require(all(n in passed for n in cases if n.startswith(
                ("TestEmbeddedRootMetadata", "TestOpenServerConnectionCreationFacts", "TestRootMetadataDirectRead")
            ) and "/" not in n), "storage case skipped")
            names = sorted(n for n in cases if "/" not in n)
            manifests.setdefault(label, {})[int(shard)] = names
        if config == "pure":
            source = read(ROOT / ".github/workflows/bazel.yml",
                          "acecffefbdc4df4a6fc0c68cac6544ac957e6601a5596377cb0cf4b1da4569ca", 524288)
            pattern, = re.findall(r"^ +PURE_CMD_BD_TESTS: '([^']+)'", source, re.M)
            require(passed == cases.keys() and all(re.match(pattern, n) for n in passed)
                    and all(any(n.startswith("Test" + family) for n in passed)
                            for family in pattern[6:-1].split("|")), key)
        shell = label.startswith(("//scripts/repochecks:", "//tests/migration:", "//tests/upgrade_smoke:")) or (
            label in ("//tools/bazel:dolt_version_test", "//tests/hook_timeout_backends:hook_timeout_backends_test"))
        require(shell or any(re.fullmatch(r"Test\w+", n) for n in passed), key)
    elif key in CASE_STEPS:
        require(passed, key)
        if key in ("wasm-hook", "drive-path", "wisp-replay"):
            exact(cases, dict.fromkeys(REQUIRED[key], "pass"), key)
    else:
        require(not cases, key)


# Normalized independent execution observations. An installation or
# aggregate job conclusion is insufficient to establish the smoke step ran.
OBSERVATIONS = {
    "cygwin": dict(step="cygwin-test", outcome="success", make_host="x86_64-pc-cygwin",
                   output="Cygwin Make shell smoke passed"),
    "drive-path": dict(package="github.com/steveyegge/beads/internal/storage/versioncontrolops",
                       goos="windows", goarch="amd64", count=1),
    "wisp-replay": dict(target="//internal/storage/schema:schema_test", strategy="linux-sandbox",
                        backend="local", private=True, loopback=True, version="2.6.0",
                        archive_sha256="a8d4c2e2e94b85fd3592cb80748044f846ccfd03d25a536ed1f754baf7da6401"),
}


def check_job(job, keys, record, subject, runs, evidence, manifests, seen):
    role = "native" if job in WINDOWS else "trial"
    run = runs[role]
    windows = role == "native" or job == SUPPLEMENT
    info = record["identity"]
    for field in ("job_id", "artifact_id"):
        n = info[field]
        require(positive(n) and (field, n) not in seen, job + " " + field)
        seen.add((field, n))
    require(set(record) == {"identity", "artifact_sha256", "expected", "measured_sha256"}, job)
    require(info["image"].strip() and info["runner"].strip(), job)
    exact(info, dict(name=job, job_id=info["job_id"], artifact_id=info["artifact_id"],
                     artifact=f"coverage-{run['id']}-1-{job}", run=run, source=subject,
                     runner=info["runner"], image=info["image"], environment="github-hosted",
                     os="Windows" if windows else "Linux", arch="X64",
                     label="windows-latest" if windows else "ubuntu-24.04",
                     checkout=subject["merge"], clean=True, outcome="success", conclusion="success"), job)
    path = evidence / (job + ".json")
    data = decode(read(path, record["artifact_sha256"], 16 << 20))
    exact(sorted(data), ["actions", "identity"], job)
    exact(data["identity"], info, job + " provenance")
    actions = data["actions"]
    catalog = record["expected"]
    require(isinstance(actions, dict) and isinstance(catalog, dict) and
            sorted(actions) == sorted(catalog) == sorted(keys), job + " incomplete inventory")
    core_passes = {label: [] for label in CORE_CASES}
    for key, expected in catalog.items():
        require(set(expected) == {"command_sha256", "configuration", "cases"} and
                hexid(expected["command_sha256"]) and hexid(expected["configuration"]), key)
        check_cases(key, expected["cases"], manifests)
        if key.startswith("test ci "):
            label = key.split()[2]
            if label in CORE_CASES:
                core_passes[label].extend(name for name, state in expected["cases"].items()
                                          if state == "pass" and name in CORE_CASES[label])
        actual = actions[key]
        require(hexid(actual["trace_sha256"]), key)
        observed = {"observation": OBSERVATIONS[key]} if key in OBSERVATIONS else {}
        exact(actual, dict(**expected, **observed, status="success", exit=0, attempt=1, runs=1, cached=False,
                           trace_sha256=actual["trace_sha256"]), job + " " + key)
    if job == "test":
        for label, names in CORE_CASES.items():
            exact(sorted(core_passes[label]), sorted(names), label)
    # Independent measurement binds the job, source and actions. Hashing the
    # downloaded file, even in a protected job, cannot provide this pin.
    require(sha(canonical(data)) == record["measured_sha256"], job + " measurement")


def review(control, pin, evidence, current):
    trusted = decode(read(control, pin, 64 << 20))
    require(set(trusted) == {"subject", "runs", "core_builds", "jobs"}, "collector format")
    subject = trusted["subject"]
    validate_subject(subject)
    validate_runs(trusted["runs"], subject)
    # Require a separate live binding even if an old report and its old
    # control digest still agree. Never derive this input from the upload.
    runs = trusted["runs"]
    binding = [subject["opt_in"], subject["merge"], subject["tree"],
               str(runs["trial"]["id"]), str(runs["native"]["id"])]
    require(current == ":".join(binding), "stale revision or run")
    for name, digest in SOURCES.items():
        read(ROOT / name, digest, 512 << 10)
    jobs = inventory(trusted["core_builds"])
    require(not evidence.is_symlink() and isinstance(trusted["jobs"], dict) and set(trusted["jobs"]) == set(jobs) and
            {p.name for p in evidence.iterdir()} == {j + ".json" for j in jobs}, "job set")
    manifests, seen = {}, set()
    for job, keys in jobs.items():
        check_job(job, keys, trusted["jobs"][job], subject, trusted["runs"], evidence, manifests, seen)
    for label, digest in MANIFESTS.items():
        rows = manifests[label]
        require(sha(canonical([rows[i + 1] for i in range(len(rows))])) == digest, label)
    return len(jobs), sum(map(len, jobs.values()))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--control-sha256", required=True)
    parser.add_argument("--current", required=True, metavar="PR:BASE:HEAD:MERGE:TREE:TRIAL_ID:PR_RUN_ID")
    parser.add_argument("control", type=Path)
    parser.add_argument("evidence", type=Path)
    args = parser.parse_args()
    try:
        jobs, actions = review(args.control, args.control_sha256, args.evidence, args.current)
    except (ValueError, KeyError, TypeError, AttributeError, OSError, RecursionError) as error:
        raise SystemExit(f"Rejected {ascii(str(error))[:200]}") from None
    print(f"Offline consistency only. Checked {jobs} jobs and {actions} records. No CI authorization.")
