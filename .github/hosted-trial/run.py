"""One job on a fresh hosted VM. A failed command always terminates the job."""
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import uuid

from identity import WINDOWS, git, require
from verify import (CONFIG, EMBEDDED, PLAN, PURE, REPLAY_CASE, REPLAY_TARGET, START,
                    check_graph, pure_pattern, targets, verify)


def run(*args, **kwargs):
    print("+", *args, flush=True)
    subprocess.run(args, check=True, **kwargs)


def capture(*args, observe=None, **kwargs):
    try:
        text = subprocess.check_output(args, text=True, **kwargs).strip()
    except subprocess.CalledProcessError as error:
        if observe:
            observe(error.output)
        raise
    if observe:
        observe(text)
    return text


def trace(out, name):
    return [f"--profile={out}/{name}.profile.json",
            f"--build_event_json_file={out}/{name}.bep",
            f"--execution_log_compact_file={out}/{name}.exec.zst",
            "--experimental_build_event_upload_strategy=local"]


def test(cell, out, *args):
    invocation = str(uuid.uuid4())
    config = "ci" if cell == "replay" else CONFIG.get(cell, "pure")
    log = out / f"{cell}.log"
    with log.open("x") as stream:
        result = subprocess.run(["bazel", "test", f"--config={config}", "--config=fresh",
                                 "--jobs=2", "--local_test_jobs=1", "--runs_per_test=1",
                                 f"--invocation_id={invocation}", *trace(out, cell), *args],
                                stdout=stream, stderr=subprocess.STDOUT)
    run("tail", "-100", str(log))
    result.check_returncode()
    for suffix in ("profile.json", "exec.zst"):
        require((out / f"{cell}.{suffix}").stat().st_size, suffix)
    verify(cell, out / f"{cell}.bep", Path("bazel-testlogs"), invocation)


SHARDS = {
    "cmd": ["--suite", "//cmd/bd:bd_embedded_test", ".github/scripts/embedded-test-shard.sh", "50@0/100",
            "--suite", "//cmd/bd:bd_embedded_part2_test", ".github/scripts/embedded-test-shard.sh", "50@50/100"],
    "store": ["--suite", "//internal/storage/embeddeddolt:embeddeddolt_embedded_test",
              ".github/scripts/embedded-storage-test-shard.sh", "40",
              "--whole", "//internal/storage/embeddeddolt:embeddeddolt_conformance_core_test",
              "--whole", "//internal/storage/embeddeddolt:embeddeddolt_conformance_core_slow_test",
              "--whole", "//internal/storage/embeddeddolt:embeddeddolt_conformance_audit_test"],
    "proxied": ["--suite", "//cmd/bd:bd_proxied_test", ".github/scripts/proxied-test-shard.sh", "34"],
    "server-storage": ["--suite", "//internal/storage/dolt:dolt_server_full_test",
                       ".github/scripts/server-storage-test-shard.sh", "16",
                       "--whole", "//internal/storage/dolt:dolt_server_conformance_test"],
}
SHARDS["embedded"] = SHARDS["cmd"] + SHARDS["store"]


def lane(cell, out):
    if cell == "test":
        run("go", "mod", "verify")
    if cell not in ("test", "integration"):
        require(not capture("bazel", "query", "attr(flaky, 1, tests(//...))"), "flaky targets")
    check_graph(cell, out)
    selection = list(PLAN[cell]) if cell in EMBEDDED else ["//..."]
    if cell == "integration":
        selection += ["--", "-" + PURE]
    test(cell, out, *selection)
    bep = ["--bep", str(out / f"{cell}.bep")]
    if cell == "test":
        run("./scripts/ci/package-bazel-bd.sh", str(out / "bd-artifacts"))
        run("python3", "tools/bazel/critpath.py", str(out / "test.profile.json"),
            "--tier", "local", "--log", str(out / "test.log"))
        run("python3", "tools/bazel/equivalence.py", *bep, "--details")
        run("make", "bazel-sync-check")
        run("make", "bazel-sync")
        require(not git("status", "--porcelain", "--untracked-files=all"), "BUILD drift")
        return
    cases = ["python3", "tools/bazel/check_testcases.py", *bep]
    if cell == "integration":
        run(*cases, "--not-go", "//tools/bazel:dolt_version_test", "--not-go", "//scripts/repochecks:all")
        run("bazel", "build", "--config=integration", "--@rules_go//go/config:race",
            "--keep_going", "--output_groups=nogo_fix", "--", "//internal/testutil/integration:integration")
        return
    for label in targets(cell):
        cases.extend(["--label", label])
    run(*cases, "--skip-census", "tools/bazel/skip_census.txt")
    if cell in SHARDS:
        run("python3", "tools/bazel/check_shard_coverage.py", *bep, *SHARDS[cell])
    if cell == "server-storage":
        run("python3", "tools/bazel/shard_budget.py", *bep)
    if cell == "doltserver":
        # schema_test has no dolt-server tag. Run separately after the full
        # lane census, with test_env's private pinned binary and no skip.
        test("replay", out, REPLAY_TARGET, f"--test_filter=^{REPLAY_CASE}$",
             "--test_arg=-test.short=false", "--test_env=BEADS_TEST_SKIP=",
             "--test_env=BEADS_TEST_DOLT_SERVER=local", "--test_env=BEADS_TEST_REQUIRE_DOLT_CONTAINER=1",
             "--test_output=all")


def drive_path(observe=None):
    # Match pr.yml's native Windows small-package toolchain. The Bazel
    # test_env wrapper has no pinned Windows Dolt distribution.
    name = "TestDirToFileURLWindowsDrivePathCanonical"
    package = "github.com/steveyegge/beads/internal/storage/versioncontrolops"
    require(os.name == "nt" and capture("go", "env", "GOOS", "GOARCH").splitlines() ==
            ["windows", "amd64"], "native Windows Go")
    options = {"observe": lambda raw: observe("drive-path", raw)} if observe else {}
    raw = capture("go", "test", "-json", "-tags", "gms_pure_go", "-count=1",
                  "-run", f"^{name}$", "./internal/storage/versioncontrolops", **options)
    if not observe:
        print(raw)
    events = []
    for line in raw.splitlines():
        row = json.loads(line)
        require(row["Package"] == package and row.get("Test", name) == name, "wrong Windows test")
        if row["Action"] != "output":
            events.append((row.get("Test"), row["Action"]))
    require(events == [(None, "start"), (name, "run"), (name, "pass"), (None, "pass")],
            "missing, skipped or repeated drive-path test")


def pure(out, observe=None):
    hook = "//internal/hooks:hooks_test"
    run("bazel", "build", "--config=js-wasm", hook, *trace(out, "wasm"))
    binary = capture("bazel", "cquery", "--config=js-wasm", "--output=files", hook)
    wrapper = Path(capture("go", "env", "GOROOT")) / "lib/wasm/go_js_wasm_exec"
    name = "TestRunHookReportsUnsupportedExecution"
    text = capture(str(wrapper), str(Path(binary).absolute()), "-test.run", f"^{name}$", "-test.v",
                   observe=(lambda text: observe("wasm-hook", text)) if observe else None,
                   cwd="internal/hooks", stderr=subprocess.STDOUT,
                   env={k: os.environ[k] for k in ("PATH", "HOME", "BD_DISABLE_METRICS", "BD_DISABLE_EVENT_FLUSH")})
    if not observe:
        print(text)
    require(text.splitlines().count("=== RUN   " + name) == 1 and
            len(re.findall(rf"^--- PASS: {name} \([0-9.]+s\)$", text, re.M)) == 1 and
            not re.search(r"--- (FAIL|SKIP):", text), "wasm hook")
    run("bazel", "build", "--config=pure", "//cmd/bd:bd", PURE, *START, *trace(out, "pure-build"))
    run("bazel", "run", "--config=pure", "//cmd/bd:bd", "--", "version")
    unsharded = "--test_sharding_strategy=disabled"
    test("startup", out, unsharded, "--test_arg=-test.run=^$", "--test_env=BEADS_TEST_SKIP=dolt", *START)
    test("pure", out, unsharded, "--test_arg=-test.run=" + pure_pattern(), PURE)


def package(cell, out):
    output = out / "detect"
    run("./scripts/ci/detect-package-gates.sh",
        env=dict(os.environ, CI_PACKAGE_GATES_FORCE="all", GITHUB_OUTPUT=str(output)))
    require(output.read_text().splitlines() == ["mcp_package=true", "npm_package=true",
                                               "reason=CI_PACKAGE_GATES_FORCE=all"], "package gates")
    run("go", "mod", "verify")
    if cell == "package-mcp":
        run("python", "-m", "pip", "install", "uv==0.13.6")
    run("make", "ci-" + cell)


def cross(out):
    rows = [line for line in Path("scripts/ci/release-targets.txt").read_text().splitlines()
            if line and not line.startswith("#")]
    require(rows == ["linux amd64", "linux arm64", "android arm64", "freebsd amd64",
                     "darwin amd64", "darwin arm64", "windows amd64", "windows arm64"], "platforms")
    run("./scripts/ci/bazel-release-cross-compile.sh", *trace(out, "cross"))


def execute(job, observe=None):
    directory = Path(os.environ["RUNNER_TEMP"]) / "hosted"
    if job == WINDOWS:
        drive_path(observe)
    elif job in CONFIG:
        lane(job, directory)
    elif job == "pure":
        pure(directory, observe)
    elif job == "release-cross":
        cross(directory)
    else:
        require(job in ("package-mcp", "package-npm"), "unexpected job")
        package(job, directory)
    require(git("rev-parse", "HEAD") == os.environ["GITHUB_SHA"], "checkout changed")


if __name__ == "__main__":
    job = os.environ["GITHUB_JOB"]
    execute(job)
    receipt = hashlib.sha256(f"{os.environ['PREFLIGHT_PIN']}:{job}".encode()).hexdigest()
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        print(f"receipt={receipt}", file=output)
