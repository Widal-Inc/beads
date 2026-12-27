"""Full local qualification for same-repository PRs in the Widal fork."""
import argparse
import json
import os
import shutil
import tempfile
from pathlib import Path
import subprocess
import sys
import xml.etree.ElementTree as ET

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "hosted-trial"))
from identity import digest, git, require, resources
from observations import xml_case
from run import SHARDS, capture, run, test
from verify import EMBEDDED, PLAN, PURE, check_graph, targets
from equivalence import testlog_xmls
from ownership import root_identity

CELLS = (*EMBEDDED, "integration", "proxied", "server-storage", "cmd-dolt", "doltserver")
REPO_ID = 1478909940
PRIVATE_ROOT_CELLS = ("http", "backend", "integration", "cmd-dolt")
CA_LABEL = "//internal/httpclient:httpclient_served_test"
CA_CASE = "TestCAFileHygieneRefusesGroupWritableFile"
CA_SKIP = f"{CA_LABEL} {CA_CASE} other"
SOCAT_VERSION = "1.8.0.0-4ubuntu0.1"
SOCAT_SHA256 = "46e854289b6b1c97e28be5d9293bea61e8633d00d6a65d9513f019c7232696fe"


def preflight():
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    pr = event["pull_request"]
    for repo in (event["repository"], pr["head"]["repo"], pr["base"]["repo"]):
        require(repo["id"] == REPO_ID and repo["private"] is False, "unexpected repository")
    require(os.environ["GITHUB_EVENT_NAME"] == "pull_request" and
            os.environ["GITHUB_REPOSITORY_ID"] == str(REPO_ID), "unexpected event")
    require(os.environ["RUNNER_ENVIRONMENT"] == "github-hosted" and
            os.environ["RUNNER_OS"] == "Linux" and os.environ["RUNNER_ARCH"] == "X64", "unexpected worker")
    sha, tree, *parents = git("show", "-s", "--format=%H %T %P", "HEAD").split()
    require(sha == os.environ["GITHUB_SHA"] and parents == [pr["base"]["sha"], pr["head"]["sha"]],
            "checkout is not the event merge")
    require(not git("status", "--porcelain", "--untracked-files=all"), "dirty checkout")
    resources()
    print("Merge", sha, "tree", tree, "base/head", *parents, "run", os.environ["GITHUB_RUN_ID"],
          "attempt", os.environ["GITHUB_RUN_ATTEMPT"])


def socat_path(out):
    """Install the same checked Ubuntu package used in the local qualification."""
    run("apt-get", "download", f"socat={SOCAT_VERSION}", cwd=out)
    package, = out.glob("socat_*.deb")
    require(digest(package) == SOCAT_SHA256, "unexpected socat package")
    root = out / "socat"
    run("dpkg-deb", "-x", str(package), str(root))
    binary = root / "usr/bin/socat"
    run(str(binary), "-V")
    return str(binary.parent) + ":/usr/local/bin:/usr/bin:/bin"


def census(cell, out):
    source = Path("tools/bazel/skip_census.txt")
    if cell != "http":
        return source
    # The upstream worker's group layout skips this test; a non-root worker
    # with a usable supplementary group can pass it. Require the exact case
    # to exist once and admit a pass by removing only that stale census row.
    cases = []
    for path in testlog_xmls("bazel-testlogs", CA_LABEL, PLAN[cell][CA_LABEL]):
        cases.extend(tc for tc in ET.parse(path).iter("testcase") if tc.get("name") == CA_CASE)
    case, = cases
    status = xml_case(case)["status"]
    require(status in ("pass", "skip"), "CA hygiene case did not complete")
    if status == "skip":
        return source
    lines = source.read_text().splitlines()
    require(lines.count(CA_SKIP) == 1, "expected one environment-specific census row")
    destination = out / "skip_census.txt"
    destination.write_text("\n".join(line for line in lines if line != CA_SKIP) + "\n")
    print("Actual passing case replaces upstream environment skip:", CA_CASE)
    return destination


def report(cell, out):
    """Keep auditable case names/statuses without raw test logs or environment."""
    shards = []
    for label, count in sorted(targets(cell).items()):
        for shard, name in enumerate(testlog_xmls("bazel-testlogs", label, count), 1):
            path = Path(name)
            shards.append({"label": label, "shard": shard, "xml_sha256": digest(path),
                           "cases": [xml_case(case) for case in ET.parse(path).iter("testcase")]})
    data = {"cell": cell, "merge": git("rev-parse", "HEAD"), "tree": git("rev-parse", "HEAD^{tree}"),
            "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
            "bep_sha256": digest(out / f"{cell}.bep"), "shards": shards}
    (out / "fork-cases.json").write_text(json.dumps(data, sort_keys=True))


def preserve_failure(cell, out, logs):
    """Save the full Bazel console and failed shard outputs for diagnosis."""
    console = out / f"{cell}.log"
    if not console.is_file():
        return
    destination = out / "failure"
    destination.mkdir()
    shutil.copyfile(console, destination / console.name)
    bep = out / f"{cell}.bep"
    if not bep.is_file():
        return
    plan = targets(cell)
    with bep.open() as stream:
        for line in stream:
            event = json.loads(line)
            result = event.get("testResult")
            if not result or result.get("status") == "PASSED":
                continue
            test_id = event["id"]["testResult"]
            label, shard = test_id["label"], test_id["shard"]
            # Paths are derived from the reviewed plan, never from artifact URIs.
            require(label in plan and 1 <= shard <= plan[label], "unexpected failed shard")
            xml = Path(testlog_xmls(str(logs), label, plan[label])[shard - 1])
            for source in (xml, xml.with_name("test.log")):
                if source.is_file():
                    target = destination / source.relative_to(logs)
                    target.parent.mkdir(parents=True, exist_ok=True)
                    shutil.copyfile(source, target)
                else:
                    print("Missing failed shard output:", source, file=sys.stderr)
            print("Failed test shard:", label, shard, flush=True)


def execute(cell):
    out = Path(os.environ["RUNNER_TEMP"]) / "fork-full"
    out.mkdir()
    require(not capture("bazel", "query", "attr(flaky, 1, tests(//...))"), "flaky targets")
    check_graph(cell, out)
    selection = list(targets(cell)) if cell in EMBEDDED else ["//..."]
    if cell == "integration":
        selection += ["--", "-" + PURE]
    if cell == "proxied":
        selection.insert(0, "--test_env=PATH=" + socat_path(out))
    try:
        test(cell, out, *selection)
    except (subprocess.CalledProcessError, ValueError):
        try:
            preserve_failure(cell, out, Path("bazel-testlogs"))
        except (OSError, ValueError, KeyError) as error:
            print("Could not preserve every failure output:", error, file=sys.stderr)
        raise
    bep = ["--bep", str(out / f"{cell}.bep")]
    checks = ["python3", "tools/bazel/check_testcases.py", *bep]
    if cell == "integration":
        run(*checks, "--not-go", "//tools/bazel:dolt_version_test", "--not-go", "//scripts/repochecks:all")
        run("bazel", "build", "--config=integration", "--@rules_go//go/config:race",
            "--keep_going", "--output_groups=nogo_fix", "--", "//internal/testutil/integration:integration")
    else:
        run(*checks, "--skip-census", str(census(cell, out)))
    if cell in SHARDS:
        run("python3", "tools/bazel/check_shard_coverage.py", *bep, *SHARDS[cell])
    if cell == "server-storage":
        run("python3", "tools/bazel/shard_budget.py", *bep)
    report(cell, out)
    print("Full local qualification passed:", cell)


def execute_private_root(cell, uid, gid, groups):
    require(cell in PRIVATE_ROOT_CELLS, "unexpected private-root lane")
    root_identity(uid, gid, groups)
    trial = Path(os.environ["RUNNER_TEMP"]) / "hosted"
    try:
        sandbox = Path(capture("bazel", "info", "install_base")) / "linux-sandbox"
        # Match Bazel's normal hermetic /tmp bind, with its user-owned source.
        # Exercise the pinned sandbox with the same network isolation as the tests.
        with tempfile.TemporaryDirectory(dir=trial) as scratch:
            run(str(sandbox), "-N", "-M", scratch, "-m", "/tmp", "-w", "/tmp", "--",
                "python3", "-B", str(Path(__file__).with_name("ownership.py").resolve()),
                str(trial / "probe"), str(uid), str(gid))
        execute(cell)
    finally:
        # Do not leave a daemon retaining the private mount namespace.
        run("bazel", "shutdown")


def qualify(cell):
    if cell in PRIVATE_ROOT_CELLS:
        # The server created during setup must not execute actions in the old
        # mount namespace. Its replacement starts inside the private root.
        run("bazel", "shutdown")
        run("bash", ".github/fork-ci/private-root.sh", cell)
    else:
        execute(cell)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("preflight")
    commands.add_parser("execute").add_argument("cell", choices=CELLS)
    private = commands.add_parser("execute-private-root")
    private.add_argument("cell", choices=PRIVATE_ROOT_CELLS)
    private.add_argument("uid", type=int)
    private.add_argument("gid", type=int)
    private.add_argument("groups")
    args = parser.parse_args()
    if args.command == "preflight":
        preflight()
    elif args.command == "execute-private-root":
        execute_private_root(args.cell, args.uid, args.gid,
                             [int(group) for group in args.groups.split(",")] if args.groups else [])
    else:
        qualify(args.cell)
