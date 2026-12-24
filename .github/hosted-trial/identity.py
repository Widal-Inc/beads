"""Check the event, synthetic merge and hosted worker before any build."""
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys

HERE = Path(__file__).resolve().parent
REPO = "Widal-Inc/beads"
WINDOWS = "windows-versioncontrolops"
WORKFLOW = ".github/workflows/hosted-trial.yml"
NATIVE_WORKFLOW = ".github/workflows/native-ci.yml"
PLAN = "cbe754633c5a6d7d7fa034971cc9121026e1b104b955dc4927b927206fc5ca11"


def require(ok, message):
    if not ok:
        raise ValueError(message)


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def pin(event, env, checkout, *, workflow=WORKFLOW, windows_jobs=(WINDOWS,)):
    pr = event["pull_request"]
    number = event["number"]
    require(type(number) is int and number > 0 and number != 9 and
            number == pr["number"] and pr["draft"] is False, "ineligible PR")
    if workflow == NATIVE_WORKFLOW:
        require(event["action"] == "ready_for_review", "event action")
        require(env.get("GITHUB_RUN_NUMBER") == "1", "workflow run number")
        require(env["GITHUB_TRIGGERING_ACTOR"] == env["GITHUB_ACTOR"], "triggering actor")
    else:
        require(workflow == WORKFLOW and event["action"] in ("opened", "synchronize", "reopened"),
                "event action")
    for repo in (event["repository"], pr["head"]["repo"], pr["base"]["repo"]):
        require(repo["id"] == 1478909940 and repo["full_name"] == REPO and
                repo["private"] is False, "repository")
    for user in (event["sender"], pr["user"]):
        require(user["type"] == "User" and user["login"] and
                user["login"].lower() != "dependabot[bot]", "actor")
    ref = f"refs/pull/{number}/merge"
    base, head = pr["base"]["sha"], pr["head"]["sha"]
    sha, tree, *parents = checkout.split()
    require(all(re.fullmatch("[0-9a-f]{40}", s) for s in (sha, tree, base, head))
            and parents == [base, head] and base != head, "merge parents")
    expected = {
        "GITHUB_REPOSITORY": REPO, "GITHUB_REPOSITORY_ID": "1478909940",
        "GITHUB_EVENT_NAME": "pull_request", "GITHUB_REF": ref,
        "GITHUB_SHA": sha, "GITHUB_WORKFLOW_SHA": sha,
        "GITHUB_WORKFLOW_REF": f"{REPO}/{workflow}@{ref}",
        "GITHUB_RUN_ATTEMPT": "1", "GITHUB_ACTOR": event["sender"]["login"],
        "GITHUB_BASE_REF": "release/her-710-4c21dde",
        "RUNNER_ENVIRONMENT": "github-hosted", "RUNNER_OS": "Windows" if env.get("GITHUB_JOB") in windows_jobs else "Linux",
        "RUNNER_ARCH": "X64", "OPT_IN": f"{number}:{base}:{head}",
    }
    require(pr["base"]["ref"] == expected["GITHUB_BASE_REF"], "base")
    for key, value in expected.items():
        require(env[key] == value, key)
    require(re.fullmatch("[1-9][0-9]*", env["GITHUB_RUN_ID"]), "run")
    return ":".join([env["OPT_IN"], sha, tree, env["GITHUB_WORKFLOW_REF"],
                     env["GITHUB_WORKFLOW_SHA"], env["GITHUB_RUN_ID"],
                     env["GITHUB_RUN_ATTEMPT"], PLAN])


def resources():
    require(os.getuid() != 0 and len(os.sched_getaffinity(0)) >= 2, "nonroot, 2 CPUs")
    mem = Path("/proc/meminfo").read_text()
    require(int(re.search(r"MemAvailable:\s+(\d+)", mem)[1]) >= 7 * 1024**2, "7 GiB available")
    for directory in (".", "/tmp", os.environ["RUNNER_TEMP"], Path.home()):
        fs = os.statvfs(directory)
        print(directory, fs.f_bavail * fs.f_frsize, "free bytes,", fs.f_favail, "free inodes")
        require(fs.f_bavail * fs.f_frsize >= 14_000_000_000 and
                fs.f_favail >= 250000, "insufficient scratch")
    for path in (".bazelrc.local", "user.bazelrc", ".bazeliskrc"):
        require(not os.path.lexists(path), path)


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def check(workflow, workflow_digest, windows_jobs):
    binding = pin(json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text()),
                  os.environ, git("show", "-s", "--format=%H %T %P", "HEAD"),
                  workflow=workflow, windows_jobs=windows_jobs)
    require(not git("status", "--porcelain", "--untracked-files=all"), "dirty checkout")
    require(digest(HERE / "plan.json") == PLAN, "inventory changed")
    require(workflow_digest == digest(Path(workflow)), "workflow drift")
    if os.environ["GITHUB_JOB"] != "preflight":
        require(binding == os.environ["PREFLIGHT_PIN"], "mixed runs")
    if os.environ["GITHUB_JOB"] in windows_jobs:
        require(sys.platform == "win32" and (os.cpu_count() or 0) >= 2, "native Windows, 2 CPUs")
        for path in (".", os.environ["RUNNER_TEMP"], Path.home()):
            require(shutil.disk_usage(path).free >= 14_000_000_000, "insufficient Windows scratch")
    else:
        resources()
    with open(os.environ["GITHUB_OUTPUT"], "a") as output:
        print("pin=" + binding, file=output)


if __name__ == "__main__":
    check(WORKFLOW, digest(HERE / "workflow.yml"), (WINDOWS,))
